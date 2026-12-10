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
