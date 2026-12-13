package worker

import (
	"errors"
	"reflect"
	"slices"
	"testing"
)

func TestNativeSessionOwnershipKeepsTheResumeTargetAndRetriesFailedRemovals(t *testing.T) {
	type ownership struct {
		current   string
		abandoned []string
	}
	var recorded []ownership
	r := Request{
		Descriptor:     Descriptor{ResumeSessionID: "previous"},
		RetireSessions: []string{"older", "old", "previous"},
		RecordSession: func(current string, abandoned []string) error {
			recorded = append(recorded, ownership{current, slices.Clone(abandoned)})
			return nil
		},
	}
	if err := r.RecordOpeningSession("new"); err != nil {
		t.Fatal(err)
	}
	err := r.ReplaceStoredSession("new", "previous", func(ids []string) []string {
		if len(recorded) != 2 || !slices.Equal(ids, []string{"older", "old"}) {
			t.Fatalf("deleting %v after recording %+v", ids, recorded)
		}
		return []string{"older"}
	}, func() { t.Fatal("rolled back a recorded session") })
	if err != nil {
		t.Fatal(err)
	}
	want := []ownership{
		{"previous", []string{"older", "old", "new"}},
		{"previous", []string{"older", "old", "new"}},
		{"previous", []string{"older", "new"}},
	}
	if !reflect.DeepEqual(recorded, want) {
		t.Fatalf("ownership = %+v, want %+v", recorded, want)
	}
}

func TestReplaceStoredSessionRollsBackBeforeDeletingAnythingWhenRecordingFails(t *testing.T) {
	saveErr := errors.New("cannot record ownership")
	r := Request{
		RetireSessions: []string{"old"},
		RecordSession:  func(string, []string) error { return saveErr },
	}
	rolledBack := false
	err := r.ReplaceStoredSession("new", "", func(ids []string) []string {
		t.Fatalf("deleted %v before ownership was recorded", ids)
		return ids
	}, func() { rolledBack = true })
	if !errors.Is(err, saveErr) || !rolledBack {
		t.Fatalf("replacement error = %v, rolled back = %t", err, rolledBack)
	}
}
