package integration

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestGettingStartedDirectCLIPreviewAndStart(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	guide := readFile(t, "../docs/getting-started.md")
	_, direct, _ := strings.Cut(guide, "### Direct CLI")
	_, example, _ := strings.Cut(direct, "```sh\n")
	example, _, _ = strings.Cut(example, "\n```")
	const check = "test -s HELLO.md"
	if !strings.HasPrefix(example, `"$BO_BIN" start --preview `) ||
		!strings.Contains(example, `--check "`+check+`"`) {
		t.Fatal("the direct CLI section must show the checked preview command")
	}
	if runtime.GOOS != "darwin" {
		example = strings.ReplaceAll(example, "  --check \""+check+"\" \\\n", "")
	}

	dir := t.TempDir()
	adapter := filepath.Join(dir, "app-server")
	if output, err := exec.CommandContext(t.Context(), "go", "build", "-o", adapter, "testdata/quick_start_adapter.go").CombinedOutput(); err != nil {
		t.Fatalf("build local adapter: %v\n%s", err, output)
	}
	launches := filepath.Join(dir, "launches")
	codex := filepath.Join(dir, "codex")
	script := "#!/bin/sh\n" +
		"case \"$*\" in\n" +
		"'login status') printf '%s\\n' 'Logged in using the local adapter' ;;\n" +
		"app-server*) printf '%s\\n' 'app-server' >>" + shellPath(launches) + "; exec " + shellPath(adapter) + " ;;\n" +
		"*) exit 1 ;;\n" +
		"esac\n"
	if err := os.WriteFile(codex, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", codex)
	h := prepareHarness(t, http.NotFoundHandler(), suiteBinary, harnessLifetime)
	h.t = t
	h.env = append(h.env,
		"BETTER_ORCHESTRATOR_NO_SIGNIN_CHECK=",
		"BETTER_ORCHESTRATOR_CLAUDE=/nonexistent/claude",
		"BETTER_ORCHESTRATOR_OPENCODE=/nonexistent/opencode",
		"BETTER_ORCHESTRATOR_COPILOT=/nonexistent/copilot",
	)
	gitInCheckout(h, h.repo, "config", "user.name", "Fixture")
	gitInCheckout(h, h.repo, "config", "user.email", "fixture@example.invalid")
	commitInitialFile(h)
	worktrees := gitInCheckout(h, h.repo, "worktree", "list", "--porcelain")
	h.startService()

	runExample := func(command string, result any) {
		t.Helper()
		shell := exec.CommandContext(h.context, "/bin/sh", "-ec", command)
		shell.Dir = h.repo
		shell.Env = append(slices.Clone(h.env), "BO_BIN="+h.binary)
		output, err := shell.CombinedOutput()
		if err != nil {
			t.Fatalf("run documented command: %v\n%s", err, output)
		}
		if err := json.Unmarshal(output, result); err != nil {
			t.Fatalf("decode documented command: %v\n%s", err, output)
		}
	}

	var preview core.WorkerStartPreview
	runExample(example, &preview)
	if preview.Runtime != core.RuntimeCodex || preview.Role != "writing" ||
		preview.AccessReport == nil || !preview.AccessReport.BroadAccess {
		t.Fatalf("preview = %+v, want a Codex writer with broad read access", preview)
	}
	if workers := cliJSON[core.WorkerList](h, "list", "--all").Workers; len(workers) != 0 {
		t.Fatalf("preview created workers: %+v", workers)
	}
	if got := gitInCheckout(h, h.repo, "worktree", "list", "--porcelain"); got != worktrees {
		t.Fatalf("preview changed worktrees:\n%s", got)
	}
	if _, err := os.Stat(launches); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preview launched the local App Server or the launch log could not be checked: %v", err)
	}

	var receipt testReceipt
	runExample(strings.Replace(example, " --preview", "", 1), &receipt)
	if receipt.Runtime != "codex" || receipt.RequestID == "" || receipt.WorkerID == "" {
		t.Fatalf("unexpected start receipt: %+v", receipt)
	}
	if result := cliJSON[testRequest](h, "wait", receipt.RequestID); result.Status != "completed" {
		t.Fatalf("direct CLI request = %s (%s)", result.Status, result.Error)
	}
	changes := cliJSON[core.RequestChanges](h, "changes", receipt.RequestID, "--patch")
	if !strings.Contains(changes.Worktree.Committed.Patch, "+# Hello from the local adapter") {
		t.Fatalf("the worker did not commit HELLO.md: %+v", changes.Worktree.Committed)
	}
	if runtime.GOOS == "darwin" && (changes.Check == nil || changes.Check.Status != "passed" ||
		len(changes.Check.Commands) != 1 || changes.Check.Commands[0].Command != check) {
		t.Fatalf("the documented check did not pass: %+v", changes.Check)
	}
	if _, err := os.Stat(filepath.Join(h.repo, "HELLO.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the base checkout should not have HELLO.md: %v", err)
	}
}
