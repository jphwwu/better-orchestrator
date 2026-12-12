package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestGitHubReadFlagRepeatsForStartAndProfiles(t *testing.T) {
	var start core.StartInput
	flags, _ := startFlags(&start)
	var profile core.WorkerProfileInput
	for _, f := range []struct {
		parse func([]string) error
		input any
	}{
		{flags.Parse, &start}, {profileFlags("save", &profile).Parse, &profile},
	} {
		if err := f.parse([]string{"--github-read", "org/one", "--github-read", "org/two"}); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(f.input)
		if !strings.Contains(string(data), `"github_read":["org/one","org/two"]`) {
			t.Fatalf("request %s", data)
		}
	}
}
