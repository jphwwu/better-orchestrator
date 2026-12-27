package opencode

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync"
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

// injectionFixture answers the first prompt with a reply chunk, then waits
// for a _session/steering request, answers it injected and ends the prompt.
// With updateAfter OpenCode works on the message before the prompt ends;
// without it the message stays queued until the next prompt, which the
// fixture answers with the reply to the message.
func injectionFixture(t *testing.T, updateAfter bool) *Session {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	chunk := func(text string) string {
		return `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"` + text + `"}}}}`
	}
	process := exec.CommandContext(ctx, "/bin/sh", "-c", `
while IFS= read -r line; do
  case "$line" in
  *'"_session/steering"'*)
    id=$(printf '%s' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
    printf '{"jsonrpc":"2.0","id":"%s","result":{"outcome":"injected"}}\n' "$id"
    if [ -n "$UPDATE_AFTER" ]; then printf '%s\n' "$TAKEN"; fi
    printf '{"jsonrpc":"2.0","id":1,"result":{"stopReason":"end_turn"}}\n';;
  *'"session/prompt"'*'Continue with the message sent during your turn.'*)
    printf '%s\n' "$ANSWER"
    printf '{"jsonrpc":"2.0","id":2,"result":{"stopReason":"end_turn"}}\n';;
  *'"session/prompt"'*)
    printf '%s\n' "$WORKING";;
  esac
done
`)
	process.Env = append(process.Environ(), "WORKING="+chunk("Working."), "TAKEN="+chunk(" Took the second approach."),
		"ANSWER="+chunk("Did the second approach."))
	if updateAfter {
		process.Env = append(process.Env, "UPDATE_AFTER=1")
	}
	session, err := startProcess(ctx, process, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	session.sessionID, session.canSteer, session.Steering = "session-1", true, &worker.Steering{}
	return session
}

// A message OpenCode took as its prompt ended without working on it runs in
// another prompt of the same request, whose answer is the reply.
func TestOpenCodeRunsAMessageSentNowThatTheEndingPromptMissed(t *testing.T) {
	for _, test := range []struct {
		name        string
		updateAfter bool
		reply       string
	}{
		{"missed by the ending prompt", false, "Did the second approach."},
		{"taken by the running prompt", true, "Working. Took the second approach."},
	} {
		t.Run(test.name, func(t *testing.T) {
			session := injectionFixture(t, test.updateAfter)
			working := make(chan struct{})
			var once sync.Once
			type outcome struct {
				reply string
				err   error
			}
			done := make(chan outcome, 1)
			go func() {
				reply, err := session.Run(t.Context(), "Review the README.", nil, func(string) { once.Do(func() { close(working) }) })
				done <- outcome{reply, err}
			}()
			<-working

			if err := session.Steering.Send(t.Context(), "Use the second approach."); err != nil {
				t.Fatal(err)
			}
			result := <-done
			if result.err != nil || result.reply != test.reply {
				t.Fatalf("Run = %q, %v; want %q", result.reply, result.err, test.reply)
			}
		})
	}
}

func TestOpenCodeSaysBeforeTheTurnWhetherItsSessionSteers(t *testing.T) {
	if reason := (Backend{}).SendNowUnavailable(&Session{}, worker.Descriptor{}); reason != noSteering {
		t.Fatalf("session without steering = %q", reason)
	}
	for _, session := range []worker.Session{nil, &Session{canSteer: true}} {
		if reason := (Backend{}).SendNowUnavailable(session, worker.Descriptor{}); reason != "" {
			t.Fatalf("session %v = %q", session, reason)
		}
	}
}

// A _session/steering that left for OpenCode without a usable answer may or
// may not have reached the turn.
func TestMessageOpenCodeDidNotAnswerIsUnconfirmed(t *testing.T) {
	for _, test := range []struct{ name, onSteering string }{
		{"OpenCode ended", `exit 0`},
		{"unusable answer", `printf '{"jsonrpc":"2.0","id":"%s","result":{}}\n' "$id"`},
		{"unknown outcome", `printf '{"jsonrpc":"2.0","id":"%s","result":{"outcome":"deferred"}}\n' "$id"`},
		{"wait given up", `:`},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			process := exec.CommandContext(ctx, "/bin/sh", "-c", `
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
  `+test.onSteering+`
done
`)
			session, err := startProcess(ctx, process, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(session.Close)
			session.sessionID, session.canSteer, session.Steering = "session-1", true, &worker.Steering{}
			defer session.offerSendNow()()

			sending, give := context.WithTimeout(ctx, time.Second)
			defer give()
			err = session.Steering.Send(sending, "Use the second approach.")
			if !errors.Is(err, worker.ErrDeliveryUnconfirmed) {
				t.Fatalf("send now = %v, want an unconfirmed message", err)
			}
		})
	}
}
