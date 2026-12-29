package core

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestQueueWriteRefusalMustMatchTheFinalTestInvocation(t *testing.T) {
	const edit = "gofmt -w /private/worktree/source.go"
	const queued = "/private/bin/local-queue run project 30s --light -- /private/bin/go test ./private-package"
	const report = "local-queue: the queue's folder /private/queue state cannot be written here (a sandbox, for example of a Codex worker); start the step outside it"
	code, one := 125, 1
	for _, sample := range []struct {
		name, command, status, output string
		exitCode                      *int
		want                          TestStart
	}{
		{"reported queue write refusal", "/bin/zsh -lc '" + edit + " && " + queued + "'", failed, report, &code, TestStartBlocked},
		{"exit code alone", edit + " && " + queued, failed, "", &code, TestStartUnknown},
		{"generic sandbox report", edit + " && " + queued, failed, "Command denied by sandbox", &code, TestStartUnknown},
		{"unmatched queue report", edit + " && " + queued, failed, strings.Replace(report, "local-queue:", "other-queue:", 1), &code, TestStartUnknown},
		{"report before the queue result", edit + " && " + queued, failed, report + "\nfixture-1 ended, exit 125 (exit)", &code, TestStartUnknown},
		{"no final exit code", edit + " && " + queued, failed, report, nil, TestStartUnknown},
		{"unfinished step after cancellation", edit + " && " + queued, canceled, report, nil, TestStartUnknown},
		{"repeated launcher", queued + " ; " + queued, failed, report, &code, TestStartUnknown},
		{"alternative shell branch", edit + " || " + queued, failed, report, &code, ""},
		{"inspection payload", strings.Replace(queued, "go test", "go test -list .", 1), failed, report, &code, ""},
		{"real failed test", "go test ./public-package", failed, "FAIL: TestExample", &one, ""},
	} {
		t.Run(sample.name, func(t *testing.T) {
			// A direct test retains its normal title. A queue step has the
			// shorter action title that the Codex adapter supplies.
			call := edit
			if sample.name == "real failed test" {
				call = sample.command
			}
			group := ToolGroup{Kind: "exec", Call: call, FullCommand: sample.command, Status: sample.status,
				Output: sample.output, ExitCode: sample.exitCode}
			request := Request{Status: canceled, ToolGroups: []ToolGroup{group}}
			failure, _ := request.StepDiagnostic(group)
			if failure.TestStart != sample.want {
				t.Fatalf("diagnostic = %+v, want test start %q", failure, sample.want)
			}
			if sample.want != "" {
				data, err := json.Marshal(failure)
				if err != nil {
					t.Fatal(err)
				}
				if failure.TestCheck != "go test" || failure.NextCheck == "" || failure.Command != "go test" ||
					strings.Contains(string(data), "/private/") || strings.Contains(string(data), "private-package") {
					t.Fatalf("diagnostic exposed invocation details or omitted the check: %s", data)
				}
			}
			test := request.LatestTest()
			if sample.name == "real failed test" {
				if test == nil || test.Result != "failed" || test.ExitCode == nil || *test.ExitCode != one || failure.Reason != "FAIL: TestExample" {
					t.Fatalf("real test = %+v, diagnostic = %+v", test, failure)
				}
			} else if test != nil {
				t.Fatalf("queue wrapper counted as executed tests: %+v", test)
			}
		})
	}
}

func TestAmbiguousExitDoesNotCountAsAFailedTest(t *testing.T) {
	for _, sample := range []struct {
		exitCode int
		output   string
	}{
		{exitCode: 125},
		{exitCode: 1, output: "Command denied by sandbox"},
	} {
		group := ToolGroup{Kind: "exec", Call: "go test", ExitCode: &sample.exitCode, Output: sample.output,
			Status: failed, TestedRevision: RequestRevision{Head: "head"}}
		request := Request{Status: completed, ToolGroups: []ToolGroup{group}}
		evidence := request.LatestTest()
		if evidence == nil || evidence.Result != "unavailable" || evidence.ExitCode != nil || evidence.Revision.Head != "" {
			t.Errorf("ambiguous test outcome = %+v", evidence)
		}
		diagnostic, _ := request.StepDiagnostic(group)
		if diagnostic.TestStart != TestStartUnknown {
			t.Errorf("ambiguous test diagnosis = %+v", diagnostic)
		}
	}
}

func TestStandaloneTestStartUsesEvidenceAndHidesPrivateArguments(t *testing.T) {
	const command = "go test /privat/modul"
	const testFailure = "--- FAIL: TestOpen (0.00s)"
	for _, sample := range []struct {
		name, kind, output string
		code               int
		want               TestStart
	}{
		{"generic permission error", "exec", "[stderr]\nOperation not permitted\n", 1, TestStartUnknown},
		{"generic sandbox warning", "exec", "Seatbelt denied: file-read-data", 1, TestStartUnknown},
		{"direct reserved exit", "exec", "", 125, TestStartUnknown},
		{"legacy Bash group", "bash", "Operation not permitted", 1, TestStartUnknown},
		{"test assertion mentions permissions", "exec", testFailure + "\nfile_test.go:9: Operation not permitted", 1, ""},
		{"test case follows a generic denial", "bash", "Command denied by sandbox\n" + testFailure, 1, ""},
		{"case failure with reserved exit", "exec", testFailure, 125, ""},
	} {
		t.Run(sample.name, func(t *testing.T) {
			call := command
			if sample.kind == "bash" {
				call = "Bash " + command
			}
			start := time.Unix(1, 0)
			tool := ToolGroup{Kind: sample.kind, Call: call, Status: failed, ExitCode: &sample.code,
				Output: sample.output, TestedRevision: RequestRevision{Head: "head"}, StartedAt: start.Add(time.Second)}
			request := Request{Status: completed, StartedAt: start, ToolGroups: []ToolGroup{tool}}
			evidence := request.LatestTest()
			diagnostic, _ := request.StepDiagnostic(tool)
			if evidence == nil || diagnostic.TestStart != sample.want {
				t.Fatalf("test evidence = %+v, diagnostic = %+v", evidence, diagnostic)
			}
			if sample.want == TestStartUnknown {
				if evidence.Result != "unavailable" || evidence.ExitCode != nil || evidence.Revision.Head != "" ||
					!evidence.StartedAt.IsZero() || !evidence.RequestStartedAt.Equal(start) {
					t.Errorf("ambiguous test outcome = %+v", evidence)
				}
			} else if evidence.Result != "failed" || evidence.ExitCode == nil || *evidence.ExitCode != sample.code ||
				evidence.Revision.Head != "head" || diagnostic.SandboxEvidence != SandboxNone ||
				sample.code != 125 && diagnostic.Reason != testFailure {
				t.Errorf("reported test failure = %+v, diagnostic = %+v", evidence, diagnostic)
			}
			if sample.want == TestStartUnknown || sample.code == 125 {
				if evidence.Command != "go test" || diagnostic.Command != "go test" {
					t.Errorf("command leaked into evidence or diagnostic: %+v / %+v", evidence, diagnostic)
				}
				for _, event := range diagnosisTimeline(RequestStatus{Request: request}) {
					if strings.Contains(event.Text, "/privat/") {
						t.Errorf("timeline exposed a private path: %+v", event)
					}
				}
			}
		})
	}
}

func TestQueuedTestStartWithEnvironmentAndRedirectRequiresAnUnambiguousReport(t *testing.T) {
	const edit = "cp /privat/x y"
	const queued = "queue run demo 30s --light -- env A=B go test ./... 2>&1"
	const report = "queue: the queue's folder /privat/queue cannot be written here (a sandbox, for example of a Codex worker); start the step outside it"
	exit := 125
	for _, sample := range []struct {
		name, prefix, output string
		want                 TestStart
	}{
		{"matching report", edit + " && ", "[stderr]\n" + report, TestStartBlocked},
		{"earlier output", edit + " && ", "edited input\n" + report, TestStartUnknown},
		{"earlier command could print the report", "printf '%s\n' \"" + report + "\" && ", report, TestStartUnknown},
		{"no report", edit + " && ", "", TestStartUnknown},
		{"earlier launcher", "env A=B queue run demo 30s -- go test ./other; ", report, TestStartUnknown},
		{"different earlier launcher", "other-queue run other 30s -- go test ./other; ", report, TestStartUnknown},
		{"nested earlier shell", "sh -c 'queue run demo 30s -- go test ./other'; ", report, TestStartUnknown},
		{"ambiguous alternative", edit + " || ", report, ""},
	} {
		t.Run(sample.name, func(t *testing.T) {
			for _, kind := range []string{"exec", "bash"} {
				command := sample.prefix + queued
				if kind == "bash" {
					command = "Bash " + command
				}
				group := ToolGroup{Kind: kind, Call: edit, FullCommand: command, Status: failed,
					ExitCode: &exit, Output: sample.output}
				request := Request{Status: completed, ToolGroups: []ToolGroup{group}}
				diagnostic, _ := request.StepDiagnostic(group)
				if diagnostic.TestStart != sample.want || !diagnostic.HidesInvocation() ||
					sample.want != "" && diagnostic.TestCheck != "go test" || request.LatestTest() != nil {
					t.Errorf("%s diagnostic = %+v", kind, diagnostic)
				}
				for _, event := range diagnosisTimeline(RequestStatus{Request: request}) {
					if strings.Contains(event.Text, "/privat/") || strings.Contains(event.Text, "cp ") {
						t.Errorf("%s timeline exposed the edit command: %+v", kind, event)
					}
				}
			}
		})
	}
}

func TestDiagnosingATestStartDoesNotConsumeTheResult(t *testing.T) {
	f := newBundleFixture(t, "request_1")
	request := &f.requests["request_1"].request
	request.Status = canceled
	request.ToolGroups = []ToolGroup{{
		Kind: "exec", Call: "gofmt -w source.go", FullCommand: "gofmt -w source.go && queue run demo 30s -- go test",
		Status: canceled,
	}}
	requestID := request.RequestID
	// Drop one response and let two readers inspect concurrently. Neither
	// response carries a receipt to confirm.
	_, _ = f.Diagnose(requestID)
	var readers sync.WaitGroup
	for range 2 {
		readers.Go(func() {
			diagnosis, err := f.Diagnose(requestID)
			if err != nil {
				t.Error(err)
				return
			}
			for _, event := range diagnosis.Timeline {
				if event.Kind == "test_start" && strings.Contains(event.Text, "Whether go test started is unknown.") {
					return
				}
			}
			t.Errorf("canceled step's test start not reported as unknown: %+v", diagnosis.Timeline)
		})
	}
	readers.Wait()
	if f.delivered(requestID) {
		t.Fatal("reading diagnostics consumed the canceled result")
	}
	requireBundle(t, f.wait(bundleOwner, ""), false, requestID)
}
