package local

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestWorkerGroupingMigratesTheLegacyFlatPreferenceOnSave(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}

	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", root)
	path := filepath.Join(root, tuiSettingsFile)
	err := os.WriteFile(path, []byte(`{"context_warning_threshold":65,"theme":"paper","flat_worker_list":true}`), 0600)
	if err != nil {
		t.Fatal(err)
	}

	saved, err := ReadTUISettings()
	if err != nil || saved.WorkerGrouping != GroupFlat {
		t.Fatalf("read legacy settings = %+v, %v", saved, err)
	}

	revised := saved
	revised.ContextWarningThreshold++
	if _, err := UpdateTUISettings(saved, revised); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if _, legacy := fields["flat_worker_list"]; legacy || fields["worker_grouping"] != "flat" || fields["theme"] != "paper" || fields["context_warning_threshold"] != 66.0 {
		t.Fatalf("rewritten settings = %s", data)
	}
}

func TestWorkerGroupingDefaultsAndExplicitMode(t *testing.T) {
	for _, tt := range []struct {
		name, settings string
		want           WorkerGrouping
	}{
		{"default", "{}", GroupByConversation},
		{"legacy grouped", `{"flat_worker_list":false}`, GroupByConversation},
		{"explicit takes precedence", `{"worker_grouping":"state","flat_worker_list":true}`, GroupByState},
		{"unrecognized", `{"worker_grouping":"unknown"}`, GroupByConversation},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), tuiSettingsFile)
			if err := os.WriteFile(path, []byte(tt.settings), 0600); err != nil {
				t.Fatal(err)
			}

			settings, err := readTUISettings(path)
			if err != nil || settings.WorkerGrouping != tt.want {
				t.Fatalf("worker grouping = %q, %v", settings.WorkerGrouping, err)
			}
		})
	}
}

func TestScreenIsSavedAloneAndAnUnknownOneReadsAsTheMainScreen(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", root)

	original := TUISettings{ContextWarningThreshold: 70, Theme: ThemePaper, WorkerGrouping: GroupByState}
	if _, err := UpdateTUISettings(TUISettings{}, original); err != nil {
		t.Fatal(err)
	}

	// Another TUI changes the threshold meanwhile; saving the screen keeps it.
	other := original
	other.ContextWarningThreshold = 50
	if _, err := UpdateTUISettings(original, other); err != nil {
		t.Fatal(err)
	}

	revised := original
	revised.Screen = ScreenInbox
	if _, err := UpdateTUISettings(original, revised); err != nil {
		t.Fatal(err)
	}

	want := other
	want.Screen = ScreenInbox
	saved, err := ReadTUISettings()
	if err != nil || saved != want {
		t.Fatalf("saved settings = %+v, %v; want %+v", saved, err, want)
	}
	if _, err := UpdateTUISettings(saved, TUISettings{ContextWarningThreshold: 70, Screen: "sidebar"}); err == nil {
		t.Fatal("an unknown screen was saved")
	}

	path := filepath.Join(t.TempDir(), tuiSettingsFile)
	if err := os.WriteFile(path, []byte(`{"context_warning_threshold":65,"screen":"sidebar"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if settings, err := readTUISettings(path); err != nil || settings.Screen != ScreenMain {
		t.Fatalf("an unknown screen reads as %q, %v", settings.Screen, err)
	}
}

func TestInboxFilterIsSavedAloneAndAnUnknownOneReadsAsAllWorkers(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", root)

	original := TUISettings{ContextWarningThreshold: 70, WorkerGrouping: GroupByState, Screen: ScreenInbox}
	if _, err := UpdateTUISettings(TUISettings{}, original); err != nil {
		t.Fatal(err)
	}

	// Another TUI switches back to the main screen meanwhile; saving the
	// filter keeps that.
	other := original
	other.Screen = ScreenMain
	if _, err := UpdateTUISettings(original, other); err != nil {
		t.Fatal(err)
	}

	revised := original
	revised.InboxFilter = InboxNeedsReading
	if _, err := UpdateTUISettings(original, revised); err != nil {
		t.Fatal(err)
	}

	want := other
	want.InboxFilter = InboxNeedsReading
	saved, err := ReadTUISettings()
	if err != nil || saved != want {
		t.Fatalf("saved settings = %+v, %v; want %+v", saved, err, want)
	}
	if _, err := UpdateTUISettings(saved, TUISettings{ContextWarningThreshold: 70, InboxFilter: "unread"}); err == nil {
		t.Fatal("an unknown Inbox filter was saved")
	}

	path := filepath.Join(t.TempDir(), tuiSettingsFile)
	if err := os.WriteFile(path, []byte(`{"context_warning_threshold":65,"inbox_filter":"unread"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if settings, err := readTUISettings(path); err != nil || settings.InboxFilter != InboxAllWorkers {
		t.Fatalf("an unknown Inbox filter reads as %q, %v", settings.InboxFilter, err)
	}
}
