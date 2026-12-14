package copilot

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestCopilotCreditWriteErrorsOnlyReportUnsavedExhaustion(t *testing.T) {
	writeErr := errors.New("credit history blocked")
	for _, test := range []struct {
		name, task string
		fail       func(int, worker.SessionCredits) bool
		wantError  bool
	}{
		{"ordinary write recovers", "First question.", func(n int, _ worker.SessionCredits) bool { return n == 1 }, false},
		{"canceled write fails", copilottest.WaitTask, func(int, worker.SessionCredits) bool { return true }, false},
		{"cap write recovers", copilottest.ExhaustCreditsTask, func(n int, state worker.SessionCredits) bool {
			return n == 2 && state.Exhausted != ""
		}, false},
		{"cap stays unsaved", copilottest.ExhaustCreditsTask, func(_ int, state worker.SessionCredits) bool {
			return state.Exhausted != ""
		}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			d := f.descriptor(AutoModel)
			if test.task == copilottest.ExhaustCreditsTask {
				d.MaxCredits = 30
			}
			session, _, err := f.open(d, "")
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var seen observed
			req := seen.request(f, d, test.task, ctx)
			if test.task == copilottest.WaitTask {
				req.ObserveReply = func(string) { cancel() }
			}
			writes := 0
			req.RecordCopilotCredits = func(_ string, state worker.SessionCredits, _ worker.RequestUsage) error {
				writes++
				if test.fail(writes, state) {
					return writeErr
				}
				return nil
			}
			_, _, err = (Backend{}).Run(session, req)
			if test.task == copilottest.ExhaustCreditsTask {
				if err == nil || !strings.Contains(err.Error(), "Session limit reached") || errors.Is(err, writeErr) != test.wantError {
					t.Fatalf("cap error = %v, want unsaved exhaustion = %t", err, test.wantError)
				}
			} else if err != nil {
				t.Fatalf("ordinary credit write changed the turn result: %v", err)
			}
		})
	}
}
