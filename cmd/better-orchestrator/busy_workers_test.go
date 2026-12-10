package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// scripts/update-service.sh hands the worker list to the new build, which
// applies the rule update uses: a ready worker in a correction loop is busy.
func TestServeBusyWorkersAppliesUpdatesRuleToTheWorkerList(t *testing.T) {
	list := `{"workers":[
		{"id":"worker_IDLE","status":"ready"},
		{"id":"worker_LOOP","name":"looping","status":"ready","in_correction_loop":true},
		{"id":"worker_RUN","status":"running"},
		{"id":"worker_DONE","status":"closed"}
	]}`
	var out bytes.Buffer

	if err := runBusyWorkers(strings.NewReader(list), &out); err != nil {
		t.Fatal(err)
	}

	want := "  looping: ready, in an active correction loop\n  worker_RUN: running\n"
	if out.String() != want {
		t.Fatalf("busy workers = %q, want %q", out.String(), want)
	}
}

func TestServeBusyWorkersRefusesAListItCannotRead(t *testing.T) {
	if err := runBusyWorkers(strings.NewReader("{not json"), &bytes.Buffer{}); err == nil {
		t.Fatal("an unreadable worker list must fail, so the script counts it as busy")
	}
	if err := run(context.Background(), []string{"serve", "--busy-workers", "extra"}); err == nil {
		t.Fatal("serve --busy-workers extra must be a usage error")
	}
}
