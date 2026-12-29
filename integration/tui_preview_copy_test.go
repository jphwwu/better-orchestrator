package integration

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestTUICopiedDirectPreviewIsExecutableWithoutStartingAWorker(t *testing.T) {
	t.Run("preview succeeds", func(t *testing.T) { testTUIReopensAfterPreview(t, true) })
	t.Run("runtime missing", func(t *testing.T) { testTUIReopensAfterPreview(t, false) })
}

func testTUIReopensAfterPreview(t *testing.T, runtimeInstalled bool) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// Keep the service's Unix socket paths short even with a long installation path.
	root, err := os.MkdirTemp("/tmp", "bo-preview-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	ctx, cancel := context.WithTimeout(t.Context(), eventDeadline)
	t.Cleanup(cancel)

	install := filepath.Join(root, "Jamie's Better Orchestrator installation with spaces", "bin")
	repo := filepath.Join(root, "repo")
	for _, dir := range []string{install, repo} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	binary := filepath.Join(install, "better-orchestrator")
	compiled, err := os.ReadFile(suiteBinary)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binary, compiled, 0700); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(root, "codex-calls")
	codex := filepath.Join(root, "codex")
	adapter := "#!/bin/sh\n" +
		"printf '%s\\n' \"$*\" >>" + shellPath(calls) + "\n" +
		"[ \"$*\" = 'login status' ] || exit 1\n" +
		"printf '%s\\n' 'Logged in using the local adapter'\n"
	if runtimeInstalled {
		if err := os.WriteFile(codex, []byte(adapter), 0700); err != nil {
			t.Fatal(err)
		}
	}
	state := filepath.Join(root, "state")
	h := &harness{
		t: t, context: ctx, binary: binary, repo: repo, stateDir: state,
		env: append(os.Environ(),
			"HOME="+root, "CODEX_HOME="+filepath.Join(root, "codex-home"),
			"BETTER_ORCHESTRATOR_STATE_DIR="+state, "BETTER_ORCHESTRATOR_SESSION=", "BETTER_ORCHESTRATOR_NO_AUTOSTART=1",
			"BETTER_ORCHESTRATOR_NO_SIGNIN_CHECK=", "BETTER_ORCHESTRATOR_CODEX="+codex,
			"BETTER_ORCHESTRATOR_CLAUDE=/nonexistent/claude", "BETTER_ORCHESTRATOR_OPENCODE=/nonexistent/opencode",
			"BETTER_ORCHESTRATOR_COPILOT=/nonexistent/copilot"),
	}
	gitInCheckout(h, repo, "init", "--quiet")
	head := commitInitialFile(h)
	refs := gitInCheckout(h, repo, "show-ref")
	worktrees := gitInCheckout(h, repo, "worktree", "list", "--porcelain")

	// The PTY captures OSC 52. This PATH keeps the system clipboard out of the test on macOS too.
	terminalHarness := *h
	terminalHarness.env = append(slices.Clone(h.env), "PATH="+t.TempDir(), "BETTER_ORCHESTRATOR_REPO=")
	terminal := openTerminalAt(&terminalHarness, 24, 80)
	terminal.expect(ctx, t, "Copy preview")
	const osc52 = "\x1b]52;c;"
	terminal.mu.Lock()
	copiedOnStartup := strings.Contains(terminal.text.String(), osc52)
	terminal.mu.Unlock()
	if copiedOnStartup {
		t.Fatal("setup copied text before the user requested it")
	}
	terminal.typeKeys(t, "\x10") // Ctrl+P
	terminal.expect(ctx, t, "Direct CLI preview sent to the terminal clipboard. If empty, type it by hand.")
	terminal.detach(ctx, t)
	terminal.mu.Lock()
	_, encoded, found := strings.Cut(terminal.text.String(), osc52)
	terminal.mu.Unlock()
	encoded, remaining, closed := strings.Cut(encoded, "\x07")
	if !found || !closed || strings.Contains(remaining, osc52) {
		t.Fatal("expected exactly one OSC 52 clipboard write")
	}
	command, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("decode clipboard text: %v", err)
	}
	if sessions := listedSessions(h); len(sessions) != 0 {
		t.Fatalf("copying the preview started sessions: %+v", sessions)
	}
	if _, err := os.Stat(calls); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("copying the preview invoked the runtime or its call log could not be checked: %v", err)
	}
	if !strings.Contains(string(command), `"$BO_BIN" start --preview `) {
		t.Fatalf("copied command does not request preview: %q", command)
	}
	assignment, _, _ := strings.Cut(string(command), "; ")
	runningBinary := strings.TrimPrefix(assignment, "BO_BIN=")

	// The copied command can start the test service even if runtime preflight fails.
	t.Cleanup(func() {
		if pid, ok := servicePID(h); ok && pid > 0 {
			if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
				t.Errorf("stop preview service: %v", err)
				return
			}
			cleanupCtx, cancel := context.WithTimeout(context.Background(), eventDeadline)
			defer cancel()
			pollUntilContext(t, cleanupCtx, func() bool {
				_, err := os.Lstat(filepath.Join(state, "tui.sock"))
				return errors.Is(err, os.ErrNotExist)
			})
		}
	})
	shell := exec.CommandContext(ctx, "/bin/sh", "-ec", string(command))
	shell.Dir = repo
	shell.Env = append(withAutostart(h), "BO_BIN=/nonexistent/bo-bin")
	output, err := shell.CombinedOutput()
	if runtimeInstalled {
		if err != nil {
			t.Fatalf("run copied preview: %v\n%s", err, output)
		}
		var preview core.WorkerStartPreview
		if err := json.Unmarshal(output, &preview); err != nil {
			t.Fatalf("decode copied preview: %v\n%s", err, output)
		}
		var checks []string
		if runtime.GOOS == "darwin" {
			checks = []string{"test -s HELLO.md"}
		}
		if preview.Runtime != core.RuntimeCodex || preview.Role != "writing" || !slices.Equal(preview.CheckCommands, checks) {
			t.Fatalf("unexpected start settings from copied preview: %+v", preview)
		}
	} else if err == nil || !strings.Contains(string(output), "not installed") {
		t.Fatalf("preview with missing runtime = %v, output %s", err, output)
	}
	if sessions := listedSessions(h); len(sessions) != 1 || !sessions[0].Shared {
		t.Fatalf("preview did not leave the test shared service running: %+v", sessions)
	}

	var reopened []*terminalOutput
	for _, size := range [][2]uint16{{24, 80}, {30, 105}} {
		view := openTerminalAt(&terminalHarness, size[0], size[1])
		reopened = append(reopened, view)
		rows, columns := int(size[0]), int(size[1])
		initial := view.expectScreen(t, rows, columns, "onboarding for a running empty service", screenHas(
			"No live workers in this session", "Copy preview", "start --preview",
			"Preview shows settings without a worker or model request.",
			"Remove --preview to start and use your subscription or API billing.",
			"Codex can also read files outside this project.",
			"Optional chat · MCP", "Copy Claude Code command",
		))
		if strings.Contains(initial, "Select a worker") || strings.Contains(initial, "No running sessions yet") ||
			strings.Contains(view.raw(), osc52) {
			t.Fatalf("unexpected onboarding for the running service:\n%s", initial)
		}
		view.typeKeys(t, "\x10") // Ctrl+P
		view.expect(ctx, t, "Direct CLI preview sent to the terminal clipboard")
		view.typeKeys(t, "\x17") // Ctrl+W
		view.expect(ctx, t, "Claude Code command sent to the terminal clipboard")
		copies := strings.Split(view.raw(), osc52)[1:]
		if len(copies) != 2 {
			t.Fatalf("got %d terminal clipboard writes, want two", len(copies))
		}
		for i, want := range []string{
			string(command),
			"claude mcp add --scope user better-orchestrator -- " + runningBinary + " mcp --shared",
		} {
			encoded, _, closed := strings.Cut(copies[i], "\x07")
			got, err := base64.StdEncoding.DecodeString(encoded)
			if !closed || err != nil || string(got) != want {
				t.Fatalf("clipboard write %d = %q, err %v, want %q", i+1, got, err, want)
			}
		}
		view.typeKeys(t, "\x19") // Ctrl+Y
		view.expectScreen(t, rows, columns, "worker archive", screenHas("Worker archive"))
		view.typeKeys(t, "\x19")
		view.expectScreen(t, rows, columns, "onboarding after closing the archive", screenHas("Copy preview"))
	}
	for _, view := range reopened {
		view.detach(ctx, t)
	}

	if workers := cliJSON[core.WorkerList](h, "list", "--all").Workers; len(workers) != 0 {
		t.Fatalf("preview created workers: %+v", workers)
	}
	if runtimeInstalled {
		if got := readFile(t, calls); got != "login status\n" {
			t.Fatalf("preview ran runtime commands beyond the local sign-in probe: %q", got)
		}
	} else if _, err := os.Stat(calls); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected runtime call log after failed preview: %v", err)
	}
	for _, pattern := range []string{"worker.*.json", "request_*.json"} {
		if files, err := filepath.Glob(filepath.Join(state, pattern)); err != nil || len(files) != 0 {
			t.Fatalf("preview or onboarding left history files %v, glob error %v", files, err)
		}
	}
	if gitInCheckout(h, repo, "rev-parse", "HEAD") != head || gitInCheckout(h, repo, "show-ref") != refs ||
		gitInCheckout(h, repo, "worktree", "list", "--porcelain") != worktrees || gitInCheckout(h, repo, "status", "--porcelain") != "" {
		t.Fatal("the copy or preview changed the fixture repository")
	}
}
