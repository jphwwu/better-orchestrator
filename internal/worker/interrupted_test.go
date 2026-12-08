package worker

import (
	"context"
	"errors"
	"testing"
)

func TestMarkInterrupted(t *testing.T) {
	failure := errors.New("provider failure")
	live, stopLive := context.WithCancel(t.Context())
	defer stopLive()
	stopped, stopService := context.WithCancel(t.Context())
	stopService()
	canceled, cancelRequest := context.WithCancel(t.Context())
	cancelRequest()

	tests := []struct {
		name        string
		req         Request
		err         error
		interrupted bool
	}{
		{"completed turn", Request{Service: stopped, Cancel: live}, nil, false},
		{"service running", Request{Service: live, Cancel: live}, failure, false},
		{"service stopped", Request{Service: stopped, Cancel: live}, failure, true},
		{"request canceled", Request{Service: stopped, Cancel: canceled}, failure, false},
		{"model change rejected", Request{Service: stopped, Cancel: live}, ErrModelChangeRejected, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := MarkInterrupted(test.req, test.err)
			if errors.Is(err, ErrInterrupted) != test.interrupted {
				t.Fatalf("MarkInterrupted = %v, interrupted %v", err, test.interrupted)
			}
			if test.err != nil && !errors.Is(err, test.err) {
				t.Fatalf("MarkInterrupted = %v lost the cause", err)
			}
		})
	}
}
