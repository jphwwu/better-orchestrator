package integration

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const (
	credentialSentinel = "CRED-SENTINEL-9001-synthetic"
	toolOutputSentinel = "TOOLOUTPUT-SENTINEL-7731"
	promptSentinel     = "USERPROMPT-SENTINEL-5520"
)

var recordSentinels = []string{credentialSentinel, toolOutputSentinel, promptSentinel}

// recordFixture runs a real OpenCode worker whose model has produced a tool
// output and then goes silent until the test ends, so the test cancels a
// request with a conversation worth exporting.
type recordFixture struct {
	h        *harness
	receipt  testReceipt
	provider *cancelProvider
}

func startRecordedWorker(t *testing.T, role string) *recordFixture {
	t.Helper()
	return startRecordedWorkerWith(t, role, "")
}

// startRecordedWorkerWith runs OpenCode through binary when it is not empty.
func startRecordedWorkerWith(t *testing.T, role, binary string) *recordFixture {
	t.Helper()
	provider := &cancelProvider{}
	release := make(chan struct{})
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		switch {
		case !request.hasTool(shellToolName) && role == "writing":
			return map[string]any{"content": "Title"}
		case !request.hasTool("read") && role != "writing":
			return map[string]any{"content": "Title"}
		case role == "writing" && !request.hasResult("out"):
			return shellToolCall("out", "printf '%s-%s' TOOLOUTPUT-SENTINEL 7731")
		}
		provider.start()
		<-release
		return map[string]any{"content": "Too late."}
	})

	if binary != "" {
		t.Setenv("BETTER_ORCHESTRATOR_OPENCODE", binary)
	}

	// The login of the worker holds a credential no export, log line or
	// diagnosis may carry.
	data := filepath.Join(os.Getenv("XDG_DATA_HOME"), "opencode")
	if err := os.MkdirAll(data, 0700); err != nil {
		t.Fatal(err)
	}
	writeOpenCodeFixtureFile(t, filepath.Join(data, "auth.json"), `{"fixture/":{"type":"api","key":"`+credentialSentinel+`"}}`)
	setWorkerIdentity(t)
	h := newSessionFixture(t)
	t.Cleanup(func() { close(release) })

	args := []string{"start", "--runtime", "opencode", "--repo", h.repo, "--task", promptSentinel + " work until you are stopped."}
	if role == "writing" {
		commitInitialFile(h)
		args = append(args, "--role", "writing")
	}
	receipt := cliJSON[testReceipt](h, args...)
	// The installed OpenCode can take longer than pollUntil waits to start on a
	// busy machine.
	startup, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	pollUntilContext(t, startup, provider.hasStarted)
	return &recordFixture{h: h, receipt: receipt, provider: provider}
}

func (f *recordFixture) cancel() core.Diagnosis {
	f.h.t.Helper()
	cliJSON[core.CancelResult](f.h, "cancel", f.receipt.WorkerID, "--no-wip")
	if result := cliJSON[core.Request](f.h, "wait", f.receipt.RequestID); result.Status != "canceled" {
		f.h.t.Fatalf("canceled request = %+v", result)
	}
	return cliJSON[core.Diagnosis](f.h, "diagnose", f.receipt.RequestID)
}

// requireNoSentinel fails when text carries a credential, a prompt or a tool
// output.
func requireNoSentinel(t *testing.T, what, text string) {
	t.Helper()
	for _, sentinel := range recordSentinels {
		if strings.Contains(text, sentinel) {
			t.Fatalf("%s carries %s:\n%s", what, sentinel, text)
		}
	}
}

func (f *recordFixture) requireNoSentinelInLogAndDiagnosis(diagnosis core.Diagnosis) {
	f.h.t.Helper()
	data, err := json.Marshal(diagnosis)
	if err != nil {
		f.h.t.Fatal(err)
	}
	requireNoSentinel(f.h.t, "diagnosis", string(data))
	requireNoSentinel(f.h.t, "service.log", readFile(f.h.t, filepath.Join(f.h.stateDir, "service.log")))
}

func testRecordedWorkerCancelKeepsAnExport(t *testing.T, role string) {
	f := startRecordedWorker(t, role)

	diagnosis := f.cancel()

	record := diagnosis.SessionRecord
	want := filepath.Join(f.h.stateDir, "runtime-records", f.receipt.RequestID+".json")
	if record.Kind != "export" || record.Path != want || !record.Exists || record.Error != "" {
		t.Fatalf("session record = %+v, want an export at %s", record, want)
	}
	export := readFile(t, want)
	if !json.Valid([]byte(export)) || !strings.Contains(export, `"info"`) && !strings.Contains(export, `"messages"`) {
		t.Fatalf("export is not an OpenCode session export:\n%s", export)
	}
	requireNoSentinel(t, "export", export)
	f.requireNoSentinelInLogAndDiagnosis(diagnosis)
	if diagnosis.Status != "canceled" || len(diagnosis.Timeline) == 0 || len(diagnosis.LogLines) == 0 {
		t.Fatalf("diagnosis lacks its timeline or log lines: %+v", diagnosis)
	}
}

// A canceled writer's session export is taken before its private profile
// goes, in the root state directory, and carries no credential, prompt or
// tool output; neither do the service log and diagnose.
func TestInstalledOpenCodeWriterCancelKeepsASanitizedExport(t *testing.T) {
	testRecordedWorkerCancelKeepsAnExport(t, "writing")
}

func TestInstalledOpenCodeReadOnlyCancelKeepsASanitizedExport(t *testing.T) {
	testRecordedWorkerCancelKeepsAnExport(t, "read-only")
}

// An OpenCode that cannot export does not hold up the cancel: the request is
// canceled, and the record, diagnose and the service log say why there is
// no export.
func TestInstalledOpenCodeThatCannotExportStillCancels(t *testing.T) {
	real := testOpenCodeBinary(t)
	wrapper := filepath.Join(t.TempDir(), "opencode")
	writeOpenCodeFixtureFile(t, wrapper, "#!/bin/sh\ncase \"$*\" in\n*\"session export\"*) echo 'unknown command: export' >&2; exit 1;;\nesac\nexec "+real+" \"$@\"\n")
	if err := os.Chmod(wrapper, 0o700); err != nil {
		t.Fatal(err)
	}
	f := startRecordedWorkerWith(t, "read-only", wrapper)

	diagnosis := f.cancel()

	record := diagnosis.SessionRecord
	if record.Path != "" || record.Exists || !strings.Contains(record.Error, "unknown command: export") {
		t.Fatalf("session record = %+v, want the reason there is no export", record)
	}
	if log := readFile(t, filepath.Join(f.h.stateDir, "service.log")); !strings.Contains(log, "no runtime record") || !strings.Contains(log, "unknown command: export") {
		t.Fatalf("service.log lacks the reason:\n%s", log)
	}
	f.requireNoSentinelInLogAndDiagnosis(diagnosis)
}
