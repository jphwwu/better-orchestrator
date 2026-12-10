package main

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestStartDatabaseFlagsSetTheEnvFileAndPorts(t *testing.T) {
	var input core.StartInput
	flags, _ := startFlags(&input)
	if err := flags.Parse([]string{"--env-file", "db.env", "--allow-localhost", "5432", "--allow-localhost", "6379"}); err != nil {
		t.Fatal(err)
	}
	absolute, _ := filepath.Abs("db.env")
	if input.EnvFile == nil || *input.EnvFile != absolute || !slices.Equal(input.AllowLocalhost, []int{5432, 6379}) {
		t.Fatalf("parsed env file %v, ports %v", input.EnvFile, input.AllowLocalhost)
	}

	var cleared core.StartInput
	flags, _ = startFlags(&cleared)
	if err := flags.Parse([]string{"--env-file", "", "--allow-localhost", ""}); err != nil {
		t.Fatal(err)
	}
	if cleared.EnvFile == nil || *cleared.EnvFile != "" || cleared.AllowLocalhost == nil || len(cleared.AllowLocalhost) != 0 {
		t.Fatalf("empty values should start without the profile's: %v, %v", cleared.EnvFile, cleared.AllowLocalhost)
	}
}

func TestStartRefusesAPortThatIsNoNumberOrOutOfRange(t *testing.T) {
	for _, port := range []string{"postgres", "0", "65536"} {
		var input core.StartInput
		flags, _ := startFlags(&input)
		flags.SetOutput(&discard{})
		if err := flags.Parse([]string{"--allow-localhost", port}); err == nil {
			t.Errorf("--allow-localhost %s was accepted as %v", port, input.AllowLocalhost)
		}
	}
}

func TestProfileDatabaseFlagsSetAndClear(t *testing.T) {
	var save core.WorkerProfileInput
	if err := profileFlags("save", &save).Parse([]string{"--env-file", "/work/db.env", "--allow-localhost", "5432"}); err != nil {
		t.Fatal(err)
	}
	if save.EnvFile == nil || *save.EnvFile != "/work/db.env" || save.AllowLocalhost == nil || !slices.Equal(*save.AllowLocalhost, []int{5432}) {
		t.Fatalf("saved %v, %v", save.EnvFile, save.AllowLocalhost)
	}

	var clear core.WorkerProfileInput
	if err := profileFlags("edit", &clear).Parse([]string{"--env-file", "", "--allow-localhost", ""}); err != nil {
		t.Fatal(err)
	}
	if clear.EnvFile == nil || *clear.EnvFile != "" || clear.AllowLocalhost == nil || len(*clear.AllowLocalhost) != 0 {
		t.Fatalf("cleared %v, %v", clear.EnvFile, clear.AllowLocalhost)
	}

	var untouched core.WorkerProfileInput
	if err := profileFlags("edit", &untouched).Parse([]string{"--model", "x"}); err != nil || untouched.EnvFile != nil || untouched.AllowLocalhost != nil {
		t.Fatalf("an edit without the flags changed them: %v, %v, %v", untouched.EnvFile, untouched.AllowLocalhost, err)
	}
}
