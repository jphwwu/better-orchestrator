package claudecode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func readDirectoryPermissions(t *testing.T, role worker.Role, directories []string) map[string][]string {
	t.Helper()
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	if err := os.WriteFile(filepath.Join(config, "settings.json"), []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	settings, _, err := readSettings(config, string(role), nil, directories)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct{ Permissions map[string][]string }
	if err := json.Unmarshal([]byte(settings), &parsed); err != nil {
		t.Fatal(err)
	}
	return parsed.Permissions
}

func TestSettingsGrantReadDirectoriesToEveryRoleAndDenyEditsThere(t *testing.T) {
	directories := []string{"/state/.review-worker_1", "/Users/me/tickets"}
	denied := []string{"Edit(//state/.review-worker_1/**)", "Edit(//Users/me/tickets/**)"}

	read := readDirectoryPermissions(t, worker.ReadOnly, directories)
	if want := map[string][]string{"additionalDirectories": directories, "deny": denied}; !reflect.DeepEqual(read, want) {
		t.Errorf("read-only permissions = %+v, want %+v", read, want)
	}
	if got := readDirectoryPermissions(t, worker.ReadOnly, nil); got != nil {
		t.Errorf("read-only permissions without a directory = %+v", got)
	}

	// A writer reads the directories through Claude Code's own grant; the deny
	// rules keep acceptEdits from applying an edit there, and its profile
	// denies the write in any case.
	writing := readDirectoryPermissions(t, worker.Writing, directories)
	if !reflect.DeepEqual(writing["additionalDirectories"], directories) || !reflect.DeepEqual(writing["deny"], denied) {
		t.Errorf("writing permissions = %+v", writing)
	}
	if want := []string{"Bash(git add:*)", "Bash(git commit:*)"}; !reflect.DeepEqual(writing["ask"], want) {
		t.Errorf("writing ask rules = %q, want %q", writing["ask"], want)
	}
}
