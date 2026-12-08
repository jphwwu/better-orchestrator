package claudecode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestSettingsGrantReadDirectoriesToReadOnlyWorkersOnly(t *testing.T) {
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	if err := os.WriteFile(filepath.Join(config, "settings.json"), []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	directories := []string{"/state/.review-worker_1"}

	read := func(role worker.Role, directories []string) map[string][]string {
		t.Helper()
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

	if got := read(worker.ReadOnly, directories); !reflect.DeepEqual(got, map[string][]string{"additionalDirectories": directories}) {
		t.Errorf("read-only permissions = %+v", got)
	}
	if got := read(worker.ReadOnly, nil); got != nil {
		t.Errorf("read-only permissions without a directory = %+v", got)
	}
	if got := read(worker.Writing, directories); got["additionalDirectories"] != nil {
		t.Errorf("a writing worker got read directories: %+v", got)
	}
}
