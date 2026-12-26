package codex

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// An outdated or hanging Codex CLI is named with a next step, and starting it
// again is left to the user.
func TestCodexStartFailureNamesTheNextStep(t *testing.T) {
	for _, test := range []struct {
		name, body, want string
		timeout          time.Duration
	}{
		{"exits", "exit 2", "check codex --version and update it", 30 * time.Second},
		{"prints no protocol", "echo 'usage: codex'\nexec sleep 60", "check codex --version and update it", 30 * time.Second},
		{"stays silent", "exec sleep 60", "check codex login status and the network", 2 * time.Second},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			starts := filepath.Join(directory, "starts")
			binary := filepath.Join(directory, "codex")
			script := "#!/bin/sh\necho start >>'" + starts + "'\n" + test.body + "\n"
			if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			startup, cancel := context.WithTimeout(t.Context(), test.timeout)
			defer cancel()

			session, err := Open(t.Context(), startup, binary, worker.Descriptor{Role: worker.ReadOnly}, directory,
				sandbox.GitMetadata{}, ModelSettings{}, ModelSettings{}, "", nil)
			if err == nil {
				session.Close()
				t.Fatal("a broken Codex CLI opened a session")
			}
			if !strings.Contains(err.Error(), test.want) || !strings.Contains(err.Error(), "send the task again") {
				t.Errorf("start failure = %v, want %q and the retry", err, test.want)
			}
			// The silent script may be killed before it logs on a busy machine.
			if data, readErr := os.ReadFile(starts); test.name == "exits" && (readErr != nil || string(data) != "start\n") {
				t.Errorf("starts = %q, %v; want exactly one", data, readErr)
			}
		})
	}
}
