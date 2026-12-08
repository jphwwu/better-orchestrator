package local

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHiddenWorkerColumnsDefaultToNoneAndAreStoredWithTheOtherSettings(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	t.Setenv(stateDirectoryEnv, root)
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(root, tuiSettingsFile)
	if err := os.WriteFile(path, []byte(`{"context_warning_threshold":65}`), 0600); err != nil {
		t.Fatal(err)
	}

	settings, err := ReadTUISettings()
	if err != nil || settings.HiddenWorkerColumns != "" {
		t.Fatalf("read settings = %+v, %v; want every column shown", settings, err)
	}

	hidden := settings
	hidden.HiddenWorkerColumns = "branch,context"
	if _, err := UpdateTUISettings(settings, hidden); err != nil {
		t.Fatal(err)
	}

	// Another TUI saves only its own change; the column choice stays.
	other := settings
	other.ContextWarningThreshold = 50
	if _, err := UpdateTUISettings(settings, other); err != nil {
		t.Fatal(err)
	}
	reloaded, err := ReadTUISettings()
	if err != nil || reloaded.HiddenWorkerColumns != "branch,context" || reloaded.ContextWarningThreshold != 50 {
		t.Fatalf("reloaded settings = %+v, %v; want the hidden columns and threshold 50", reloaded, err)
	}
}
