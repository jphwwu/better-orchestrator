package local

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHeavyCommandLimitDefaultsToTwoAndEveryReadSeesAChange(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	t.Setenv(stateDirectoryEnv, root)
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if got := heavyCommandLimit(); got != 2 {
		t.Fatalf("limit without settings = %d", got)
	}

	settings, err := ReadTUISettings()
	if err != nil || settings.HeavyLimit() != 2 {
		t.Fatalf("read settings = %+v, %v", settings, err)
	}
	revised := settings
	revised.HeavyCommandLimit = 3
	if _, err := UpdateTUISettings(settings, revised); err != nil {
		t.Fatal(err)
	}
	if got := heavyCommandLimit(); got != 3 {
		t.Fatalf("limit after the change = %d", got)
	}

	for _, invalid := range []int{-1, 9} {
		wrong := revised
		wrong.HeavyCommandLimit = invalid
		if _, err := UpdateTUISettings(revised, wrong); err == nil {
			t.Errorf("limit %d was accepted", invalid)
		}
	}
	if got := heavyCommandLimit(); got != 3 {
		t.Fatalf("limit after rejected changes = %d", got)
	}
}

func TestHeavyCommandLimitOutsideTheRangeInTheFileCountsAsTheDefault(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	t.Setenv(stateDirectoryEnv, root)
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, tuiSettingsFile), []byte(`{"context_warning_threshold":80,"heavy_command_limit":12}`), 0600); err != nil {
		t.Fatal(err)
	}
	if got := heavyCommandLimit(); got != 2 {
		t.Fatalf("limit = %d", got)
	}
}
