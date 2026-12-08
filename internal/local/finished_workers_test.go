package local

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRunningServiceReadsTheSavedFinishedWorkerDelay(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	t.Setenv(stateDirectoryEnv, root)
	if got := finishedWorkerDelay(); got != 24*time.Hour {
		t.Fatalf("new installation delay = %s", got)
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		settings string
		want     time.Duration
	}{
		{`{"theme":"paper"}`, 24 * time.Hour},
		{`{"auto_close_finished":"off"}`, 0},
		{`{"auto_close_finished":"7d"}`, 7 * 24 * time.Hour},
		{`{"auto_close_finished":"1h"}`, time.Hour},
		{`{"auto_close_finished":"unknown"}`, 0},
		{"unreadable settings", 0},
	} {
		if err := os.WriteFile(filepath.Join(root, tuiSettingsFile), []byte(tc.settings), 0600); err != nil {
			t.Fatal(err)
		}
		if got := finishedWorkerDelay(); got != tc.want {
			t.Errorf("delay with %s = %s, want %s", tc.settings, got, tc.want)
		}
	}
}
