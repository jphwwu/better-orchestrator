package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestBriefRunOutputKeepsAttentionEventsAndBundleMetadataVisible(t *testing.T) {
	bundle := core.RunBundle{
		BundleID: "bundle_one",
		WokeFor:  core.WokeForQuestion,
		More:     true,
		Entries: []core.RunEntry{
			{WorkerName: "Questioner", RequestID: "request_question", Status: "working", AwaitingAnswer: true},
			{WorkerName: "Silent worker", RequestID: "request_stall", Status: "working", Stalled: &core.Stall{Seconds: 640}},
			{WorkerName: "Reviewer", RequestID: "request_review", Status: "completed", Review: &core.RunReview{Status: "failed"},
				Kind: "review", UpdateOf: "request_writer", Reply: "Tests failed.\nFull review."},
		},
	}
	var out, diagnostics bytes.Buffer
	if err := printRunBundle(&out, &diagnostics, bundle, true); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 4 || lines[0] != "bundle: bundle_one" {
		t.Fatalf("stdout = %q, want the bundle line and three entry lines", out.String())
	}
	for i, want := range []string{
		"question pending",
		"stalled (640s silent)",
		"review of request_writer | review: failed | Tests failed.",
	} {
		if !strings.HasSuffix(lines[i+1], want) {
			t.Errorf("entry %q, want suffix %q", lines[i+1], want)
		}
	}
	if got := diagnostics.String(); got != "woke_for: question | more: true\n" {
		t.Errorf("stderr = %q, want wake reason and more flag", got)
	}
}
