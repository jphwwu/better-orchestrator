package main

import (
	"slices"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestStartCheckFlagsCollectOrClearTheCommands(t *testing.T) {
	for _, test := range []struct {
		args []string
		want []string
		set  bool
	}{
		{nil, nil, false},
		{[]string{"--check", "mvn -q test-compile"}, []string{"mvn -q test-compile"}, true},
		{[]string{"--check", "go build ./...", "--check", "go vet ./..."}, []string{"go build ./...", "go vet ./..."}, true},
		{[]string{"--no-check"}, []string{}, true},
	} {
		var input core.StartInput
		flags, _ := startFlags(&input)
		if err := flags.Parse(test.args); err != nil {
			t.Fatalf("%v: %v", test.args, err)
		}
		if !slices.Equal(input.CheckCommands, test.want) || (input.CheckCommands != nil) != test.set {
			t.Errorf("%v parsed as %#v", test.args, input.CheckCommands)
		}
	}
}

func TestStartRefusesAnEmptyCheckAndNoCheckWithChecks(t *testing.T) {
	for _, args := range [][]string{{"--check", "  "}, {"--check", "make", "--no-check"}} {
		var input core.StartInput
		flags, _ := startFlags(&input)
		flags.SetOutput(&discard{})
		if err := flags.Parse(args); err == nil {
			t.Errorf("%v was accepted as %#v", args, input.CheckCommands)
		}
	}
}

func TestProfileCheckFlagsReplaceOrClearTheSavedList(t *testing.T) {
	var save core.WorkerProfileInput
	if err := profileFlags("save", &save).Parse([]string{"--check", "make build", "--check", "make test"}); err != nil {
		t.Fatal(err)
	}
	if save.CheckCommands == nil || !slices.Equal(*save.CheckCommands, []string{"make build", "make test"}) {
		t.Fatalf("saved checks = %v", save.CheckCommands)
	}

	var clear core.WorkerProfileInput
	if err := profileFlags("edit", &clear).Parse([]string{"--no-check"}); err != nil {
		t.Fatal(err)
	}
	if clear.CheckCommands == nil || len(*clear.CheckCommands) != 0 {
		t.Fatalf("cleared checks = %v", clear.CheckCommands)
	}

	var untouched core.WorkerProfileInput
	if err := profileFlags("edit", &untouched).Parse([]string{"--model", "x"}); err != nil || untouched.CheckCommands != nil {
		t.Fatalf("an edit without --check changed the checks: %v, %v", untouched.CheckCommands, err)
	}
}

type discard struct{}

func (*discard) Write(data []byte) (int, error) { return len(data), nil }
