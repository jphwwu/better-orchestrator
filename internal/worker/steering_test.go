package worker

import (
	"context"
	"errors"
	"testing"
)

func TestSteeringDeliversOnlyWhileATurnIsAttached(t *testing.T) {
	var steering Steering
	if err := steering.Send(t.Context(), "early"); !errors.Is(err, ErrNoRunningTurn) {
		t.Fatalf("send before a turn = %v, want ErrNoRunningTurn", err)
	}

	var got []string
	detach := steering.Attach(func(_ context.Context, text string) error {
		got = append(got, text)
		return nil
	})
	if err := steering.Send(t.Context(), "now"); err != nil || len(got) != 1 || got[0] != "now" {
		t.Fatalf("send while attached = %v, delivered %q", err, got)
	}

	later := steering.Attach(func(context.Context, string) error { return nil })
	detach()
	if err := steering.Send(t.Context(), "next turn"); err != nil {
		t.Fatalf("an old detach removed the newer attachment: %v", err)
	}
	later()
	if err := steering.Send(t.Context(), "late"); !errors.Is(err, ErrNoRunningTurn) {
		t.Fatalf("send after detach = %v, want ErrNoRunningTurn", err)
	}
}

func TestNilSteeringTakesNothing(t *testing.T) {
	var steering *Steering
	steering.Attach(func(context.Context, string) error { return nil })()
	steering.Unsupported("reason")
	if steering.Unavailable() != "" || !errors.Is(steering.Send(t.Context(), "x"), ErrNoRunningTurn) {
		t.Fatal("a nil steering took a message or kept a reason")
	}
}

func TestNoRunningTurnCarriesTheRuntimesReason(t *testing.T) {
	err := NoRunningTurn("Codex refused the message: turn mismatch")
	var noTurn *NoRunningTurnError
	if !errors.Is(err, ErrNoRunningTurn) || !errors.As(err, &noTurn) || noTurn.Reason != "Codex refused the message: turn mismatch" {
		t.Fatalf("error = %v, want ErrNoRunningTurn with the reason", err)
	}
}

func TestPendingCallsMatchAnswersToTheirCalls(t *testing.T) {
	calls := PendingCalls[string]{Prefix: "send-now-"}
	sent := make(chan string, 2)
	answered := make(chan string, 1)
	go func() {
		answer, err := calls.Call(t.Context(), nil, func(id string) error { sent <- id; return nil })
		if err != nil {
			answer = err.Error()
		}
		answered <- answer
	}()

	id := <-sent
	if id != "send-now-1" {
		t.Fatalf("id = %q", id)
	}
	if calls.Answer("send-now-2", "other") {
		t.Fatal("an answer to an unknown call was taken")
	}
	if !calls.Answer(id, "injected") {
		t.Fatal("the answer to the waiting call was not taken")
	}
	if got := <-answered; got != "injected" {
		t.Fatalf("call = %q", got)
	}
	if calls.Answer(id, "again") {
		t.Fatal("a call took a second answer after it returned")
	}
}

func TestPendingCallsGiveUpAtTheEndOfTheContextOrTheAnswerer(t *testing.T) {
	var calls PendingCalls[string]
	send := func(string) error { return nil }

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := calls.Call(ctx, nil, send); !errors.Is(err, context.Canceled) {
		t.Fatalf("call with an ended context = %v", err)
	}

	ended := make(chan struct{})
	close(ended)
	if _, err := calls.Call(t.Context(), ended, send); !errors.Is(err, ErrAnswererEnded) {
		t.Fatalf("call after the answerer ended = %v", err)
	}

	failure := errors.New("write failed")
	if _, err := calls.Call(t.Context(), nil, func(string) error { return failure }); !errors.Is(err, failure) {
		t.Fatalf("call whose send failed = %v", err)
	}
}
