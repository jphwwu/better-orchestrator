package main

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestBriefRunOutputKeepsAttentionEventsAndBundleMetadataVisible(t *testing.T) {
	bundle := core.RunBundle{
		BundleID: "bundle_one",
		WokeFor:  core.WokeForQuestion,
		More:     true,
		Repeat:   true,
		Entries: []core.RunEntry{
			{WorkerName: "Questioner", RequestID: "request_question", Status: "working", AwaitingAnswer: true},
			{WorkerName: "Silent worker", RequestID: "request_stall", Status: "working", Stalled: &core.Stall{Seconds: 640}},
			{WorkerName: "Reviewer", RequestID: "request_review", Status: "completed", Review: &core.RunReview{Status: "failed"},
				Kind: "review", UpdateOf: "request_writer", Reply: "Tests failed.\nFull review."},
		},
	}
	var out bytes.Buffer
	if err := printRunBundle(&out, io.Discard, bundle, true); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 5 || lines[0] != "bundle: bundle_one" || lines[1] != "woke_for: question | more: true | repeat: true | busy: []" {
		t.Fatalf("stdout = %q, want the bundle line and three entry lines", out.String())
	}
	for i, want := range []string{
		"question pending",
		"stalled (640s silent)",
		"review of request_writer | review: failed | Tests failed.",
	} {
		if !strings.HasSuffix(lines[i+2], want) {
			t.Errorf("entry %q, want suffix %q", lines[i+2], want)
		}
	}
	out.Reset()
	bundle = core.RunBundle{WokeFor: core.WokeForTimeout, Busy: []core.RunBusy{{WorkerID: "worker_one", Reasons: []string{"approval"}}}}
	if err := printRunBundle(&out, io.Discard, bundle, true); err != nil {
		t.Fatal(err)
	}
	if want := `woke_for: timeout | more: false | repeat: false | busy: [{"worker_id":"worker_one","reasons":["approval"]}]` + "\n"; out.String() != want {
		t.Fatalf("empty bundle stdout %q", out.String())
	}
}

func TestRunBundleOutputNamesAckOnStderrOnlyForRepeats(t *testing.T) {
	for _, mode := range []struct {
		name  string
		brief bool
	}{{name: "json"}, {name: "brief", brief: true}} {
		t.Run(mode.name, func(t *testing.T) {
			bundle := core.RunBundle{BundleID: "bundle_first", WokeFor: core.WokeForQuiescent, Quiescent: true,
				Entries: []core.RunEntry{{RequestID: "request_one", Status: "completed"}}}
			var stdout, stderr bytes.Buffer
			if err := printRunBundle(&stdout, &stderr, bundle, mode.brief); err != nil {
				t.Fatal(err)
			}
			if stderr.Len() != 0 {
				t.Fatalf("first bundle stderr = %q, want no repeat notice", stderr.String())
			}

			stdout.Reset()
			bundle.Repeat, bundle.WokeFor = true, core.WokeForRepeat
			if err := printRunBundle(&stdout, &stderr, bundle, mode.brief); err != nil {
				t.Fatal(err)
			}
			if message := stderr.String(); !strings.Contains(message, "repeat") || !strings.Contains(message, "--ack bundle_first") {
				t.Errorf("repeat stderr = %q, want a repeat notice with --ack bundle_first", message)
			}
			header, payload, _ := strings.Cut(stdout.String(), "\n")
			if header != "bundle: bundle_first" {
				t.Fatalf("repeat stdout starts with %q, want the bundle line", header)
			}
			if mode.brief {
				if !strings.HasPrefix(payload, "woke_for: repeat | more: false | repeat: true | busy: []\n") || strings.Contains(payload, "--ack") {
					t.Fatalf("brief repeat stdout payload = %q", payload)
				}
				return
			}
			var parsed core.RunBundle
			if err := json.Unmarshal([]byte(payload), &parsed); err != nil || parsed.BundleID != bundle.BundleID || !parsed.Repeat {
				t.Fatalf("JSON repeat stdout payload = %q, %v", payload, err)
			}
		})
	}
}
