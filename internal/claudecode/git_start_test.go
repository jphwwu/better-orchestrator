//go:build darwin

package claudecode

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestClaudeCodeWritingLauncherDisablesXcrunCache(t *testing.T) {
	launch := launcher{role: worker.Writing, directory: t.TempDir()}
	env := launch.command(t.Context(), "--print").Environ()
	for _, entry := range []string{"XCRUN_NOCACHE=1", "xcrun_nocache=1", "TMPDIR=" + launch.directory} {
		if !slices.Contains(env, entry) {
			t.Errorf("the writing worker's native shell is missing %q", entry)
		}
	}
}

func TestClaudeCodeHostSandboxRunsFirstAndNextGitReadsQuietly(t *testing.T) {
	launch := hostLauncher(t)
	t.Setenv("HOME", sandboxtest.HostTempDir(t))
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	if err := os.WriteFile(filepath.Join(launch.checkout, "tracked.txt"), []byte("fixture change\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "tracked.txt"}} {
		git := exec.CommandContext(t.Context(), "git", args...)
		git.Dir = launch.checkout
		if output, err := git.CombinedOutput(); err != nil {
			t.Fatalf("fixture git %v: %v\n%s", args, err, output)
		}
	}
	t.Setenv("PATH", "/usr/bin:/bin")

	// The first call uses the host sandbox's PATH. The next explicitly
	// exercises Apple's launcher, which must work even with its cache closed.
	for _, git := range []string{"git", "/usr/bin/git"} {
		command := git + " status --short && " + git + " diff --cached && " + git + " --version"
		_, answers := askPermission(t, launch, command, nil)
		_, output, code := display(t, awaitAnswer(t, answers))
		if code != 0 || !strings.HasPrefix(output, "A  tracked.txt\n") || !strings.Contains(output, "+fixture change\n") ||
			!strings.Contains(output, "git version ") || !strings.Contains(output, "its host sandbox") ||
			strings.Contains(output, "xcrun_db") || unexpectedGitStderr(output) {
			t.Errorf("host command %q exited %d with:\n%s", command, code, output)
		}
	}
}

func TestClaudeCodeHostSandboxReportsMissingGitWithoutOfferingReplay(t *testing.T) {
	for _, test := range []struct {
		name, git, diagnostic string
		code                  int
	}{
		{"missing developer directory", "/usr/bin/git --version", "DEVELOPER_DIR path:", 1},
		{"missing executable in Zsh", "git --version", "command not found: git", 127},
		{"missing executable in Bash", "/bin/bash -c 'git --version'", "git: command not found", 127},
		{"missing executable in env", "/usr/bin/env git --version", "env: git: No such file or directory", 127},
	} {
		t.Run(test.name, func(t *testing.T) {
			launch := hostLauncher(t)
			home := sandboxtest.HostTempDir(t)
			t.Setenv("HOME", home)
			t.Setenv("PATH", launch.checkout)
			t.Setenv("DEVELOPER_DIR", filepath.Join(launch.checkout, "missing-tools"))

			// With approvals enabled, the denied write would ordinarily offer
			// a replay. Git's startup failure must report the original result.
			command := `printf x >> ran-once; /usr/bin/touch "$HOME/blocked"; ` + test.git
			_, answers := askPermission(t, launch, command, nil)
			_, output, code := display(t, awaitAnswer(t, answers))
			if code != test.code || !strings.Contains(output, test.diagnostic) || !strings.Contains(output, "Git is unavailable") ||
				!strings.Contains(output, "Seatbelt denied") || strings.Contains(output, "xcrun_db") {
				t.Errorf("host command exited %d with:\n%s", code, output)
			}
			if data, err := os.ReadFile(filepath.Join(launch.checkout, "ran-once")); err != nil || string(data) != "x" {
				t.Errorf("the first step did not run exactly once: %q, %v", data, err)
			}
			if _, err := os.Stat(filepath.Join(home, "blocked")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("protected write: want a missing file, got %v", err)
			}
		})
	}
}

// Apple's explicit launcher can ask Xcode for file-system notifications.
// The sandbox refuses those without affecting the read-only Git command.
func unexpectedGitStderr(output string) bool {
	_, stderr, found := strings.Cut(output, "[stderr]")
	if !found {
		return false
	}
	stderr, _, _ = strings.Cut(stderr, "[Better Orchestrator ran this command")
	for _, line := range strings.Split(strings.TrimSpace(stderr), "\n") {
		if !strings.Contains(line, "xcodebuild[") || !strings.HasSuffix(line, "DVTFilePathFSEvents: Failed to start fs event stream.") {
			return true
		}
	}
	return false
}
