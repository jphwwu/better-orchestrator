package local

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	t                 *testing.T
	root, remote      string
	tools             string
	integrationShards string
}

func newCheckFixture(t *testing.T) checkFixture {
	t.Helper()
	dir := t.TempDir()
	f := checkFixture{
		t:                 t,
		root:              filepath.Join(dir, "repo"),
		remote:            filepath.Join(dir, "remote.git"),
		tools:             filepath.Join(dir, "tools"),
		integrationShards: "4",
	}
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
test) case "$*" in *" ./integration") printf '%s\n' "$*" >> "`+f.tools+`/integration-calls" ;; esac
	case " $* " in *" -list "*) [ ! -f "`+f.tools+`/tests" ] || cat "`+f.tools+`/tests"; exit 0 ;; esac
	echo run >> "`+f.tools+`/runs"
	[ ! -e "`+f.tools+`/fail" ] || exit 1
	# A shard whose pattern names the failing test fails with a log of its own.
	if [ -f "`+f.tools+`/failing" ]; then case "$*" in *"$(cat "`+f.tools+`/failing")"*) echo "shard log: $*"; exit 1 ;; esac; fi
	# Keep a child in the shard's process group and reap it on termination.
	if [ -f "`+f.tools+`/hang" ]; then
		case "$*" in *" -run "*)
			while [ -f "`+f.tools+`/hang" ]; do sleep 0.1; done &
			child=$!
			trap 'wait "$child"; exit 143' TERM
			printf '%s %s\n' "$$" "$child" >> "`+f.tools+`/shard-pids"
			wait "$child"
			;;
		esac
	fi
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

func (f checkFixture) newCommand(dir, name string, args ...string) *exec.Cmd {
	command := exec.CommandContext(f.t.Context(), name, args...)
	command.Dir = dir
	// The outer check can use a different shard count from this fixture.
	command.Env = append(os.Environ(), "PATH="+f.tools+":"+os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null",
		"CHECK_INTEGRATION_SHARDS="+f.integrationShards,
		"GOFLAGS=", "GOWORK=", "GIT_AUTHOR_NAME=F", "GIT_AUTHOR_EMAIL=f@x", "GIT_COMMITTER_NAME=F", "GIT_COMMITTER_EMAIL=f@x")
	return command
}

func (f checkFixture) try(dir, name string, args ...string) (string, error) {
	output, err := f.newCommand(dir, name, args...).CombinedOutput()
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

func (f checkFixture) assertIntegrationCalls(want ...string) {
	f.t.Helper()
	path := filepath.Join(f.tools, "integration-calls")
	data, err := os.ReadFile(path)
	if err != nil {
		f.t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	slices.Sort(got)
	want = slices.Sorted(slices.Values(want))
	if !slices.Equal(got, want) {
		f.t.Fatalf("integration calls = %q, want %q", got, want)
	}
	if err := os.Remove(path); err != nil {
		f.t.Fatal(err)
	}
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
	wantCalls := []string{
		"test -trimpath -list ^Test ./integration",
		"test -trimpath -count=1 -timeout 20m -run ^(TestOne|TestFive)$ ./integration",
		"test -trimpath -count=1 -timeout 20m -run ^(TestTwo)$ ./integration",
		"test -trimpath -count=1 -timeout 20m -run ^(TestThree)$ ./integration",
		"test -trimpath -count=1 -timeout 20m -run ^(TestFour)$ ./integration",
	}

	output := f.command(f.root, "scripts/check.sh")
	f.assertIntegrationCalls(wantCalls...)
	for shard := 1; shard <= 4; shard++ {
		if want := "integration shard " + strconv.Itoa(shard) + " of 4: ok"; !strings.Contains(output, want) {
			t.Errorf("the check did not say %q:\n%s", want, output)
		}
	}
	if output := f.command(f.root, "scripts/check.sh", "--unless-passed"); !strings.Contains(output, "passed the full check") {
		t.Fatalf("the successful sharded check did not establish a pass:\n%s", output)
	}

	f.write(filepath.Join(f.tools, "failing"), "TestTwo", 0o644)
	output, err := f.try(f.root, "scripts/check.sh")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("check with a failing shard: want exit code 1, got %v\n%s", err, output)
	}
	f.assertIntegrationCalls(wantCalls...)
	for _, want := range []string{
		"integration shard 2 of 4 FAILED:\nshard log: test -trimpath -count=1 -timeout 20m -run ^(TestTwo)$ ./integration",
		"integration shard 1 of 4: ok",
		"integration shard 3 of 4: ok",
		"integration shard 4 of 4: ok",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("the output lacks %q:\n%s", want, output)
		}
	}
	if strings.Count(output, " FAILED:") != 1 {
		t.Errorf("the check did not report exactly one failed shard:\n%s", output)
	}
	// The failed check took back the earlier pass.
	if err := os.Remove(filepath.Join(f.tools, "failing")); err != nil {
		t.Fatal(err)
	}
	if output := f.command(f.root, "scripts/check.sh", "--unless-passed"); strings.Contains(output, "passed the full check") {
		t.Fatalf("a failed sharded check left the earlier pass in place:\n%s", output)
	}
	f.assertIntegrationCalls(wantCalls...)
}

func TestIntegrationCheckRunsInOneProcess(t *testing.T) {
	f := newCheckFixture(t)
	f.integrationShards = "1"
	f.write(filepath.Join(f.tools, "tests"), "TestOne\nTestTwo\n", 0o644)

	f.command(f.root, "scripts/check.sh")
	f.assertIntegrationCalls("test -trimpath -count=1 -timeout 20m ./integration")
}

// An interrupted check ends its shards instead of leaving them running.
func TestInterruptedCheckEndsItsShards(t *testing.T) {
	f := newCheckFixture(t)
	f.write(filepath.Join(f.tools, "tests"), "TestOne\nTestTwo\nTestThree\nTestFour\n", 0o644)
	gate := filepath.Join(f.tools, "hang")
	f.write(gate, "", 0o644)
	// Release the fake children on all failure paths without signaling
	// a recorded PID that may already belong to an unrelated process.
	defer os.Remove(gate)

	command := f.newCommand(f.root, "scripts/check.sh")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if command.ProcessState == nil {
			_ = os.Remove(gate)
			_ = command.Process.Signal(syscall.SIGTERM)
			_ = command.Wait()
		}
	}()
	const wantShards = 4
	pidFile := filepath.Join(f.tools, "shard-pids")
	deadline := time.Now().Add(30 * time.Second)
	for {
		data, _ := os.ReadFile(pidFile)
		pids := strings.Fields(string(data))
		if len(pids) >= 2*wantShards {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d of %d shards started", len(pids)/2, wantShards)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// A broken process-group shutdown must not strand the parent in Wait.
	watchdog := time.AfterFunc(10*time.Second, func() { _ = os.Remove(gate) })
	defer watchdog.Stop()
	if err := command.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := command.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 143 {
		t.Errorf("interrupted check: want exit code 143, got %v", err)
	}
	if !watchdog.Stop() {
		t.Fatal("shards did not terminate while the child gate was held")
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pids := strings.Fields(string(data))
	if len(pids) != 2*wantShards {
		t.Errorf("want %d shard and child PID pairs, got %q", wantShards, data)
	}
	for _, field := range pids {
		pid, err := strconv.Atoi(field)
		if err != nil || pid <= 0 {
			t.Errorf("invalid shard or child PID %q", field)
			continue
		}
		ended := false
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end) && !ended; time.Sleep(20 * time.Millisecond) {
			ended = errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
		}
		if !ended {
			t.Errorf("shard process %d kept running after the check was terminated", pid)
		}
	}
}
