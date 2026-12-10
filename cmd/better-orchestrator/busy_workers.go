package main

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// busyWorkersOption is the hidden serve option scripts/update-service.sh
// runs on the new build: it reads the output of list from stdin and prints
// the workers a restart would interrupt, one indented line each, with the
// rule update and doctor use (local.BusyWorkers). It prints nothing when
// none is busy, and fails on a list it cannot read.
const busyWorkersOption = "--busy-workers"

func runBusyWorkers(in io.Reader, out io.Writer) error {
	var workers core.WorkerList
	if err := json.NewDecoder(in).Decode(&workers); err != nil {
		return fmt.Errorf("read the worker list: %w", err)
	}
	for _, line := range local.BusyWorkers(workers) {
		fmt.Fprintln(out, "  "+line)
	}
	return nil
}
