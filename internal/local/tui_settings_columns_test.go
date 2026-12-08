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

func TestTwoTUIsHidingDifferentColumnsKeepBothChoices(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	t.Setenv(stateDirectoryEnv, root)
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}

	first, err := ReadTUISettings()
	if err != nil {
		t.Fatal(err)
	}
	second := first

	hideBranch, hideRole := first, second
	hideBranch.HiddenWorkerColumns = "branch"
	hideRole.HiddenWorkerColumns = "role"
	if _, err := UpdateTUISettings(first, hideBranch); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateTUISettings(second, hideRole); err != nil {
		t.Fatal(err)
	}

	reloaded, err := ReadTUISettings()
	if err != nil || !reloaded.HiddenWorkerColumns.Has("branch") || !reloaded.HiddenWorkerColumns.Has("role") {
		t.Fatalf("settings = %+v, %v; want branch and role hidden", reloaded, err)
	}

	// Showing a column again leaves the other TUI's hidden column alone.
	showBranch := reloaded
	showBranch.HiddenWorkerColumns = reloaded.HiddenWorkerColumns.Toggle("branch")
	saved, err := UpdateTUISettings(reloaded, showBranch)
	if err != nil || saved.HiddenWorkerColumns != "role" {
		t.Fatalf("saved = %+v, %v; want only role hidden", saved, err)
	}
}

func TestWorkerColumnsParseTrimAndToggle(t *testing.T) {
	set := ParseWorkerColumns(" branch, context ,,branch")
	if set != "branch,context" || !set.Has("context") || set.Has("cont") || set.Has("") {
		t.Fatalf("parsed set = %q", set)
	}
	if got := set.Toggle("context").Toggle("role"); got != "branch,role" {
		t.Fatalf("toggled set = %q", got)
	}
}
