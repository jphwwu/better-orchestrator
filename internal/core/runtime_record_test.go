package core

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// recordSession is a session that keeps a runtime record, as OpenCode's does.
type recordSession struct {
	closed bool
	done   <-chan struct{}
	keep   func(ctx context.Context, directory, name string) (worker.RuntimeRecord, error)
}

func (s *recordSession) Close()                         { s.closed = true }
func (s *recordSession) Reusable() bool                 { return !s.closed }
func (s *recordSession) StopBackgroundTerminals() error { return nil }
func (s *recordSession) WaitForWork(work <-chan struct{}) bool {
	select {
	case <-work:
		return s.Reusable()
	case <-s.done:
		return false
	}
}
func (s *recordSession) KeepRecord(ctx context.Context, directory, name string) (worker.RuntimeRecord, error) {
	return s.keep(ctx, directory, name)
}

// plainSession keeps no record, as Codex's does not.
type plainSession struct{ recordSession }

func (s *plainSession) KeepRecord() {}

// recordBackend runs a request until the test ends it: with a reply, with an
// error, or because the request was canceled.
type recordBackend struct {
	keep    func(ctx context.Context, directory, name string) (worker.RuntimeRecord, error)
	runs    chan worker.Request
	outcome chan error
	done    <-chan struct{}
	// steps are what the runtime reports when a request starts.
	steps []runtime.ToolUpdate
}

func (recordBackend) PreparesAtStart() bool                    { return false }
func (recordBackend) StopEndsSession(worker.Descriptor) string { return "" }
func (recordBackend) Open(context.Context, context.Context, worker.Descriptor, string, string) (worker.Session, worker.OpenInfo, error) {
	return nil, worker.OpenInfo{}, errors.New("the fixture opens sessions inside Run")
}

func (b recordBackend) Run(session worker.Session, req worker.Request) (worker.Session, string, error) {
	if session == nil && b.keep == nil {
		session = &plainSession{recordSession{done: b.done}}
	} else if session == nil {
		session = &recordSession{keep: b.keep, done: b.done}
	}
	req.PromptSent()
	for _, step := range b.steps {
		req.ObserveTool(step)
	}
	b.runs <- req
	select {
	case err := <-b.outcome:
		return session, "Reply", err
	case <-req.Cancel.Done():
		return session, "Partial", nil
	case <-req.Service.Done():
		return session, "", worker.ErrInterrupted
	}
}

type recordFixture struct {
	*testing.T
	*Service
	backend recordBackend
	root    string
	receipt Receipt
	logged  *bytes.Buffer
}

func startRecordFixture(t *testing.T, keep func(ctx context.Context, directory, name string) (worker.RuntimeRecord, error)) *recordFixture {
	t.Helper()
	return startRecordFixtureFor(t, RuntimeCodex, 0, nil, keep)
}

func startRecordFixtureFor(
	t *testing.T, kind Runtime, stall time.Duration, steps []runtime.ToolUpdate,
	keep func(ctx context.Context, directory, name string) (worker.RuntimeRecord, error),
) *recordFixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	root := t.TempDir()
	ctx, stop := context.WithCancel(t.Context())
	service, err := NewService(ctx, root, "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); service.WaitForShutdown() })
	if stall != 0 {
		service.SetStallLimit(stall)
	}
	backend := recordBackend{keep: keep, runs: make(chan worker.Request, 4), outcome: make(chan error, 4), done: t.Context().Done(), steps: steps}
	service.backends.Register(worker.Runtime(kind), backend)
	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Role: readOnly, Task: "First task", Runtime: kind})
	if err != nil {
		t.Fatal(err)
	}
	f := &recordFixture{T: t, Service: service, backend: backend, root: root, receipt: receipt, logged: &logged}
	select {
	case <-backend.runs:
	case <-time.After(10 * time.Second):
		t.Fatal("the request did not run")
	}
	return f
}

func (f *recordFixture) finished() Request {
	f.Helper()
	ctx, cancel := context.WithTimeout(f.Context(), 10*time.Second)
	defer cancel()
	status, err := f.WaitStatus(ctx, f.receipt.RequestID, false)
	if err != nil {
		f.Fatal(err)
	}
	return status.Request
}

// exportInto is a keeper that writes a file the way OpenCode's does.
func exportInto(content string, directories *[]string) func(context.Context, string, string) (worker.RuntimeRecord, error) {
	return func(_ context.Context, directory, name string) (worker.RuntimeRecord, error) {
		*directories = append(*directories, directory)
		path := filepath.Join(directory, name)
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return worker.RuntimeRecord{}, err
		}
		return worker.RuntimeRecord{Kind: worker.RecordExport, Path: path, LogDirectory: "/runtime/log"}, os.WriteFile(path, []byte(content), 0o600)
	}
}

// The record of a canceled request is kept in the root state directory,
// while the session's process and profile still exist, and the request names
// it.
func TestCanceledRequestKeepsTheRuntimeRecordBeforeItsSessionCloses(t *testing.T) {
	var directories []string
	f := startRecordFixture(t, exportInto(`{"messages":[]}`, &directories))

	if _, err := f.CancelSessionWorker(f.receipt.WorkerID, CancelOptions{NoWIP: true}); err != nil {
		t.Fatal(err)
	}

	record := f.finished().RuntimeRecord
	want := filepath.Join(f.root, "runtime-records", f.receipt.RequestID+".json")
	if record == nil || record.Kind != worker.RecordExport || record.Path != want || record.LogDirectory != "/runtime/log" {
		t.Fatalf("runtime record = %+v, want an export at %s", record, want)
	}
	if data, err := os.ReadFile(want); err != nil || string(data) != `{"messages":[]}` {
		t.Fatalf("export = %q, %v", data, err)
	}
	if !strings.Contains(f.logged.String(), "request "+f.receipt.RequestID) || !strings.Contains(f.logged.String(), want) {
		t.Fatalf("service log = %q", f.logged.String())
	}
}

func TestFailedRequestKeepsTheRuntimeRecord(t *testing.T) {
	var directories []string
	f := startRecordFixture(t, exportInto("{}", &directories))

	f.backend.outcome <- errors.New("provider failed")

	request := f.finished()
	if request.Status != failed || request.RuntimeRecord == nil || request.RuntimeRecord.Path == "" {
		t.Fatalf("failed request = %s, record %+v", request.Status, request.RuntimeRecord)
	}
}

// An export that fails does not hold up the cancel: the request ends
// canceled, and the record and the service log say why there is no export.
func TestCancelGoesOnWhenTheRuntimeRecordFails(t *testing.T) {
	f := startRecordFixture(t, func(context.Context, string, string) (worker.RuntimeRecord, error) {
		return worker.RuntimeRecord{Kind: worker.RecordExport}, errors.New("opencode session export timed out after 10s")
	})

	if _, err := f.CancelSessionWorker(f.receipt.WorkerID, CancelOptions{NoWIP: true}); err != nil {
		t.Fatal(err)
	}

	request := f.finished()
	if request.Status != canceled {
		t.Fatalf("status = %s", request.Status)
	}
	record := request.RuntimeRecord
	if record == nil || record.Path != "" || record.Kind != worker.RecordExport || !strings.Contains(record.Error, "timed out after 10s") {
		t.Fatalf("runtime record = %+v", record)
	}
	if !strings.Contains(f.logged.String(), "no runtime record") || !strings.Contains(f.logged.String(), "timed out after 10s") {
		t.Fatalf("service log = %q", f.logged.String())
	}
}

// A request that ends normally leaves no record: only cancel, restart and
// failure export.
func TestCompletedRequestKeepsNoRuntimeRecord(t *testing.T) {
	var directories []string
	f := startRecordFixture(t, exportInto("{}", &directories))

	f.backend.outcome <- nil

	if request := f.finished(); request.Status != "completed" || request.RuntimeRecord != nil || len(directories) != 0 {
		t.Fatalf("completed request = %s, record %+v, exports into %v", request.Status, request.RuntimeRecord, directories)
	}
}

// Closing the worker, also after a restart, removes no export.
func TestClosingTheWorkerKeepsItsRuntimeRecord(t *testing.T) {
	var directories []string
	f := startRecordFixture(t, exportInto("{}", &directories))
	if _, err := f.CancelSessionWorker(f.receipt.WorkerID, CancelOptions{NoWIP: true}); err != nil {
		t.Fatal(err)
	}
	path := f.finished().RuntimeRecord.Path

	if _, err := f.CloseSessionWorkerResult(f.Context(), f.receipt.WorkerID); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(path); err != nil {
		t.Fatalf("closing the worker removed the export: %v", err)
	}
}

// An export that turns seven days old while the service runs goes within
// the hour, without a restart and without a new record.
func TestRuntimeRecordsGoByAgeWhileTheServiceRuns(t *testing.T) {
	s := newService(t.Context(), t.TempDir(), "", "")
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	scheduled := make(chan time.Duration, 1)
	var next func()
	s.afterFunc = func(delay time.Duration, run func()) {
		next = run
		scheduled <- delay
	}
	waitForPruning := func() {
		t.Helper()
		select {
		case delay := <-scheduled:
			if delay > time.Hour {
				t.Fatalf("the next pruning is %s away, want at most an hour", delay)
			}
		default:
			t.Fatal("no pruning is scheduled")
		}
	}
	if err := os.MkdirAll(s.runtimeRecordsPath(), 0o700); err != nil {
		t.Fatal(err)
	}
	export := filepath.Join(s.runtimeRecordsPath(), "request.json")
	if err := os.WriteFile(export, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	written := now.Add(-6*24*time.Hour - 23*time.Hour)
	if err := os.Chtimes(export, written, written); err != nil {
		t.Fatal(err)
	}

	s.startRuntimeRecordPruning()
	waitForPruning()
	if _, err := os.Stat(export); err != nil {
		t.Fatalf("an export younger than seven days went: %v", err)
	}

	now = now.Add(2 * time.Hour)
	next()
	waitForPruning()
	if _, err := os.Stat(export); !os.IsNotExist(err) {
		t.Fatalf("an export older than seven days stays while the service runs: %v", err)
	}
}

func TestRuntimeRecordsGoByAgeThenBySizeOldestFirst(t *testing.T) {
	directory := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	write := func(name string, size int, age time.Duration) string {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, bytes.Repeat([]byte("x"), size), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
		return path
	}
	tooOld := write("too-old.json", 10, 8*24*time.Hour)
	oldest := write("oldest.json", 40, 3*time.Hour)
	middle := write("middle.json", 40, 2*time.Hour)
	newest := write("newest.json", 40, time.Hour)

	pruneRuntimeRecords(directory, now, runtimeRecordMaxAge, 100)

	for path, kept := range map[string]bool{tooOld: false, oldest: false, middle: true, newest: true} {
		if _, err := os.Stat(path); (err == nil) != kept {
			t.Errorf("%s kept = %v, want %v", filepath.Base(path), err == nil, kept)
		}
	}
}
