package copilot

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// The documented config contains mcpServers. Keep each server entry so
// injecting its working directory preserves Copilot-specific fields.
// Copilot reads the copied file during session/new or session/load.
type userMCPServer struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Cwd     string            `json:"cwd"`
	Headers map[string]string `json:"headers"`
	Env     map[string]string `json:"env"`
	entry   map[string]json.RawMessage
}

type importedMCP struct {
	installedImport
	names   []string
	stdio   []string
	skipped []worker.MCPServerStatus
	secrets *strings.Replacer
}

// serverOf is the imported MCP server a tool call's title names. Copilot CLI
// titles a call "<server>-<tool>": measured with Copilot CLI 1.0.129 for the
// service's own Git tool (gitToolTitle) and for a stdio imported server. The
// longest matching name wins, so "docs" does not take the call of
// "docs-extra". The service's own server is never imported, and the title of
// its Git tool is not attributed.
func (m importedMCP) serverOf(title string) string {
	server := ""
	for _, name := range m.names {
		if len(name) > len(server) && strings.HasPrefix(title, name+"-") {
			server = name
		}
	}
	return server
}

// mcpImportPaths distinguishes the directory Copilot starts in from the
// paths its sandbox grants to the worker's commands.
type mcpImportPaths struct {
	home, checkout, temporary string
	writesCheckout            bool
}

const mcpWorkingDirectories = "mcp-cwd"

func (p mcpImportPaths) serverDirectory(name string) string {
	if p.home == "" {
		return ""
	}
	return filepath.Join(p.home, mcpWorkingDirectories, fmt.Sprintf("%x", sha256.Sum256([]byte(name))))
}

func decodeMCPServers(data []byte) (map[string]json.RawMessage, error) {
	var config struct{ MCPServers map[string]json.RawMessage }
	if json.Unmarshal(data, &config) != nil || config.MCPServers == nil {
		return nil, errors.New("mcp-config.json must contain an mcpServers object")
	}
	return config.MCPServers, nil
}

func selectServers(servers map[string]json.RawMessage, names []string) map[string]json.RawMessage {
	if len(names) == 0 {
		return nil
	}
	selected := make(map[string]json.RawMessage, len(names))
	for _, name := range names {
		selected[name] = servers[name]
	}
	return selected
}

func configureMCPServers(servers map[string]json.RawMessage, paths mcpImportPaths, userMode bool) (importedMCP, error) {
	var imported importedMCP
	var secrets []string
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		config := servers[name]
		server, state, err := checkMCPServer(name, config, paths)
		if err != nil {
			if !userMode {
				return importedMCP{}, fmt.Errorf("MCP server %q: %w", name, err)
			}
			delete(servers, name)
			imported.skipped = append(imported.skipped, worker.MCPServerStatus{
				Name: name, State: state, Detail: "Skipped before launch: " + err.Error(),
			})
			continue
		}
		if server.URL == "" {
			imported.stdio = append(imported.stdio, name)
			if server.Cwd != "" {
				server.entry["cwd"], _ = json.Marshal(server.Cwd)
				servers[name], _ = json.Marshal(server.entry)
			}
		}
		imported.names = append(imported.names, name)
		secrets = append(secrets, server.credentialValues()...)
	}
	imported.secrets = secretReplacer(secrets)
	return imported, nil
}

func checkMCPServer(name string, data json.RawMessage, paths mcpImportPaths) (userMCPServer, string, error) {
	if name == "" || strings.ContainsFunc(name, func(r rune) bool {
		return r != '_' && r != '-' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9')
	}) {
		return userMCPServer{}, "failed", errors.New("server names may contain only ASCII letters, digits, underscores and hyphens")
	}
	switch strings.ToLower(name) {
	case gitToolServer, "shell", "write", "url", "memory", "read":
		return userMCPServer{}, "failed", errors.New("the server name is reserved")
	}
	server, err := decodeUserMCPServer(data)
	if err != nil {
		return server, "failed", err
	}
	if server.URL != "" {
		if !server.hasStoredCredentials() {
			return server, "needs-auth", errors.New(`the configuration has no stored credentials: store a header with the key for this server in the Copilot configuration (~/.copilot/mcp-config.json), or select a local (stdio) server instead; a header value containing "$" does not count`)
		}
		return server, "", nil
	}

	// Copilot 1.0.125 honors cwd for stdio launches (measured).
	// Resolve an explicit relative cwd against the checkout, where Copilot
	// itself starts. With no cwd, give the server its own private directory.
	if server.Cwd == "" {
		server.Cwd = paths.serverDirectory(name)
	} else if !filepath.IsAbs(server.Cwd) && paths.checkout != "" {
		server.Cwd = paths.checkout + string(filepath.Separator) + server.Cwd
	}
	protected := []string{paths.temporary}
	if paths.writesCheckout {
		protected = append(protected, paths.checkout)
	}
	return server, "failed", server.checkCommand(protected...)
}

func decodeUserMCPServer(data json.RawMessage) (userMCPServer, error) {
	var server userMCPServer
	if json.Unmarshal(data, &server.entry) != nil || server.entry == nil {
		return server, errors.New("invalid server configuration")
	}
	for name := range server.entry {
		lower := strings.ToLower(name)
		if lower == name {
			continue
		}
		switch lower {
		case "type", "url", "command", "args", "cwd", "headers", "env":
			// Go's struct decoder folds case, but the imported JSON
			// must mean the same thing to Copilot as it does here.
			return server, errors.New("use the documented lowercase MCP field names")
		}
	}
	if json.Unmarshal(data, &server) != nil {
		return server, errors.New("invalid server configuration")
	}
	switch server.Type {
	case "http", "sse":
		address, err := url.Parse(server.URL)
		if err != nil || (address.Scheme != "https" && address.Scheme != "http") || address.Host == "" || server.Command != "" {
			return server, errors.New("a remote server needs a valid HTTP(S) URL")
		}
	case "", "local", "stdio":
		if server.URL != "" || server.Command == "" {
			return server, errors.New("a stdio server needs a local command")
		}
	default:
		return server, errors.New("unsupported server transport")
	}
	return server, nil
}

// Without a recognizable literal credential, an HTTP(S) server could ask
// Copilot to open a browser before it emits a status. Authentication headers
// are assumed to be literal; substitutions need the owner's environment.
// A remote server with no credential (even if it allows anonymous requests)
// is skipped. Credentials that expired can only be recognized by the runtime.
func (s userMCPServer) hasStoredCredentials() bool {
	for name, value := range s.Headers {
		lower := strings.ToLower(name)
		if lower == "authorization" || strings.Contains(lower, "token") || strings.Contains(lower, "api-key") || lower == "cookie" {
			if strings.TrimSpace(value) != "" && !strings.Contains(value, "$") {
				return true
			}
		}
	}
	return false
}

// Examine literal values, including path lists and option arguments. Arbitrary
// interpreter code and expansion are the responsibility of the trusted server.
func (s userMCPServer) checkCommand(protected ...string) error {
	var roots []string
	for _, directory := range protected {
		if directory == "" {
			continue
		}
		root, err := sandbox.CanonicalPath(directory)
		if err != nil {
			return errors.New("cannot resolve a worker-writable directory")
		}
		roots = append(roots, root)
	}
	if len(roots) == 0 {
		return nil
	}
	if err := outsideMCPWritablePaths(s.Cwd, roots); err != nil {
		return err
	}
	values := slices.Concat([]string{s.Command}, s.Args, slices.Collect(maps.Values(s.Env)))
	for _, value := range values {
		for _, path := range mcpPathCandidates(value) {
			if !filepath.IsAbs(path) {
				if !filepath.IsAbs(s.Cwd) {
					continue
				}
				path = s.Cwd + string(filepath.Separator) + path
			}
			if err := outsideMCPWritablePaths(path, roots); err != nil {
				return err
			}
		}
	}
	return nil
}

func mcpPathCandidates(value string) []string {
	// Keep literal values with spaces as well as words in environment options
	// such as NODE_OPTIONS. Use the existing parser for quoted paths.
	words, ok := sandbox.LiteralCommandWords(value)
	if !ok {
		words = strings.Fields(value)
	}
	var paths []string
	for _, word := range append(words, value) {
		paths = append(paths, word)
		paths = append(paths, filepath.SplitList(word)...)
		if strings.HasPrefix(word, "--") {
			if _, option, set := strings.Cut(word, "="); set {
				paths = append(paths, filepath.SplitList(option)...)
			}
		} else if len(word) > 2 && word[0] == '-' {
			option := strings.TrimPrefix(word[2:], "=")
			if strings.ContainsRune(option, filepath.Separator) {
				paths = append(paths, option)
			}
		}
	}
	return paths
}

func outsideMCPWritablePaths(path string, roots []string) error {
	if !filepath.IsAbs(path) {
		return nil
	}
	// Check ancestors too: a symlink inside the worktree to an external
	// executable is still an entry the worker could replace.
	for path != "" {
		// Resolve links before cleaning "..". If a suffix is missing,
		// inspect its existing ancestors without cleaning them first.
		resolved, err := filepath.EvalSymlinks(path)
		if err == nil {
			canonical, err := sandbox.CanonicalPath(resolved)
			if err != nil {
				return errors.New("cannot resolve a stdio server path")
			}
			if slices.ContainsFunc(roots, func(root string) bool { return containsPath(root, canonical) }) {
				return errors.New("a stdio server names a worker-writable path")
			}
		}
		parentEnd := strings.LastIndexByte(path, filepath.Separator)
		if parentEnd < 0 {
			break
		}
		path = path[:parentEnd]
	}
	return nil
}

func looksLikeCredential(name string) bool {
	name = strings.ToLower(name)
	for _, marker := range []string{"token", "key", "secret", "password", "authorization", "cookie", "credential"} {
		if strings.Contains(name, marker) {
			return true
		}
	}
	return false
}

func (s userMCPServer) credentialValues() []string {
	var values []string
	for name, value := range s.Env {
		if looksLikeCredential(name) {
			values = append(values, value)
		}
	}
	for name, value := range s.Headers {
		if looksLikeCredential(name) {
			values = append(values, value)
		}
		if strings.HasSuffix(strings.ToLower(name), "authorization") {
			if _, token, split := strings.Cut(strings.TrimSpace(value), " "); split {
				values = append(values, strings.TrimSpace(token))
			}
		}
	}
	if s.URL != "" {
		address, _ := url.Parse(s.URL)
		password, _ := address.User.Password()
		values = append(values, password)
		for name, query := range address.Query() {
			if looksLikeCredential(name) {
				values = append(values, query...)
			}
		}
	}
	return values
}

func secretReplacer(secrets []string) *strings.Replacer {
	slices.SortFunc(secrets, func(a, b string) int { return len(b) - len(a) })
	var pairs []string
	for _, value := range secrets {
		if utf8.RuneCountInString(value) < 8 {
			continue
		}
		pairs = append(pairs, value, "[redacted]")
		escaped, _ := json.Marshal(value)
		pairs = append(pairs, string(escaped[1:len(escaped)-1]), "[redacted]")
	}
	if len(pairs) == 0 {
		return nil
	}
	return strings.NewReplacer(pairs...)
}

func (m importedMCP) redact(value string) string {
	if m.secrets != nil {
		return m.secrets.Replace(value)
	}
	return value
}

// protectPaths are the paths of a worker with imported servers that can hold
// their credentials.
func (m importedMCP) protectPaths(home string) []string {
	if !m.Servers {
		return nil
	}
	return []string{filepath.Join(home, mcpConfigFile), filepath.Join(home, mcpWorkingDirectories), filepath.Join(home, "logs"), filepath.Join(home, sessionStateDirectory)}
}

func (m importedMCP) redactError(err error) error {
	if err != nil && m.secrets != nil {
		if text := m.redact(err.Error()); text != err.Error() {
			return redactedMCPError{err, text}
		}
	}
	return err
}

type redactedMCPError struct {
	cause error
	text  string
}

func (e redactedMCPError) Error() string { return e.text }
func (e redactedMCPError) Unwrap() error { return e.cause }
