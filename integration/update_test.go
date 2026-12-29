package integration

import (
	"encoding/json"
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
	h, skill := newUpdateHarness(t)
	dir := filepath.Dir(h.binary)
	oldPID, _ := servicePID(h)
	oldBuild := cliJSON[buildinfo.Build](h, "version", "--json")
	mcp := connectMCP(h)

	candidate := filepath.Join(dir, "candidate")
	// Give the candidate a different embedded skill so the running updater
	// cannot pass this test by copying its own version.
	const installedSkill = "Skill from the new build.\n"
	source, err := filepath.Abs("../skills/use-better-orchestrator/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(dir, "replacement.md")
	overlay := filepath.Join(dir, "overlay.json")
	data, err := json.Marshal(map[string]any{"Replace": map[string]string{source: replacement}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(replacement, []byte(installedSkill), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(overlay, data, 0600); err != nil {
		t.Fatal(err)
	}
	build := exec.CommandContext(h.context, "go", "build", "-trimpath", "-buildvcs=false", "-overlay", overlay, "-o", candidate, "./cmd/better-orchestrator")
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
	if readFile(t, skill) != previousSkill(t) {
		t.Fatal("busy update changed the skill")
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
	if got := readFile(t, skill); got != installedSkill {
		t.Fatalf("installed skill = %q", got)
	}
	for _, want := range []string{
		skill + ": Updated skill",
		"Old build: " + oldBuild.String(),
		"New build: " + newBuild.String(),
		"In Claude Code, reconnect this session (/mcp → Reconnect). In Copilot CLI, restart the session. In any other client, restart the session.",
		fmt.Sprintf("pid %d", newPID),
	} {
		if !strings.Contains(string(result.output), want) {
			t.Errorf("update output missing %q:\n%s", want, result.output)
		}
	}
	if strings.Contains(string(result.output), "In Codex") || strings.Contains(string(result.output), "SECRET") {
		t.Errorf("update output names an unregistered harness or a token:\n%s", result.output)
	}
	info := mcpJSON[mcpBuildResult](h, mcp, "session_info", struct{}{})
	if info.ServiceBuild == nil || *info.ServiceBuild != newBuild || info.MCPBuild != oldBuild || info.ReconnectHint != "" {
		t.Fatalf("session_info after update = %+v, want both builds and no hint for a build without a commit", info)
	}

	output, err = h.command("update").CombinedOutput()
	if err != nil || !strings.Contains(string(output), "already runs the current build") || strings.Contains(string(output), "Reconnect") {
		t.Fatalf("update with the current build = %v\n%s", err, output)
	}
	if pid, _ := servicePID(h); pid != newPID {
		t.Fatalf("current build restarted the service: %d → %d", newPID, pid)
	}
}

func TestUpdateRetriesSkillAfterPartialFailureOnCurrentBuild(t *testing.T) {
	h, skill := newUpdateHarness(t)
	pid, _ := servicePID(h)
	installer := writeUpdateInstaller(t, `cp `+shellPath(h.binary)+` "$GOBIN/better-orchestrator"`)
	codex := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(codex, nil, 0600); err != nil {
		t.Fatal(err)
	}
	h.env = append(h.env, "CODEX_HOME="+codex, "PATH="+installer+":"+os.Getenv("PATH"))
	output, err := h.command("update").CombinedOutput()
	if err == nil || !strings.Contains(string(output), codex) || !strings.Contains(string(output), skill+": Updated") ||
		!strings.Contains(string(output), "shared service confirmed") {
		t.Fatalf("partial skill update = %v\n%s", err, output)
	}
	want := readFile(t, "../skills/use-better-orchestrator/SKILL.md")
	if readFile(t, skill) != want {
		t.Fatal("an error in one home prevented the other skill update")
	}
	if err := os.Remove(codex); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(codex, "skills", "use-better-orchestrator", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(other), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte(previousSkill(t)), 0600); err != nil {
		t.Fatal(err)
	}
	output, err = h.command("update").CombinedOutput()
	if err != nil || readFile(t, other) != want || !strings.Contains(string(output), skill+": Skill already current") {
		t.Fatalf("repeat update = %v\n%s", err, output)
	}
	if got, _ := servicePID(h); got != pid {
		t.Fatalf("skill update restarted the service: %d → %d", pid, got)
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

func TestUpdateRestoresThePreviousServiceWhenCandidateCrashes(t *testing.T) {
	h, skill := newUpdateHarness(t)
	original, err := os.Stat(h.binary)
	if err != nil {
		t.Fatal(err)
	}
	oldPID, _ := servicePID(h)
	oldBuild := cliJSON[buildinfo.Build](h, "version", "--json")
	// The candidate passes the history check and fails only as a service.
	candidate := buildUpdateCandidate(t, "Every record restores.", 0)
	installer := writeUpdateInstaller(t, `cp `+shellPath(candidate)+` "$GOBIN/better-orchestrator"`)
	h.env = append(h.env, "PATH="+installer+":"+os.Getenv("PATH"))

	output, err := h.command("update").CombinedOutput()
	for _, want := range []string{"restored the previous binary and service", filepath.Join(h.stateDir, "service.log")} {
		if err == nil || !strings.Contains(string(output), want) {
			t.Fatalf("update after startup failure = %v, want %q\n%s", err, want, output)
		}
	}
	if readFile(t, skill) != previousSkill(t) {
		t.Fatal("rollback changed the skill")
	}
	installed, err := os.Stat(h.binary)
	if err != nil || !os.SameFile(original, installed) {
		t.Fatalf("update did not restore the previous executable: %v", err)
	}

	pid, _ := servicePID(h)
	session := connectMCP(h)
	result := mcpJSON[mcpBuildResult](h, session, "session_info", struct{}{})
	if pid == oldPID || !processAlive(pid) || result.ServiceBuild == nil || *result.ServiceBuild != oldBuild {
		t.Fatalf("rollback service pid %d → %d, session_info = %+v, want a running service on the previous build %s", oldPID, pid, result, oldBuild)
	}
}

func TestUpdateLeavesTheServiceAloneWhenTheCandidateCannotRestoreTheHistory(t *testing.T) {
	h, skill := newUpdateHarness(t)
	original, err := os.Stat(h.binary)
	if err != nil {
		t.Fatal(err)
	}
	oldPID, _ := servicePID(h)
	candidate := buildUpdateCandidate(t,
		"Would close the running worker worker_OPEN: worker worker_OPEN loaded closed (records request_A.json): worker role and checkout disagree", 1)
	installer := writeUpdateInstaller(t, `cp `+shellPath(candidate)+` "$GOBIN/better-orchestrator"`)
	h.env = append(h.env, "PATH="+installer+":"+os.Getenv("PATH"))

	output, err := h.command("update").CombinedOutput()

	for _, want := range []string{"worker_OPEN", "request_A.json", "the running service stays as it is"} {
		if err == nil || !strings.Contains(string(output), want) {
			t.Fatalf("update with a candidate that cannot restore the history = %v, want %q\n%s", err, want, output)
		}
	}
	if readFile(t, skill) != previousSkill(t) {
		t.Fatal("failed history check changed the skill")
	}
	if installed, err := os.Stat(h.binary); err != nil || !os.SameFile(original, installed) {
		t.Fatalf("update replaced the installed executable: %v", err)
	}
	if _, err := os.Stat(h.binary + ".previous"); !os.IsNotExist(err) {
		t.Fatalf("update saved a previous executable: %v", err)
	}
	if pid, _ := servicePID(h); pid != oldPID || !processAlive(pid) {
		t.Fatalf("update changed the service: pid %d → %d", oldPID, pid)
	}
}

// buildUpdateCandidate builds an executable that reports its build, answers
// the history check with checkOutput and checkExit, and fails to start a
// service.
func buildUpdateCandidate(t *testing.T, checkOutput string, checkExit int) string {
	t.Helper()
	dir := t.TempDir()
	module := "module github.com/jphwwu/better-orchestrator\n\ngo 1.25.0\n"
	source := fmt.Sprintf(`package main
import (
	"encoding/json"
	"fmt"
	"os"
	"runtime/debug"
)
func main() {
	if len(os.Args) == 3 && os.Args[1] == "version" && os.Args[2] == "--json" {
		build, _ := debug.ReadBuildInfo()
		_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"version": build.Main.Version})
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "serve" && os.Args[2] == "--check-history" {
		fmt.Println(%q)
		os.Exit(%d)
	}
	fmt.Fprintln(os.Stderr, "fixture service failed to start")
	os.Exit(1)
}
`, checkOutput, checkExit)
	packageDir := filepath.Join(dir, "cmd", "better-orchestrator")
	if err := os.MkdirAll(packageDir, 0700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		filepath.Join(dir, "go.mod"):         module,
		filepath.Join(packageDir, "main.go"): source,
	} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	candidate := filepath.Join(dir, "candidate")
	command := exec.CommandContext(t.Context(), "go", "build", "-buildvcs=false", "-o", candidate, "./cmd/better-orchestrator")
	command.Dir = dir
	command.Env = append(os.Environ(), "GOWORK=off")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build crashing update candidate: %v\n%s", err, output)
	}
	return candidate
}

func previousSkill(t *testing.T) string {
	t.Helper()
	return readFile(t, "../cmd/better-orchestrator/testdata/previous-skill.md")
}

func newUpdateHarness(t *testing.T) (*harness, string) {
	t.Helper()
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
	// A temporary HOME with a Claude Code and a Copilot CLI registration, so
	// the update names those two and never reads the real configuration.
	home := t.TempDir()
	for name, content := range map[string]string{
		".claude.json":             `{"mcpServers":{"better-orchestrator":{"command":"/x/better-orchestrator","args":["mcp","--shared"]}}}`,
		".copilot/mcp-config.json": `{"mcpServers":{"other":{"command":"x","env":{"TOKEN":"SECRET-OTHER"}},"better-orchestrator":{"command":"/x/better-orchestrator","args":["mcp","--shared"]}}}`,
	} {
		path := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	h.env = append(h.env, "HOME="+home, "CLAUDE_CONFIG_DIR=", "CODEX_HOME=")
	h.startService()
	stopStartedService(h)
	skill := filepath.Join(home, ".agents", "skills", "use-better-orchestrator", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skill), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skill, []byte(previousSkill(t)), 0600); err != nil {
		t.Fatal(err)
	}
	return h, skill
}

func writeUpdateInstaller(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}
