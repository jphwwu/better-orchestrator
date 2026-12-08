package main

import "testing"

func TestDemoRejectsArgumentsBeforeOpeningTheTerminal(t *testing.T) {
	err := run(t.Context(), []string{"demo", "--session", "shared"})
	if err == nil || err.Error() != "usage: better-orchestrator demo" {
		t.Fatalf("demo with arguments returned %v, want demo usage", err)
	}
}
