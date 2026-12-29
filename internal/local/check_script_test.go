package local

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// checkFixture is a repository with the check script, its Git hooks and a
// remote. A fake go records every test run and fails while the file fail
// exists.
type checkFixture struct {
	t            *testing.T
	root, remote string
	tools        string
}

func newCheckFixture(t *testing.T) checkFixture {
	t.Helper()
	dir := t.TempDir()
	f := checkFixture{t: t, root: filepath.Join(dir, "repo"), remote: filepath.Join(dir, "remote.git"), tools: filepath.Join(dir, "tools")}
	f.command(dir, "git", "init", "-q", "--bare", f.remote)
	f.command(dir, "git", "init", "-q", "-b", "main", f.root)
	for _, path := range []string{"scripts/check.sh", ".githooks/pre-commit", ".githooks/pre-push"} {
		content, err := os.ReadFile(filepath.Join("..", "..", path))
		if err != nil {
			t.Fatal(err)
		}
		f.write(filepath.Join(f.root, path), string(content), 0o755)
	}
	f.write(filepath.Join(f.tools, "gofmt"), "#!/bin/sh\n", 0o755)
	f.write(filepath.Join(f.tools, "go"), `#!/bin/sh
case "$1" in
env) case "$2" in
	GOVERSION) printf 'go1.0\ndarwin\narm64\n' ;;
	GOFLAGS) echo "$GOFLAGS" ;;
	GOWORK) echo "$GOWORK" ;;
	*) echo ;;
	esac ;;
test) case " $* " in *" -list "*) [ ! -f "`+f.tools+`/tests" ] || cat "`+f.tools+`/tests"; exit 0 ;; esac
	echo run >> "`+f.tools+`/runs"
	[ ! -e "`+f.tools+`/fail" ] || exit 1
	# A shard whose pattern names the failing test fails with a log of its own.
	if [ -f "`+f.tools+`/failing" ]; then case "$*" in *"$(cat "`+f.tools+`/failing")"*) echo "shard log: $*"; exit 1 ;; esac; fi
	# A shard that hangs until it is ended.
	if [ -f "`+f.tools+`/hang" ]; then case "$*" in *" -run "*) echo $$ >> "`+f.tools+`/shard-pids"; exec sleep 30 ;; esac; fi
	exit 0 ;;
esac
`, 0o755)
	f.command(f.root, "git", "config", "core.hooksPath", ".githooks")
	f.command(f.root, "git", "remote", "add", "origin", f.remote)
	f.commit("package main\n")
	return f
}

func (f checkFixture) write(path, content string, mode os.FileMode) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		f.t.Fatal(err)
	}
}

func (f checkFixture) try(dir, name string, args ...string) (string, error) {
	command := exec.CommandContext(f.t.Context(), name, args...)
	command.Dir = dir
	command.Env = append(os.Environ(), "PATH="+f.tools+":"+os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null",
		"GOFLAGS=", "GOWORK=", "GIT_AUTHOR_NAME=F", "GIT_AUTHOR_EMAIL=f@x", "GIT_COMMITTER_NAME=F", "GIT_COMMITTER_EMAIL=f@x")
	output, err := command.CombinedOutput()
	return string(output), err
}

func (f checkFixture) command(dir, name string, args ...string) string {
	f.t.Helper()
	output, err := f.try(dir, name, args...)
	if err != nil {
		f.t.Fatalf("%s %v: %v\n%s", name, args, err, output)
	}
	return output
}

func (f checkFixture) commit(source string) {
	f.t.Helper()
	f.write(filepath.Join(f.root, "main.go"), source, 0o644)
	f.command(f.root, "git", "add", "-A")
	f.command(f.root, "git", "commit", "-qm", "change")
}

// runs is how often the check ran its two go test commands.
func (f checkFixture) runs() int {
	data, _ := os.ReadFile(filepath.Join(f.tools, "runs"))
	return strings.Count(string(data), "run") / 2
}

func TestPushTestsATreeThatPassedOnlyOnce(t *testing.T) {
	f := newCheckFixture(t)

	// The check passes, and the push itself fails.
	f.command(f.root, "git", "remote", "set-url", "--push", "origin", f.remote)
	f.write(filepath.Join(f.remote, "hooks", "pre-receive"), "#!/bin/sh\nexit 1\n", 0o755)
	if output, err := f.try(f.root, "git", "push", "origin", "main"); err == nil {
		t.Fatalf("the remote took the push:\n%s", output)
	}
	if f.runs() != 1 {
		t.Fatalf("the first push ran the tests %d times, want 1", f.runs())
	}
	if err := os.Remove(filepath.Join(f.remote, "hooks", "pre-receive")); err != nil {
		t.Fatal(err)
	}
	if output := f.command(f.root, "git", "push", "origin", "main"); !strings.Contains(output, "passed the full check") || f.runs() != 1 {
		t.Fatalf("the second push ran the tests %d times:\n%s", f.runs(), output)
	}

	f.commit("package main // changed\n")
	f.command(f.root, "git", "push", "origin", "main")
	if f.runs() != 2 {
		t.Errorf("a new tree was pushed after %d test runs, want 2", f.runs())
	}
	f.command(f.root, "scripts/check.sh")
	if f.runs() != 3 {
		t.Errorf("the plain check ran the tests %d times, want 3", f.runs())
	}
}

func TestRejectedPushKeepsPassWithNestedWorktree(t *testing.T) {
	f := newCheckFixture(t)
	f.write(filepath.Join(f.root, ".git", "info", "exclude"), "/.claude/\nignored.go\n", 0o644)
	nested := filepath.Join(f.root, ".claude", "worktrees", "other writer")
	f.command(f.root, "git", "worktree", "add", "-q", "--detach", nested)
	f.write(filepath.Join(nested, "ignored.go"), "package main\n", 0o644)
	f.write(filepath.Join(f.remote, "hooks", "pre-receive"), "#!/bin/sh\necho rejecting-push >&2\nexit 1\n", 0o755)
	rejectPush := func() string {
		t.Helper()
		output, err := f.try(f.root, "git", "push", "origin", "main")
		if err == nil || !strings.Contains(output, "rejecting-push") {
			t.Fatalf("push did not reach the rejecting remote:\n%s", output)
		}
		return output
	}

	rejectPush()
	record := filepath.Join(f.root, ".git", "checked-trees")
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	tree := strings.TrimSpace(f.command(f.root, "git", "rev-parse", "HEAD^{tree}"))
	if !strings.HasSuffix(string(data), " "+tree+" go1.0 darwin arm64\n") || f.runs() != 1 {
		t.Fatalf("after the rejected push, got record %q and %d runs", data, f.runs())
	}
	if output := rejectPush(); !strings.Contains(output, "passed the full check") || f.runs() != 1 {
		t.Fatalf("the retry ran tests %d times in total:\n%s", f.runs(), output)
	}
}

func TestNestedWorktreeDoesNotHideLocalChanges(t *testing.T) {
	f := newCheckFixture(t)
	f.write(filepath.Join(f.root, ".git", "info", "exclude"), "/.scratch/\n/visible/\n", 0o644)
	dir := ".scratch/writer [1]"
	f.command(f.root, "git", "worktree", "add", "-q", "--detach", dir)
	f.command(f.root, "scripts/check.sh")
	if output := f.command(f.root, "scripts/check.sh", "--unless-passed"); f.runs() != 1 {
		t.Fatalf("the ignored writer blocked a clean check:\n%s", output)
	}

	wantRun := func(reason string, args ...string) {
		t.Helper()
		before := f.runs()
		output := f.command(f.root, "env", append(args, "scripts/check.sh", "--unless-passed")...)
		if f.runs() != before+1 {
			t.Errorf("reused a clean check despite %s:\n%s", reason, output)
		}
	}
	wantRun("test options", "GOFLAGS=-tags=extra")
	wantRun("a Go workspace", "GOWORK=/workspace/go.work")
	for _, path := range []string{dir + "-other/ignored.go", ".scratch/writer 1/ignored.go", "local.go"} {
		local := filepath.Join(f.root, path)
		f.write(local, "package main\n", 0o644)
		wantRun(path)
		if err := os.Remove(local); err != nil {
			t.Fatal(err)
		}
	}

	// A directory entry alone does not establish worktree ownership.
	unregistered := filepath.Join(f.root, ".scratch", "standalone")
	f.command(f.root, "git", "init", "-q", unregistered)
	f.write(filepath.Join(unregistered, "ignored.go"), "package main\n", 0o644)
	wantRun("an unregistered repository")
	if err := os.Rename(unregistered, filepath.Join(filepath.Dir(f.root), "standalone")); err != nil {
		t.Fatal(err)
	}
	if output := f.command(f.root, "scripts/check.sh", "--unless-passed"); !strings.Contains(output, "passed the full check") {
		t.Fatalf("the clean tree lost its pass:\n%s", output)
	}

	// Go can still visit a checkout in an ordinary package directory.
	f.command(f.root, "git", "worktree", "add", "-q", "--detach", "visible")
	wantRun("a visible nested worktree")
}

func TestCheckRecordsOnlyWhatItTested(t *testing.T) {
	again := func(f checkFixture) int {
		f.t.Helper()
		before := f.runs()
		if output, err := f.try(f.root, "scripts/check.sh", "--unless-passed"); err != nil {
			f.t.Fatalf("check: %v\n%s", err, output)
		}
		return f.runs() - before
	}

	t.Run("a failed check", func(t *testing.T) {
		f := newCheckFixture(t)
		f.write(filepath.Join(f.tools, "fail"), "", 0o644)
		if output, err := f.try(f.root, "scripts/check.sh"); err == nil {
			t.Fatalf("the failing check passed:\n%s", output)
		}
		if err := os.Remove(filepath.Join(f.tools, "fail")); err != nil {
			t.Fatal(err)
		}
		if again(f) != 1 {
			t.Error("a failed check was recorded")
		}
	})
	t.Run("uncommitted changes", func(t *testing.T) {
		f := newCheckFixture(t)
		f.write(filepath.Join(f.root, "extra.go"), "package main\n", 0o644)
		f.command(f.root, "scripts/check.sh")
		if err := os.Remove(filepath.Join(f.root, "extra.go")); err != nil {
			t.Fatal(err)
		}
		if again(f) != 1 {
			t.Error("a check with other files counted for the commit")
		}
	})
	t.Run("ignored Go files and test options", func(t *testing.T) {
		f := newCheckFixture(t)
		f.write(filepath.Join(f.root, ".git", "info", "exclude"), "ignored.go\n", 0o644)
		f.write(filepath.Join(f.root, "ignored.go"), "package main\n", 0o644)
		f.command(f.root, "scripts/check.sh")
		if err := os.Remove(filepath.Join(f.root, "ignored.go")); err != nil {
			t.Fatal(err)
		}
		f.command(f.root, "env", "GOFLAGS=-skip=.", "scripts/check.sh")
		if again(f) != 1 {
			t.Error("a check with an ignored file or with options counted for the commit")
		}
	})
	t.Run("a later failure", func(t *testing.T) {
		f := newCheckFixture(t)
		f.command(f.root, "scripts/check.sh")
		f.write(filepath.Join(f.tools, "fail"), "", 0o644)
		if output, err := f.try(f.root, "scripts/check.sh"); err == nil {
			t.Fatalf("the failing check passed:\n%s", output)
		}
		if err := os.Remove(filepath.Join(f.tools, "fail")); err != nil {
			t.Fatal(err)
		}
		if again(f) != 1 {
			t.Error("the earlier pass outlived a later failure")
		}
	})
	t.Run("an old or damaged record", func(t *testing.T) {
		f := newCheckFixture(t)
		f.command(f.root, "scripts/check.sh")
		if again(f) != 0 {
			t.Fatal("the fresh record was not used")
		}
		record := filepath.Join(f.root, ".git", "checked-trees")
		data, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		_, state, _ := strings.Cut(string(data), " ")
		for _, at := range []string{"1000000000 ", "9000000000 ", "", "x "} {
			f.write(record, at+state, 0o644)
			if again(f) != 1 {
				t.Errorf("a record with the time %q was used", at)
			}
		}
	})
	t.Run("another worktree", func(t *testing.T) {
		f := newCheckFixture(t)
		f.command(f.root, "scripts/check.sh")
		linked := filepath.Join(filepath.Dir(f.root), "linked")
		f.command(f.root, "git", "worktree", "add", "-q", "--detach", linked)
		if output := f.command(linked, "scripts/check.sh", "--unless-passed"); f.runs() != 1 {
			t.Errorf("the same tree was tested again in a linked worktree:\n%s", output)
		}
	})
}

// The integration tests run in several go test processes, one pattern each.
// A failing shard fails the check, and its log is printed.
func TestShardedIntegrationTestsFailTheCheckWithTheShardLog(t *testing.T) {
	f := newCheckFixture(t)
	f.write(filepath.Join(f.tools, "tests"), "TestOne\nTestTwo\nTestThree\nTestFour\nTestFive\n", 0o644)

	output := f.command(f.root, "scripts/check.sh")
	for shard := 1; shard <= 4; shard++ {
		if want := "integration shard " + strconv.Itoa(shard) + " of 4: ok"; !strings.Contains(output, want) {
			t.Errorf("the check did not say %q:\n%s", want, output)
		}
	}

	f.write(filepath.Join(f.tools, "failing"), "TestTwo", 0o644)
	output, err := f.try(f.root, "scripts/check.sh")
	if err == nil {
		t.Fatalf("the check passed with a failing shard:\n%s", output)
	}
	for _, want := range []string{"integration shard 2 of 4 FAILED", "shard log: test -trimpath -count=1 -timeout 20m -run ^(TestTwo)$ ./integration", "integration shard 1 of 4: ok"} {
		if !strings.Contains(output, want) {
			t.Errorf("the output lacks %q:\n%s", want, output)
		}
	}
	if strings.Contains(output, "integration shard 1 of 4 FAILED") {
		t.Errorf("a passing shard was reported as failed:\n%s", output)
	}
	// The failed check took back the earlier pass.
	before := f.runs()
	if err := os.Remove(filepath.Join(f.tools, "failing")); err != nil {
		t.Fatal(err)
	}
	f.command(f.root, "scripts/check.sh", "--unless-passed")
	if f.runs() == before {
		t.Error("a failed sharded check left the earlier pass in place")
	}
}

// An interrupted check ends its shards instead of leaving them running.
func TestInterruptedCheckEndsItsShards(t *testing.T) {
	f := newCheckFixture(t)
	f.write(filepath.Join(f.tools, "tests"), "TestOne\nTestTwo\nTestThree\nTestFour\n", 0o644)
	f.write(filepath.Join(f.tools, "hang"), "", 0o644)

	command := exec.CommandContext(t.Context(), "scripts/check.sh")
	command.Dir = f.root
	command.Env = append(os.Environ(), "PATH="+f.tools+":"+os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	var pids []int
	deadline := time.Now().Add(30 * time.Second)
	for len(pids) < 4 {
		if time.Now().After(deadline) {
			_ = command.Process.Kill()
			t.Fatalf("only %d shards started", len(pids))
		}
		time.Sleep(20 * time.Millisecond)
		data, _ := os.ReadFile(filepath.Join(f.tools, "shard-pids"))
		pids = pids[:0]
		for _, field := range strings.Fields(string(data)) {
			if pid, err := strconv.Atoi(field); err == nil {
				pids = append(pids, pid)
			}
		}
	}
	if err := command.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	_ = command.Wait()
	for _, pid := range pids {
		ended := false
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end) && !ended; time.Sleep(20 * time.Millisecond) {
			ended = errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
		}
		if !ended {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Errorf("shard %d kept running after the check was terminated", pid)
		}
	}
}
