package integration

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
)

func TestUpdateWithFakeInstallerRefusesBusyWorkersThenWaitsAndRestarts(t *testing.T) {
	h := newSessionFixture(t)
	h.crash()
	dir := t.TempDir()
	data, err := os.ReadFile(h.binary)
	if err != nil {
		t.Fatal(err)
	}
	h.binary = filepath.Join(dir, "better-orchestrator")
	if err := os.WriteFile(h.binary, data, 0700); err != nil {
		t.Fatal(err)
	}
	h.startService()
	stopStartedService(h)
	oldPID, _ := servicePID(h)
	oldBuild := cliJSON[buildinfo.Build](h, "version", "--json")
	mcp := connectMCP(h)

	candidate := filepath.Join(dir, "candidate")
	build := exec.CommandContext(h.context, "go", "build", "-buildvcs=false", "-o", candidate, "./cmd/better-orchestrator")
	build.Dir = ".."
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the fake installer's candidate: %v\n%s", err, output)
	}
	installer := writeUpdateInstaller(t, `[ "$GOPROXY" = direct ] && [ "$1" = install ] &&
		[ "$2" = github.com/jphwwu/better-orchestrator/cmd/better-orchestrator@main ] || exit 78
	cp `+shellPath(candidate)+` "$GOBIN/better-orchestrator"`)
	h.env = append(h.env, "PATH="+installer+":"+os.Getenv("PATH"))
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--name", "busy fixture", "--task", missingAckTask)
	pollUntil(t, func() bool {
		return cliJSON[testRequest](h, "status", worker.RequestID).Reply == partialReply
	})

	output, err := h.command("update").CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(string(output), "busy fixture") || !strings.Contains(string(output), "--wait") {
		t.Fatalf("update while busy = %v\n%s", err, output)
	}
	if pid, _ := servicePID(h); pid != oldPID {
		t.Fatalf("service changed while busy: %d → %d", oldPID, pid)
	}

	type updateResult struct {
		output []byte
		err    error
	}
	done := make(chan updateResult, 1)
	go func() {
		output, err := h.command("update", "--wait").CombinedOutput()
		done <- updateResult{output, err}
	}()
	select {
	case result := <-done:
		t.Fatalf("update --wait finished while busy: %v\n%s", result.err, result.output)
	case <-time.After(300 * time.Millisecond):
	}
	canceled := cliJSON[cancelReceipt](h, "cancel", worker.WorkerID)
	if canceled.WorkerID != worker.WorkerID || len(canceled.Requests) != 1 || canceled.Requests[0] != worker.RequestID {
		t.Fatalf("cancel busy fixture returned %+v, want request %s on worker %s", canceled, worker.RequestID, worker.WorkerID)
	}

	result := <-done
	newPID, _ := servicePID(h)
	newBuild := cliJSON[buildinfo.Build](h, "version", "--json")
	if result.err != nil || newPID == oldPID || !processAlive(newPID) {
		t.Fatalf("update --wait (pid %d → %d) = %v\n%s", oldPID, newPID, result.err, result.output)
	}
	for _, want := range []string{
		"Old build: " + oldBuild.String(),
		"New build: " + newBuild.String(),
		"/mcp → Reconnect",
		fmt.Sprintf("pid %d", newPID),
	} {
		if !strings.Contains(string(result.output), want) {
			t.Errorf("update output missing %q:\n%s", want, result.output)
		}
	}
	info := mcpJSON[mcpBuildResult](h, mcp, "session_info", struct{}{})
	if info.ServiceBuild == nil || *info.ServiceBuild != newBuild || info.MCPBuild != oldBuild ||
		!strings.Contains(info.ReconnectHint, "/mcp → Reconnect") {
		t.Fatalf("session_info after update = %+v, want the two builds and reconnect hint", info)
	}
}

func TestUpdateWithOfflineInstallerLeavesServiceRunning(t *testing.T) {
	h := newSessionFixture(t)
	h.env = append(h.env, "PATH="+writeUpdateInstaller(t, `echo 'Could not resolve host: github.com' >&2
	exit 1`)+":"+os.Getenv("PATH"))
	pid, _ := servicePID(h)

	output, err := h.command("update").CombinedOutput()
	if err == nil || !strings.Contains(string(output), "check your network connection") || !strings.Contains(string(output), "Could not resolve host") {
		t.Fatalf("offline update = %v\n%s", err, output)
	}
	if got, _ := servicePID(h); got != pid || !processAlive(pid) {
		t.Fatalf("offline update changed service pid %d → %d", pid, got)
	}
}

func writeUpdateInstaller(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}
