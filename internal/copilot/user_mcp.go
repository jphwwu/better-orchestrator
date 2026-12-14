package copilot

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// The documented config is an object containing mcpServers. Preserve server
// entries as given, while looking at the transport, executable and credentials
// needed for admission. Copilot reads this file itself during session/new/load.
type userMCPServer struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Cwd     string            `json:"cwd"`
	Headers map[string]string `json:"headers"`
	Env     map[string]string `json:"env"`
}

type importedMCP struct {
	skipped []string
	secrets *strings.Replacer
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

func filterMCPServers(servers map[string]json.RawMessage, protected ...string) ([]string, error) {
	var skipped []string
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		if strings.EqualFold(name, gitToolServer) {
			return nil, fmt.Errorf("MCP server name %q is reserved for Better Orchestrator's Git tool", name)
		}
		server, err := decodeUserMCPServer(name, servers[name])
		if err != nil {
			return nil, err
		}
		if server.URL != "" {
			if !server.hasStoredCredentials() {
				delete(servers, name)
				skipped = append(skipped, name)
			}
			continue
		}
		if err := server.checkCommand(protected...); err != nil {
			return nil, fmt.Errorf("MCP server %q: %w", name, err)
		}
	}
	return skipped, nil
}

func decodeUserMCPServer(name string, data json.RawMessage) (userMCPServer, error) {
	var server userMCPServer
	if json.Unmarshal(data, &server) != nil {
		return server, fmt.Errorf("MCP server %q has an invalid configuration", name)
	}
	switch server.Type {
	case "http", "sse":
		address, err := url.Parse(server.URL)
		if err != nil || (address.Scheme != "https" && address.Scheme != "http") || address.Host == "" || server.Command != "" {
			return server, fmt.Errorf("MCP server %q needs a valid HTTP(S) URL", name)
		}
	case "", "local", "stdio":
		if server.URL != "" || server.Command == "" {
			return server, fmt.Errorf("MCP server %q needs a local command", name)
		}
	default:
		return server, fmt.Errorf("MCP server %q has an unsupported transport", name)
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

// A stdio server runs as the owner. Its executable and file arguments must
// have absolute paths outside the checkout. Positional arguments are
// conservative: an opaque token can be the basename of a script. An option
// containing a path must use --option=/absolute/path or a separate absolute
// argument. Inline interpreter code and command lookup through env are refused.
func (s userMCPServer) checkCommand(protected ...string) error {
	if err := outsideWorkerPaths(s.Command, protected); err != nil {
		return err
	}
	if s.Cwd != "" {
		if err := outsideWorkerPaths(s.Cwd, protected); err != nil {
			return err
		}
	}
	if strings.EqualFold(filepath.Base(s.Command), "env") {
		return errors.New("a stdio server must name its executable directly")
	}
	for _, arg := range s.Args {
		switch {
		case strings.HasPrefix(arg, "-c") || strings.HasPrefix(arg, "-e") || strings.HasPrefix(arg, "-m") || arg == "--eval" || strings.HasPrefix(arg, "--eval="):
			return errors.New("a stdio server must name a script file instead of inline code or a module")
		case filepath.IsAbs(arg):
			if err := outsideWorkerPaths(arg, protected); err != nil {
				return err
			}
		case strings.HasPrefix(arg, "-"):
			option, path, set := strings.Cut(arg, "=")
			if strings.ContainsAny(option, "/\\ \t") {
				return errors.New("a stdio server has an unsafe command argument")
			}
			if set {
				if err := outsideWorkerPaths(path, protected); err != nil {
					return err
				}
			}
		default:
			return errors.New("stdio server script and file arguments must use absolute paths outside the checkout")
		}
	}
	return nil
}

func outsideWorkerPaths(path string, protected []string) error {
	if !filepath.IsAbs(path) {
		return errors.New("stdio server commands and files must use absolute paths outside the checkout")
	}
	var roots []string
	for _, directory := range protected {
		if directory == "" {
			continue
		}
		root, err := sandbox.CanonicalPath(directory)
		if err != nil {
			return errors.New("cannot resolve a protected directory for the stdio server")
		}
		roots = append(roots, root)
	}
	if len(roots) == 0 {
		return nil
	}
	// Check the entry and each ancestor: a link in the checkout to an
	// external executable could be replaced by a worker.
	for path = filepath.Clean(path); ; path = filepath.Dir(path) {
		canonical, err := sandbox.CanonicalPath(path)
		if err != nil {
			return errors.New("cannot resolve a stdio server command or file")
		}
		if slices.ContainsFunc(roots, func(root string) bool { return containsPath(root, canonical) }) {
			return errors.New("stdio server commands and files must be outside the checkout and worker home")
		}
		if filepath.Dir(path) == path {
			break
		}
	}
	return nil
}

// importedMCPSecrets reads only the installed file. Keep these literals in
// memory for output redaction, never in the worker or submission record.
func importedMCPSecrets(home, checkout string) (*strings.Replacer, error) {
	data, err := readRegularFile(filepath.Join(home, mcpConfigFile), maxConfigurationBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("cannot read the worker's mcp-config.json")
	}
	servers, err := decodeMCPServers(data)
	if err != nil {
		return nil, err
	}
	if skipped, err := filterMCPServers(servers, checkout, home); err != nil || len(skipped) != 0 {
		return nil, errors.Join(err, errors.New("the worker's imported MCP configuration is unsafe"))
	}
	var secrets []string
	for name, data := range servers {
		server, err := decodeUserMCPServer(name, data)
		if err != nil {
			return nil, err
		}
		for value := range maps.Values(server.Env) {
			secrets = append(secrets, value)
		}
		for name, value := range server.Headers {
			secrets = append(secrets, value)
			if strings.EqualFold(name, "authorization") {
				if _, token, split := strings.Cut(strings.TrimSpace(value), " "); split {
					secrets = append(secrets, strings.TrimSpace(token))
				}
			}
		}
		if server.URL != "" {
			address, _ := url.Parse(server.URL)
			password, _ := address.User.Password()
			secrets = append(secrets, password)
			for _, values := range address.Query() {
				secrets = append(secrets, values...)
			}
		}
	}
	return secretReplacer(secrets), nil
}

func secretReplacer(secrets []string) *strings.Replacer {
	if len(secrets) == 0 {
		return nil
	}
	slices.SortFunc(secrets, func(a, b string) int { return len(b) - len(a) })
	var pairs []string
	for _, value := range secrets {
		if value == "" {
			continue
		}
		pairs = append(pairs, value, "[redacted]")
		escaped, _ := json.Marshal(value)
		pairs = append(pairs, string(escaped[1:len(escaped)-1]), "[redacted]")
	}
	return strings.NewReplacer(pairs...)
}

func (m importedMCP) redact(value string) string {
	if m.secrets != nil {
		return m.secrets.Replace(value)
	}
	return value
}

func (m importedMCP) protectPaths(home string) []string {
	if _, err := os.Lstat(filepath.Join(home, mcpConfigFile)); err != nil {
		return nil
	}
	return []string{filepath.Join(home, mcpConfigFile), filepath.Join(home, "logs"), filepath.Join(home, sessionStateDirectory)}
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
