package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"golang.org/x/sys/unix"
)

// brokenHistory writes a state directory with one record that cannot be read.
func brokenHistory(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "request_BROKEN.json"), []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func runningWorkers(workers ...core.Worker) func(context.Context, string) (core.WorkerList, error) {
	return func(context.Context, string) (core.WorkerList, error) {
		return core.WorkerList{Workers: workers}, nil
	}
}

func TestHistoryCheckWithoutARunningServiceReportsButDoesNotRefuse(t *testing.T) {
	dir := brokenHistory(t)

	report, err := checkHistory(t.Context(), dir, func(context.Context, string) (core.WorkerList, error) {
		return core.WorkerList{}, errUnreachable
	})

	if err != nil || !report.OK() || len(report.Problems) != 1 || report.Problems[0].RunningWorker != "" {
		t.Fatalf("report = %+v, %v", report, err)
	}
	var text strings.Builder
	report.Write(&text)
	if !strings.Contains(text.String(), "request_BROKEN.json") {
		t.Fatalf("report text = %q", text.String())
	}
}

func TestHistoryCheckRefusesWhenItWouldNotRestoreARecordOfARunningWorker(t *testing.T) {
	dir := brokenHistory(t)

	report, err := checkHistory(t.Context(), dir, runningWorkers(core.Worker{ID: "worker_OPEN", LatestRequestID: "request_BROKEN"}))

	if err != nil || report.OK() || len(report.Problems) != 1 || report.Problems[0].RunningWorker != "worker_OPEN" {
		t.Fatalf("report = %+v, %v", report, err)
	}
	var text strings.Builder
	report.Write(&text)
	if !strings.Contains(text.String(), "worker_OPEN") || !strings.Contains(text.String(), "request_BROKEN.json") {
		t.Fatalf("report text = %q", text.String())
	}
}

func TestHistoryCheckAcceptsProblemsTheRunningServiceDoesNotHoldOpen(t *testing.T) {
	dir := brokenHistory(t)

	report, err := checkHistory(t.Context(), dir, runningWorkers(core.Worker{ID: "worker_OTHER", LatestRequestID: "request_OTHER"}))

	if err != nil || !report.OK() {
		t.Fatalf("report = %+v, %v", report, err)
	}
}

func TestHistoryCheckRefusesWhenTheRunningWorkersCannotBeRead(t *testing.T) {
	dir := brokenHistory(t)

	_, err := checkHistory(t.Context(), dir, func(context.Context, string) (core.WorkerList, error) {
		return core.WorkerList{}, errors.New("socket answered garbage")
	})

	if err == nil || !strings.Contains(err.Error(), "socket answered garbage") {
		t.Fatalf("check = %v", err)
	}
}

func TestHistoryCheckFailsWhenAStartWouldFail(t *testing.T) {
	notADirectory := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(notADirectory, nil, 0600); err != nil {
		t.Fatal(err)
	}

	report, err := checkHistory(t.Context(), notADirectory, runningWorkers())

	if err != nil || report.OK() || report.Failure == "" {
		t.Fatalf("report = %+v, %v", report, err)
	}
}

func TestHistoryCheckAcceptsAStateDirectoryThatDoesNotExistYet(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")

	report, err := checkHistory(t.Context(), dir, runningWorkers())

	if err != nil || !report.OK() || len(report.Problems) != 0 {
		t.Fatalf("report = %+v, %v", report, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the check created the state directory: %v", err)
	}
}

func TestHistoryCheckRunsBesideTheServiceLock(t *testing.T) {
	dir := brokenHistory(t)
	lock, err := acquireServiceLock(dir, unix.O_CREAT)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	report, err := checkHistory(t.Context(), dir, runningWorkers())

	if err != nil || len(report.Problems) != 1 {
		t.Fatalf("report beside the held lock = %+v, %v", report, err)
	}
	if held, err := serviceLockHeld(dir); err != nil || !held {
		t.Fatalf("the service lock after the check = %t, %v", held, err)
	}
}
