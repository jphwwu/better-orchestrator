package sandbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestInspectGitBrokerWIPStepsLeavesJournalUntouched(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, brokerStateDir, brokerJournal)
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		kind brokerStepKind
		want string
	}{
		{commitWIP, "Git broker WIP creation is pending or interrupted"},
		{resetWIP, "Git broker WIP dissolution is pending or interrupted"},
		{resetWIP + 1, "Git broker has an unrecognized pending step"},
	} {
		journal, err := json.Marshal(brokerProcess{Kind: step.kind, Group: 0, Started: 1})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, journal, 0600); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if got, err := InspectGitOperation(dir); err != nil || got != step.want {
				t.Fatalf("inspection = %q, %v; want %q", got, err, step.want)
			}
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != string(journal) {
			t.Fatalf("inspection changed the journal: %s %v", got, err)
		}
	}
}
