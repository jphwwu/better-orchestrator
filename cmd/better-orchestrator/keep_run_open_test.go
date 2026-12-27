package main

// Acceptance cases of ticket 97: the CLI passes the per-run setting on a start,
// leaves it unset by default, and refuses it where it would be ignored.

import (
	"strings"
	"testing"
)

func TestStartPassesKeepRunOpenAndRefusesItForAPreview(t *testing.T) {
	args := []string{"--repo", t.TempDir(), "--task", "Write", "--role", "writing", "--run", "night", "--keep-run-open"}

	starter := &profileTestStarter{}
	if err := runStart(t.Context(), starter, args); err != nil || !starter.start.KeepRunOpen || starter.start.RunLabel != "night" {
		t.Fatalf("start = %+v, %v", starter.start, err)
	}

	starter = &profileTestStarter{}
	if err := runStart(t.Context(), starter, args[:len(args)-1]); err != nil || starter.start.KeepRunOpen {
		t.Fatalf("start without the option = %+v, %v", starter.start, err)
	}

	err := runStart(t.Context(), &profileTestStarter{}, append(args, "--preview"))
	if err == nil || !strings.Contains(err.Error(), "--keep-run-open applies only to actual starts") {
		t.Fatalf("preview = %v", err)
	}
}
