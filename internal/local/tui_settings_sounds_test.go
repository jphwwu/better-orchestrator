package local

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestWorkerSoundsPreferenceDefaultsToOffAndIsStoredWithTheOtherSettings(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	t.Setenv(stateDirectoryEnv, root)
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}

	// Settings written before the preference existed keep it off.
	path := filepath.Join(root, tuiSettingsFile)
	if err := os.WriteFile(path, []byte(`{"context_warning_threshold":65,"theme":"paper"}`), 0600); err != nil {
		t.Fatal(err)
	}

	settings, err := ReadTUISettings()
	if err != nil || settings.WorkerSounds {
		t.Fatalf("read settings = %+v, %v; want worker sounds off", settings, err)
	}

	enabled := settings
	enabled.WorkerSounds = true
	saved, err := UpdateTUISettings(settings, enabled)
	if err != nil || !saved.WorkerSounds {
		t.Fatalf("saved settings = %+v, %v; want worker sounds on", saved, err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["worker_sounds"] != true || fields["theme"] != "paper" || fields["context_warning_threshold"] != 65.0 {
		t.Fatalf("settings file = %s, want the sound preference beside the other settings", data)
	}

	// Another TUI saves only its own change; the sound preference stays.
	other := saved
	other.ContextWarningThreshold = 50
	if _, err := UpdateTUISettings(saved, other); err != nil {
		t.Fatal(err)
	}
	reloaded, err := ReadTUISettings()
	if err != nil || !reloaded.WorkerSounds || reloaded.ContextWarningThreshold != 50 {
		t.Fatalf("reloaded settings = %+v, %v; want worker sounds on and threshold 50", reloaded, err)
	}
}
