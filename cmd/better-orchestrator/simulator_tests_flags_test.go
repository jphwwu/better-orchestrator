package main

import (
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestSimulatorTestsFlagSetsAndClears(t *testing.T) {
	var start core.StartInput
	flags, _ := startFlags(&start)
	if err := flags.Parse([]string{"--simulator-tests"}); err != nil || start.SimulatorTests == nil || !*start.SimulatorTests {
		t.Fatalf("start parsed %v, %v", start.SimulatorTests, err)
	}

	var save core.WorkerProfileInput
	if err := profileFlags("save", &save).Parse([]string{"--simulator-tests"}); err != nil || save.SimulatorTests == nil || !*save.SimulatorTests {
		t.Fatalf("save parsed %v, %v", save.SimulatorTests, err)
	}
	var clear core.WorkerProfileInput
	if err := profileFlags("edit", &clear).Parse([]string{"--simulator-tests=false"}); err != nil || clear.SimulatorTests == nil || *clear.SimulatorTests {
		t.Fatalf("edit parsed %v, %v", clear.SimulatorTests, err)
	}
	var untouched core.WorkerProfileInput
	if err := profileFlags("edit", &untouched).Parse([]string{"--model", "x"}); err != nil || untouched.SimulatorTests != nil {
		t.Fatalf("an edit without the flag changed it: %v, %v", untouched.SimulatorTests, err)
	}
}
