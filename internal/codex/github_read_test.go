package codex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestGitHubReadCodexToolRequiresOptionAndActiveTurn(t *testing.T) {
	t.Setenv("GH_CONFIG_DIR", t.TempDir())
	for _, role := range []WorkerPolicy{ReadOnly, WorkspaceWrite} {
		s := neverSession(t, worker.Descriptor{})
		options := role.threadOptions(s.checkout, "", s.private, "", "never", ModelSettings{}, "", false)
		if slices.Contains(toolNames(options), "github_read") {
			t.Fatal("unrequested tool")
		}
		s.githubRead = []string{"org/repo"}
		if err := s.configureGitHubRead(options, role); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(toolNames(options), "github_read") {
			t.Fatal("missing tool")
		}
		if got := options["config"].(map[string]any)["default_permissions"]; got != options["permissions"] {
			t.Fatalf("default_permissions = %v, want the selected profile %v", got, options["permissions"])
		}
		cfg, _ := json.Marshal(options["config"])
		dir, _ := filepath.EvalSymlinks(os.Getenv("GH_CONFIG_DIR"))
		if !strings.Contains(string(cfg), `"`+dir+`":"none"`) {
			t.Fatalf("missing file denial in %s", cfg)
		}
		raw := json.RawMessage(`{"threadId":"thread","turnId":"other","callId":"1","tool":"github_read","arguments":{"operation":"issue_view","repository":"org/repo","number":1}}`)
		if err := s.handleGitHubRead(raw, func(reply any) error {
			v, _ := json.Marshal(reply)
			if !strings.Contains(string(v), `"success":false`) {
				t.Fatalf("foreign turn: %s", v)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}
