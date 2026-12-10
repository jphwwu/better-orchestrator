//go:build darwin

package opencode

import (
	"strings"
	"testing"
)

func TestInterruptedSiblingNamesTheCallRunInTheHostSandbox(t *testing.T) {
	f := newACPFixture(t)
	updates := f.recordTools()
	f.withHostSandbox(t)
	const command = "sh -c 'exit 0'"
	f.ask(t, 4, "execute", "shell", command, shellInputFor(f, command))
	f.finishHostRuns(t)

	f.interrupt(t, "call-2", "go test ./...")

	got := finishedOutput(t, *updates, "call-2")
	if want := `Interrupted after "sh -c 'exit 0'" in the same batch ran in the host sandbox (step call-1)`; !strings.Contains(got, want) {
		t.Fatalf("output = %q, want it to contain %q", got, want)
	}
}
