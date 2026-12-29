package integration

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/redact"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func writeUnobservedMCPCall(stdin io.Writer, stdout io.Reader, name string, arguments map[string]any) error {
	const initializeID = 1
	encoder := json.NewEncoder(stdin)
	send := func(message map[string]any) error {
		message["jsonrpc"] = "2.0"
		if err := encoder.Encode(message); err != nil {
			return fmt.Errorf("send MCP %s: %w", message["method"], err)
		}
		return nil
	}
	if err := send(map[string]any{
		"id": initializeID, "method": "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-06-18", "capabilities": struct{}{},
			"clientInfo": map[string]string{"name": "receipt-loss-test", "version": "1"},
		},
	}); err != nil {
		return err
	}
	if err := readMCPInitializeResponse(stdout, initializeID); err != nil {
		return fmt.Errorf("initialize MCP: %w", err)
	}
	if err := send(map[string]any{"method": "notifications/initialized"}); err != nil {
		return err
	}
	// Leave the tool response unread. The caller observes acceptance separately.
	return send(map[string]any{
		"id": 2, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": arguments},
	})
}

// encoding/json accepts repeated keys and case variants. Never let a
// later field overwrite the ID or result of a different response.
func uniqueRPCFields(data []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool)
	for decoder.More() {
		key, err := decoder.Token()
		name, ok := key.(string)
		name = strings.ToLower(name)
		if err != nil || !ok || seen[name] {
			return false
		}
		seen[name] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return false
		}
	}
	return true
}

func readMCPInitializeResponse(stdout io.Reader, requestID int) error {
	// Stdio MCP sends one message per line. Scanner also bounds the frame size.
	input := bufio.NewScanner(stdout)
	notifications := 0
	for input.Scan() {
		var message struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  json.RawMessage `json:"method"`
			Params  json.RawMessage `json:"params"`
			Result  json.RawMessage `json:"result"`
			Error   json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(input.Bytes(), &message); err != nil || message.JSONRPC != "2.0" || !uniqueRPCFields(input.Bytes()) {
			return fmt.Errorf("invalid JSON-RPC message while waiting for response ID %d", requestID)
		}
		if message.Method != nil {
			var method string
			if err := json.Unmarshal(message.Method, &method); err != nil || method == "" ||
				message.ID != nil || message.Result != nil || message.Error != nil ||
				(message.Params != nil && message.Params[0] != '{' && message.Params[0] != '[') {
				return fmt.Errorf("invalid JSON-RPC notification while waiting for response ID %d", requestID)
			}
			notifications++
			continue
		}

		var id *int
		if err := json.Unmarshal(message.ID, &id); err != nil || id == nil {
			return fmt.Errorf("invalid response ID, expected integer %d", requestID)
		}
		if *id != requestID {
			return fmt.Errorf("unexpected response ID %d, expected %d", *id, requestID)
		}
		if message.Error != nil {
			var failure struct {
				Code    *int    `json:"code"`
				Message *string `json:"message"`
			}
			if err := json.Unmarshal(message.Error, &failure); err != nil ||
				failure.Code == nil || failure.Message == nil || message.Result != nil {
				return fmt.Errorf("invalid JSON-RPC error for response ID %d", requestID)
			}
			detail := (redact.Filter{}).Text(*failure.Message)
			const maxDetail = 160
			if len(detail) > maxDetail {
				detail = detail[:maxDetail] + "..."
			}
			return fmt.Errorf("JSON-RPC error %d for response ID %d: %+q", *failure.Code, requestID, detail)
		}

		var result mcp.InitializeResult
		if err := json.Unmarshal(message.Result, &result); err != nil ||
			result.ProtocolVersion == "" || result.Capabilities == nil || result.ServerInfo == nil ||
			result.ServerInfo.Name == "" || result.ServerInfo.Version == "" {
			return fmt.Errorf("missing or invalid initialize result for response ID %d", requestID)
		}
		return nil
	}
	switch err := input.Err(); {
	case err == nil:
		return fmt.Errorf("missing response ID %d: connection closed (notifications received: %d)", requestID, notifications)
	case errors.Is(err, os.ErrDeadlineExceeded):
		return fmt.Errorf("missing response ID %d: read timed out (notifications received: %d)", requestID, notifications)
	case errors.Is(err, bufio.ErrTooLong):
		return fmt.Errorf("oversized JSON-RPC message while waiting for response ID %d", requestID)
	default:
		return fmt.Errorf("could not read response ID %d (%T)", requestID, err)
	}
}

func TestUnobservedMCPCallInitialization(t *testing.T) {
	const valid = `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18","capabilities":{},"serverInfo":{"name":"adapter","version":"1"}}}`
	const notification = `{"jsonrpc":"2.0","method":"notifications/message","params":{"level":"info","data":"adapter ready"}}`
	const tool = "close_worker"
	const workerID = "fixture-worker"
	type request struct {
		JSONRPC string
		ID      json.RawMessage
		Method  string
		Params  struct {
			Name      string
			Arguments map[string]string
		}
	}
	tests := []struct {
		name       string
		replies    string
		wantError  string
		silent     bool
		disconnect bool
	}{
		{name: "matching result", replies: valid},
		{name: "notification before result", replies: notification + "\n" + valid},
		{name: "older protocol version", replies: strings.Replace(valid, "2025-06-18", "2024-11-05", 1)},
		{
			name:      "RPC error",
			replies:   `{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"invalid params: token=fixture-secret\n\u001b` + strings.Repeat("x", 300) + `","data":"private-error-data"}}`,
			wantError: `JSON-RPC error -32602 for response ID 1: "invalid params: token=[redacted]\n\x1b`,
		},
		{
			name:      "foreign response ID before matching result",
			replies:   strings.Replace(valid, `"id":1`, `"id":2`, 1) + "\n" + valid,
			wantError: "unexpected response ID 2, expected 1",
		},
		{
			name:      "duplicate response ID",
			replies:   strings.Replace(valid, `"id":1`, `"id":2,"id":1`, 1),
			wantError: "invalid JSON-RPC message",
		},
		{
			name:      "string response ID",
			replies:   strings.Replace(valid, `"id":1`, `"id":"1"`, 1),
			wantError: "invalid response ID, expected integer 1",
		},
		{
			name:      "null result",
			replies:   `{"jsonrpc":"2.0","id":1,"result":null}`,
			wantError: "missing or invalid initialize result for response ID 1",
		},
		{
			name:      "missing result",
			replies:   `{"jsonrpc":"2.0","id":1}`,
			wantError: "missing or invalid initialize result for response ID 1",
		},
		{
			name:      "malformed notification",
			replies:   `{"jsonrpc":"2.0","method":"notifications/message","result":{}}`,
			wantError: "invalid JSON-RPC notification while waiting for response ID 1",
		},
		{
			name:      "malformed JSON",
			replies:   `{"jsonrpc":"2.0","id":1,"result":"private-error-data"`,
			wantError: "invalid JSON-RPC message while waiting for response ID 1",
		},
		{
			name:      "missing response after notification",
			replies:   notification,
			silent:    true,
			wantError: "missing response ID 1: read timed out (notifications received: 1)",
		},
		{
			name:       "connection closed before response",
			disconnect: true,
			wantError:  "missing response ID 1: connection closed (notifications received: 0)",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client, adapter := net.Pipe()
			defer adapter.Close()
			defer client.Close()
			deadline := time.Now().Add(eventDeadline)
			if err := adapter.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			if err := client.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				defer client.Close()
				done <- writeUnobservedMCPCall(client, client, tool, map[string]any{"worker_id": workerID})
			}()

			decoder := json.NewDecoder(adapter)
			read := func() request {
				t.Helper()
				var message request
				if err := decoder.Decode(&message); err != nil {
					t.Fatal(err)
				}
				return message
			}
			if init := read(); init.JSONRPC != "2.0" || string(init.ID) != "1" || init.Method != "initialize" {
				t.Fatalf("adapter received an invalid initialize request: %+v", init)
			}
			if test.replies != "" {
				if _, err := fmt.Fprintln(adapter, test.replies); err != nil {
					t.Fatal(err)
				}
			}
			if test.silent {
				if err := client.SetReadDeadline(time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if test.disconnect {
				_ = adapter.Close()
			} else {
				if test.wantError == "" {
					if ack := read(); ack.JSONRPC != "2.0" || ack.ID != nil || ack.Method != "notifications/initialized" {
						t.Fatalf("adapter received an invalid initialization acknowledgment: %+v", ack)
					}
					call := read()
					if call.JSONRPC != "2.0" || string(call.ID) != "2" || call.Method != "tools/call" ||
						call.Params.Name != tool || call.Params.Arguments["worker_id"] != workerID {
						t.Fatalf("adapter received an invalid tool call: %+v", call)
					}
				}
				var extra json.RawMessage
				if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
					t.Fatalf("adapter expected no further messages, got %s (%v)", extra, err)
				}
			}
			err := <-done
			if test.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("initialize error = %v, want %q", err, test.wantError)
			}
			if diagnostic := err.Error(); len(diagnostic) > 250 ||
				strings.ContainsAny(diagnostic, "\n\x1b") ||
				strings.Contains(diagnostic, "fixture-secret") || strings.Contains(diagnostic, "private-error-data") {
				t.Fatalf("unsafe initialize error (%d bytes)", len(diagnostic))
			}
		})
	}
}
