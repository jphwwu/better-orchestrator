package codex

import (
	"bufio"
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// A turn/steer that left for Codex and got no answer may or may not have
// reached the turn, however the wait for it ended.
func TestMessageCodexDidNotAnswerIsUnconfirmed(t *testing.T) {
	for _, test := range []struct {
		name string
		end  func(session *Session, cancel context.CancelFunc)
	}{
		{"App Server ended", func(session *Session, _ context.CancelFunc) { close(session.readDone) }},
		{"wait given up", func(_ *Session, cancel context.CancelFunc) { cancel() }},
	} {
		t.Run(test.name, func(t *testing.T) {
			output, input, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { output.Close(); input.Close() })
			session := &Session{context: t.Context(), thread: "thread", input: input, readDone: make(chan struct{})}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			sent := make(chan error, 1)
			go func() { sent <- session.sendNow(ctx, "turn-1", "Use the second approach.") }()
			if _, err := bufio.NewReader(output).ReadString('\n'); err != nil {
				t.Fatal(err)
			}
			test.end(session, cancel)

			if err := <-sent; !errors.Is(err, worker.ErrDeliveryUnconfirmed) {
				t.Fatalf("send now = %v, want an unconfirmed message", err)
			}
		})
	}
}
