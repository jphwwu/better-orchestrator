// Package localmcp serves a worker's own tools over the HTTP channel
// advertised to its runtime through ACP.
package localmcp

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"
)

const (
	Name         = "better_orchestrator"
	messageLimit = 1 << 20
)

// Call is bound to the worker request in progress at handler entry.
type Call func(context.Context, json.RawMessage) Result

// Result belongs to a single HTTP exchange. Answered, when set, releases
// the runtime's pending call after the reply was flushed or the write failed.
type Result struct {
	Text     string
	Failed   bool
	Error    *Error
	Answered func()
}

type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Server is private to one runtime process. Bind takes the snapshot that
// identifies the worker request before any part of the body is read.
type Server struct {
	Bind                      func() Call
	Tools                     []any
	Instructions              string
	ReadTimeout, WriteTimeout time.Duration
	Host, URL, Token          string
	http                      *http.Server
}

func (s *Server) Start() error {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		_ = listener.Close()
		return err
	}
	s.Token = base64.RawURLEncoding.EncodeToString(secret)
	s.Host = listener.Addr().String()
	s.URL = "http://" + s.Host + "/mcp"
	s.http = &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = s.http.Serve(listener) }()
	return nil
}

func (s *Server) Close() {
	if s.http != nil {
		_ = s.http.Close()
	}
}

// Entry is the HTTP server in ACP's mcpServers.
func (s *Server) Entry() map[string]any {
	return map[string]any{
		"type": "http", "name": Name, "url": s.URL,
		"headers": []map[string]string{{"name": "Authorization", "value": "Bearer " + s.Token}},
	}
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	call := s.Bind()
	conn := http.NewResponseController(w)
	// Clear a previous reply's deadline on a reused connection. The read
	// limit also covers bodies the HTTP server discards after a refusal.
	_ = conn.SetWriteDeadline(time.Time{})
	_ = conn.SetReadDeadline(time.Now().Add(s.ReadTimeout))
	if len(r.Header.Values("Origin")) != 0 || r.Host != s.Host {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.Token)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var request struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	// A complete JSON value can still be followed by extra bytes or a
	// truncated HTTP body. Wait for the end of the message before dispatch.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, messageLimit))
	if err != nil || json.Unmarshal(body, &request) != nil {
		s.write(w, response{Error: &Error{Code: -32700, Message: "parse error"}})
		return
	}
	if len(request.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	reply := response{ID: request.ID}
	switch request.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(request.Params, &params)
		if params.ProtocolVersion == "" {
			params.ProtocolVersion = "2025-06-18"
		}
		result := map[string]any{
			"protocolVersion": params.ProtocolVersion, "capabilities": map[string]any{"tools": struct{}{}},
			"serverInfo": map[string]string{"name": "better-orchestrator", "version": "1"},
		}
		if s.Instructions != "" {
			result["instructions"] = s.Instructions
		}
		reply.Result = result
	case "ping":
		reply.Result = struct{}{}
	case "tools/list":
		reply.Result = map[string]any{"tools": s.Tools}
	case "tools/call":
		result := call(r.Context(), request.Params)
		if result.Answered != nil {
			defer result.Answered()
		}
		reply.Error = result.Error
		if reply.Error == nil {
			reply.Result = map[string]any{
				"content": []map[string]string{{"type": "text", "text": result.Text}}, "isError": result.Failed,
			}
		}
	default:
		reply.Error = &Error{Code: -32601, Message: "method not found"}
	}
	s.write(w, reply)
}

func (s *Server) write(w http.ResponseWriter, reply response) {
	reply.JSONRPC = "2.0"
	data, _ := json.Marshal(reply)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	// Only the transfer counts against the write limit. A peer that stops
	// reading cannot keep an admitted call open past that limit.
	conn := http.NewResponseController(w)
	_ = conn.SetWriteDeadline(time.Now().Add(s.WriteTimeout))
	_, _ = w.Write(data)
	_ = conn.Flush()
}
