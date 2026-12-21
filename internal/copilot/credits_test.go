package copilot

import (
	"context"
	"encoding/json"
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

// A subagent's call that runs between two requests and brings no checkpoint
// leaves the next request's baseline unknown.
func TestCopilotCallBetweenRequestsLeavesTheNextBaselineUnknown(t *testing.T) {
	session := &Session{sessionID: "session-1"}
	session.creditMeter.state = worker.FreshSessionCredits()
	event := func(kind, agent string, total int64) message {
		data, err := json.Marshal(object{"sessionId": "session-1", "agentId": agent, "type": kind, "data": object{"totalNanoAiu": total}})
		if err != nil {
			t.Fatal(err)
		}
		return message{Method: sessionEventMethod, Params: data}
	}
	ask := func(total int64) *worker.Credits {
		turn := &turn{session: session, open: map[string]bool{}}
		turn.sessionEvent(event("model.call_start", "", 0).Params)
		turn.sessionEvent(event("model.call_finished", "", 0).Params)
		turn.sessionEvent(event("session.usage_checkpoint", "", total).Params)
		turn.credits.finish(session, false)
		return turn.credits.reading
	}

	if first := ask(10); first.State != worker.CreditsExact || *first.NanoAIU != 10 {
		t.Fatalf("first request = %+v, want 10 exact", first)
	}
	session.handleIdle(event("model.call_start", "subagent", 0))
	session.handleIdle(event("model.call_finished", "subagent", 0))
	if second := ask(15); second.State != worker.CreditsPartial || second.NanoAIU != nil {
		t.Errorf("second request = %+v, want an unknown share", second)
	}
	if third := ask(17); third.State != worker.CreditsExact || *third.NanoAIU != 2 {
		t.Errorf("third request = %+v, want 2 exact", third)
	}
}

// A turn Copilot starts by itself after a canceled request costs that request,
// or leaves its count partial. The next one pays only for its own calls.
func TestCreditsOfCopilotsOwnTurnStayWithTheRequestBefore(t *testing.T) {
	for _, measured := range []bool{true, false} {
		session := &Session{sessionID: "session-1"}
		session.creditMeter.state = worker.FreshSessionCredits()
		event := func(kind string, total int64) message {
			data, _ := json.Marshal(object{"sessionId": "session-1", "type": kind, "data": object{"totalNanoAiu": total}})
			return message{Method: sessionEventMethod, Params: data}
		}
		ask := func(total int64, canceled bool) *turn {
			turn := &turn{session: session, open: map[string]bool{}}
			turn.sessionEvent(event("model.call_start", 0).Params)
			turn.sessionEvent(event("model.call_finished", 0).Params)
			turn.sessionEvent(event("session.usage_checkpoint", total).Params)
			turn.credits.finish(session, canceled)
			return turn
		}

		stopped := ask(10, true)
		if !session.handleIdle(event("model.call_start", 0)) {
			t.Error("a model call after the last answer is not noticed")
		}
		if measured {
			session.handleIdle(event("model.call_finished", 0))
			session.handleIdle(event("session.usage_checkpoint", 14))
		}
		want := int64(10)
		if measured {
			want = 14
		}
		if reading := stopped.credits.reading; reading.State != worker.CreditsPartial || reading.NanoAIU == nil || *reading.NanoAIU != want {
			t.Errorf("measured %v: canceled request = %+v, want %d partial", measured, reading, want)
		}
		next := ask(17, false).credits.reading
		if measured && (next.State != worker.CreditsExact || *next.NanoAIU != 3) || !measured && (next.State != worker.CreditsPartial || next.NanoAIU != nil) {
			t.Errorf("measured %v: next request = %+v, want only its own credits", measured, next)
		}
	}
}

// From about half of the cap on Copilot names the credits used so far as a
// message of its own. The request goes on and completes with the model's
// report, and the worker takes further requests.
func TestCopilotSpendingNoticeIsNeitherTheLimitNorTheReply(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor(AutoModel)
	d.MaxCredits = 30
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	var seen observed
	next, reply, err := (Backend{}).Run(session, seen.request(f, d, copilottest.SpendingNoticeTask, t.Context()))
	if next != nil {
		defer next.Close()
	}
	if err != nil || reply != copilottest.CreditLimitReport {
		t.Fatalf("reply = %q, %v; want only the report", reply, err)
	}
	if _, _, err := (Backend{}).Run(next, seen.request(f, d, "Go on.", t.Context())); err != nil {
		t.Errorf("follow-up below the cap = %v", err)
	}
}

// Copilot writes its limit notice as a message of its own after the model's
// report. The turn is cut off by the limit: the report stays in the reply, the
// error names the limit, and the worker takes no further request.
// Without a cap Copilot sends no limit notice, so a last message that only
// starts like one is the model's text: the request completes and the worker
// takes further requests.
func TestCopilotReplyThatQuotesTheLimitNoticeWithoutACapCompletes(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor(AutoModel)
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	var seen observed
	next, reply, err := (Backend{}).Run(session, seen.request(f, d, copilottest.CreditLimitAfterReportTask, t.Context()))
	if next != nil {
		defer next.Close()
	}
	if err != nil {
		t.Fatalf("reply = %q, %v; want a completed request", reply, err)
	}
	if _, _, err := (Backend{}).Run(next, seen.request(f, d, "Go on.", t.Context())); err != nil && strings.Contains(err.Error(), "higher cap") {
		t.Errorf("follow-up = %v; a worker without a cap must not be taken for exhausted", err)
	}
}

func TestCopilotLimitNoticeAfterTheReportKeepsTheReportAndEndsTheWorker(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor(AutoModel)
	d.MaxCredits = 200
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	var seen observed
	var live []string
	req := seen.request(f, d, copilottest.CreditLimitAfterReportTask, t.Context())
	req.ObserveReply = func(reply string) { live = append(live, reply) }
	next, reply, err := (Backend{}).Run(session, req)
	if next != nil {
		defer next.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "credit limit ended the request") || !strings.Contains(err.Error(), "Session limits reached") {
		t.Fatalf("error = %v, want the limit named as the end of the request", err)
	}
	if !strings.Contains(reply, copilottest.CreditLimitReport) {
		t.Errorf("reply = %q, want the model's report in it", reply)
	}
	if len(live) == 0 || !strings.Contains(live[len(live)-1], copilottest.CreditLimitReport) {
		t.Errorf("live replies = %q, want the last to hold the report", live)
	}

	_, followReply, err := (Backend{}).Run(next, seen.request(f, d, "Continue after the limit.", t.Context()))
	if err == nil || !strings.Contains(err.Error(), "higher cap") || len(f.prompts()) != 1 {
		t.Errorf("follow-up = %q, %v after %d prompts; want it refused before Copilot", followReply, err, len(f.prompts()))
	}
}
