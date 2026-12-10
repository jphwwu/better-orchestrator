package opencode

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// steeringFixture starts a scripted ACP agent that answers every
// _session/steering request for the expected message with outcome.
func steeringFixture(t *testing.T, outcome string) *Session {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	process := exec.CommandContext(ctx, "/bin/sh", "-c", `
while IFS= read -r line; do
  case "$line" in
  *'"_session/steering"'*'"text":"Use the second approach."'*'"sessionId":"session-1"'*)
    id=$(printf '%s' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
    printf '{"jsonrpc":"2.0","id":"%s","result":{"outcome":"%s"}}\n' "$id" "$OUTCOME";;
  esac
done
`)
	process.Env = append(process.Environ(), "OUTCOME="+outcome)
	session, err := startProcess(ctx, process, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	session.sessionID, session.canSteer = "session-1", true
	return session
}

func TestOpenCodeSteersTheRunningPrompt(t *testing.T) {
	for _, test := range []struct {
		outcome string
		want    error
	}{
		{"injected", nil},
		{"promptRequired", worker.ErrNoRunningTurn},
	} {
		t.Run(test.outcome, func(t *testing.T) {
			session := steeringFixture(t, test.outcome)
			session.Steering = &worker.Steering{}
			detach := session.offerSendNow()
			defer detach()

			err := session.Steering.Send(t.Context(), "Use the second approach.")
			if !errors.Is(err, test.want) || (test.want == nil && err != nil) {
				t.Fatalf("send now = %v, want %v", err, test.want)
			}
		})
	}
}

func TestOpenCodeWithoutSteeringCannotTakeMessages(t *testing.T) {
	session := &Session{Steering: &worker.Steering{}}
	session.offerSendNow()()
	if reason := session.Steering.Unavailable(); !strings.Contains(reason, steeringMethod) {
		t.Fatalf("unavailable = %q", reason)
	}
}
