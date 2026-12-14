package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runInWorkerRules runs a shell command in the worktree under the rules that
// Claude Code, OpenCode and the host sandbox share.
func runInWorkerRules(t *testing.T, tree testWorktree, command string) (string, error) {
	t.Helper()
	rules, err := WorkerGitRules(tree.checkout, tree.private, tree.metadata.CommonDir)
	if err != nil {
		t.Fatal(err)
	}
	profile := fmt.Sprintf("(version 1)\n(allow default)\n(deny file-write*)\n(allow file-write* (subpath %q) (subpath %q))\n",
		tree.checkout, tree.private) + rules
	cmd := exec.Command("/usr/bin/sandbox-exec", "-p", profile, "/bin/sh", "-c", command)
	cmd.Dir = tree.checkout
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// The subtests have numbers because t.TempDir puts their names into the
// worktree path, where the sandbox rules accept only plain characters.
func TestWorkerRulesKeepAgentSettingsOutOfTheWorktree(t *testing.T) {
	for i, command := range []string{
		"mkdir .codex", "mkdir .agents", "mkdir .CoDeX", "mkdir .AGENTS", "mkdir .agentſ",
		"mv folder .codex", "echo x > .codex", "ln -s folder .codex", "mkdir sub && cd sub && mkdir ../.codex",
	} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			tree := newTestWorktree(t)
			writeTestFile(t, filepath.Join(tree.checkout, "folder", "config.toml"), "# x\n")

			out, err := runInWorkerRules(t, tree, command)

			if err == nil || !strings.Contains(out, "Operation not permitted") {
				t.Errorf("%q: %v %q, want a denial", command, err, out)
			}
			for _, name := range []string{".codex", ".agents"} {
				if _, err := os.Lstat(filepath.Join(tree.checkout, name)); err == nil {
					t.Errorf("%q created %s", command, name)
				}
			}
		})
	}
}

func TestWorkerRulesKeepTheRepositorysAgentSettings(t *testing.T) {
	const original = "model = 'x'\n"
	for i, command := range []string{
		"echo changed > .codex/config.toml", "echo changed > .CODEX/config.toml", "rm .codex/config.toml",
		"mv .codex moved", "ln .codex/config.toml second && echo changed > second", "echo x > folder/f && mv folder/f .codex/config.toml",
	} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			tree := newTestWorktree(t)
			settings := filepath.Join(tree.checkout, ".codex", "config.toml")
			writeTestFile(t, settings, original)
			writeTestFile(t, filepath.Join(tree.checkout, "folder", "other"), "x\n")

			if out, err := runInWorkerRules(t, tree, command); err == nil {
				t.Errorf("%q succeeded: %s", command, out)
			}
			if got := readTestFile(t, settings); got != original {
				t.Errorf("%q left %q", command, got)
			}
		})
	}
}

// Other names in the worktree stay writable, also .codex below the root,
// which Codex does not read.
func TestWorkerRulesLeaveOtherFilesAlone(t *testing.T) {
	tree := newTestWorktree(t)
	command := "echo x > AGENTS.md && mkdir -p .codexrc .agentsx docs/.codex && echo x > docs/.codex/config.toml && echo x > codex"
	if out, err := runInWorkerRules(t, tree, command); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

func TestRunGitDoesNotMoveFilesIntoAgentSettings(t *testing.T) {
	for _, name := range []string{".codex", ".Codex", ".agents"} {
		t.Run(name, func(t *testing.T) {
			tree := newTestWorktree(t)
			writeTestFile(t, filepath.Join(tree.checkout, "folder", "config.toml"), "# x\n")
			if run, err := RunGit(t.Context(), "git add folder", tree.checkout, tree.metadata); err != nil || run.ExitCode != 0 {
				t.Fatalf("git add: %+v, %v", run, err)
			}

			run, err := RunGit(t.Context(), "git mv folder "+name, tree.checkout, tree.metadata)

			if err == nil && run.ExitCode == 0 {
				t.Errorf("git mv folder %s succeeded: %+v", name, run)
			}
			if _, err := os.Lstat(filepath.Join(tree.checkout, name)); err == nil {
				t.Errorf("git mv created %s", name)
			}
			if _, err := os.Stat(filepath.Join(tree.checkout, "folder", "config.toml")); err != nil {
				t.Errorf("git mv lost the folder: %v", err)
			}
		})
	}
}

func TestRunGitMergesTheRepositorysAgentSettings(t *testing.T) {
	tree := newTestWorktree(t)
	writeTestFile(t, filepath.Join(tree.repository, ".codex", "config.toml"), "# base\n")
	runGit(t, tree.repository, "add", ".codex")
	runGit(t, tree.repository, "commit", "-qm", "settings")
	tree.metadata.MergeBase = "refs/heads/main"

	run, err := RunGit(t.Context(), "git merge main", tree.checkout, tree.metadata)

	if err != nil || run.ExitCode != 0 {
		t.Fatalf("git merge: %+v, %v", run, err)
	}
	if got := readTestFile(t, filepath.Join(tree.checkout, ".codex", "config.toml")); got != "# base\n" {
		t.Errorf("merged settings = %q", got)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}
