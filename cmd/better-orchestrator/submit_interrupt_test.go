package main

import (
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestSubmitInterruptFlagSetsTheDeliveryMode(t *testing.T) {
	for _, test := range []struct {
		args []string
		want core.DeliveryMode
	}{
		{[]string{"worker_1", "--task", "Do this"}, ""},
		{[]string{"worker_1", "--task", "Do this", "--interrupt"}, core.DeliveryInterrupt},
		{[]string{"--worker", "worker_1", "--interrupt", "--task", "Do this"}, core.DeliveryInterrupt},
	} {
		input, err := parseSubmitArgs(test.args)
		if err != nil || input.Delivery != test.want || input.WorkerID != "worker_1" || input.Task != "Do this" {
			t.Errorf("parseSubmitArgs(%v) = %+v, %v; want delivery %q", test.args, input, err, test.want)
		}
	}
}
