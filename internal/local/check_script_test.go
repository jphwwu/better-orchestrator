package local

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// checkFixture is a repository with the check script, the push hook and a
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
	for _, path := range []string{"scripts/check.sh", ".githooks/pre-push"} {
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
	*) echo ;;
	esac ;;
test) case " $* " in *" -list "*) exit 0 ;; esac
	echo run >> "`+f.tools+`/runs"; [ ! -e "`+f.tools+`/fail" ] ;;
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
		"GIT_AUTHOR_NAME=F", "GIT_AUTHOR_EMAIL=f@x", "GIT_COMMITTER_NAME=F", "GIT_COMMITTER_EMAIL=f@x")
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
