package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

var credentialSourceWorkers = map[string]string{
	"codex_default":   `"runtime":"codex","role":"read-only"`,
	"codex_selected":  `"runtime":"codex","role":"read-only","mcp_servers":["docs"]`,
	"codex_disabled":  `"runtime":"codex","role":"read-only","mcp_servers":[]`,
	"opencode_reader": `"runtime":"opencode","role":"read-only"`,
	"opencode_writer": `"runtime":"opencode","role":"writing","worktree":{"path":"missing-fixture","branch":"fixture"},"worktree_removed":true`,
}

// credentialSourceService restores one ended request per worker kind, so no
// runtime runs any more when the report is made.
func credentialSourceService(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	for name, settings := range credentialSourceWorkers {
		record := `{"worker":{"id":"worker_` + name + `",` + settings + `,"closed":true},` +
			`"request":{"worker_id":"worker_` + name + `","request_id":"request_` + name + `","status":"canceled"},"delivered":false}`
		if err := os.WriteFile(filepath.Join(dir, "request_"+name+".json"), []byte(record), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	service, err := NewService(t.Context(), dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return service
}

// Status and diagnosis name what the service supplied apart from what the
// runtime loads itself, and reading either delivers nothing.
func TestCredentialSourcesSeparateSuppliedFromRuntimeLoaded(t *testing.T) {
	service := credentialSourceService(t)
	delivered := func(id string) bool {
		service.mu.Lock()
		defer service.mu.Unlock()
		return service.requests[id].request.delivered
	}

	for _, tt := range []struct {
		name                           string
		supplied, loaded               []string
		absentSupplied, absentAnywhere []string
	}{
		{
			name:           "codex_default",
			supplied:       []string{"environment"},
			loaded:         []string{"auth.json", "MCP servers: unknown. Without an mcp_servers selection"},
			absentSupplied: []string{"MCP"},
		},
		{
			name:           "codex_selected",
			supplied:       []string{"selected MCP servers"},
			loaded:         []string{"auth.json", "plugin server or codex_apps"},
			absentAnywhere: []string{"Without an mcp_servers selection"},
		},
		{
			name:           "codex_disabled",
			loaded:         []string{"auth.json"},
			absentAnywhere: []string{"MCP"},
		},
		{
			name:           "opencode_reader",
			supplied:       []string{"OPENCODE_CONFIG_CONTENT"},
			loaded:         []string{"credential store (auth.json or its database)"},
			absentSupplied: []string{"auth.json", "stored account"},
		},
		{
			name:     "opencode_writer",
			supplied: []string{"OPENCODE_CONFIG_CONTENT", "stored account of the selected provider"},
			loaded:   []string{"cloud credential files"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			id := "request_" + tt.name
			if delivered(id) {
				t.Fatal("fixture request is already delivered")
			}
			status, err := service.Status(id)
			if err != nil {
				t.Fatal(err)
			}
			diagnosis, err := service.Diagnose(id)
			if err != nil {
				t.Fatal(err)
			}
			sources := diagnosis.CredentialSources
			if sources == nil || !strings.HasPrefix(sources.Notice, "Check before sharing.") {
				t.Fatalf("credential sources = %+v", sources)
			}
			if !reflect.DeepEqual(status.CredentialSources, sources) ||
				!reflect.DeepEqual(status.CoordinatorResult(false).CredentialSources, sources) {
				t.Fatalf("status sources = %+v, diagnosis sources = %+v", status.CredentialSources, sources)
			}

			supplied := strings.Join(sources.ServiceSupplied, "\n")
			loaded := strings.Join(sources.RuntimeLoaded, "\n")
			for _, want := range tt.supplied {
				if !strings.Contains(supplied, want) {
					t.Errorf("service_supplied lacks %q: %q", want, supplied)
				}
			}
			for _, want := range tt.loaded {
				if !strings.Contains(loaded, want) {
					t.Errorf("runtime_loaded lacks %q: %q", want, loaded)
				}
			}
			for _, unwanted := range tt.absentSupplied {
				if strings.Contains(supplied, unwanted) {
					t.Errorf("service_supplied claims %q: %q", unwanted, supplied)
				}
			}
			for _, unwanted := range tt.absentAnywhere {
				if strings.Contains(supplied+"\n"+loaded, unwanted) {
					t.Errorf("sources name %q: %q, %q", unwanted, supplied, loaded)
				}
			}
			if delivered(id) {
				t.Fatal("inspection delivered the request")
			}
		})
	}
}

// The credential stores are named pipes: opening one to read it would block,
// so a report that looked into a store would not return. Replacing them with
// other content afterwards changes nothing in the report.
func TestCredentialSourcesReadNoCredentialStore(t *testing.T) {
	// The service starts first: it resolves paths from HOME for the process.
	service := credentialSourceService(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))

	var stores []string
	for _, name := range []string{
		".codex/auth.json", ".codex/config.toml",
		"data/opencode/auth.json", "data/opencode/opencode.db", "config/opencode/opencode.json",
	} {
		path := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
		stores = append(stores, path)
	}

	report := func() string {
		t.Helper()
		type answer struct {
			data []byte
			err  error
		}
		done := make(chan answer, 1)
		go func() {
			var reports []any
			for _, name := range []string{"codex_default", "codex_selected", "opencode_reader", "opencode_writer"} {
				status, err := service.Status("request_" + name)
				if err != nil {
					done <- answer{err: err}
					return
				}
				diagnosis, err := service.Diagnose("request_" + name)
				if err != nil {
					done <- answer{err: err}
					return
				}
				reports = append(reports, status.CredentialSources, diagnosis.CredentialSources)
			}
			data, err := json.Marshal(reports)
			done <- answer{data, err}
		}()
		select {
		case got := <-done:
			if got.err != nil {
				t.Fatal(got.err)
			}
			return string(got.data)
		case <-time.After(30 * time.Second):
			t.Fatal("the report did not return: it opened a credential store")
			return ""
		}
	}

	before := report()
	const canary = "synthetic-store-value-6143"
	for _, path := range stores {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{"OPENAI_API_KEY":"`+canary+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if after := report(); after != before || strings.Contains(after, canary) {
		t.Fatal("the report depends on the content of a credential store")
	}
}
