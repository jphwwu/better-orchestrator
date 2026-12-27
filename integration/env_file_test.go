package integration

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

const databaseSecret = "database-secret-4711"

// writeDatabaseEnvFile writes an env file outside the service's home and
// state and returns its path.
func writeDatabaseEnvFile(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "db.env")
	if err := os.WriteFile(path, []byte("# test database\nDB_USER=tester\nDB_PASSWORD="+databaseSecret+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// requireNoDatabaseSecret checks every file of the service's state, the
// records, steps, replies and service.log included.
func requireNoDatabaseSecret(t *testing.T, stateDir string) {
	t.Helper()
	err := filepath.WalkDir(stateDir, func(path string, entry fs.DirEntry, err error) error {
		// The service removes a reviewer's worktree after its review, which
		// can overlap the walk: what is gone holds no value any more.
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || !entry.Type().IsRegular() || strings.Contains(path, string(filepath.Separator)+"worktrees"+string(filepath.Separator)) {
			return err
		}
		data, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(data), databaseSecret) {
			t.Errorf("%s carries the env file's value", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A Codex writer with an env file and a localhost port: its own command
// reaches neither the database nor the variables, the check reaches both,
// a failed database test goes back to the writer with the open port named,
// and the review after the passing check names the check. The value never
// lands in the service's state.
func TestCLICodexWriterCheckReachesTheTestDatabaseItsOwnCommandsDoNot(t *testing.T) {
	port, accepted := countingListener(t)
	envFile := writeDatabaseEnvFile(t)
	probe := fmt.Sprintf("/usr/bin/nc -z -G 2 -w 2 127.0.0.1 %d >/dev/null 2>&1 && r=reached || r=unreachable; echo \"$r db=${DB_PASSWORD:-none}\"", port)
	check := fmt.Sprintf("echo \"password $DB_PASSWORD\"; /usr/bin/nc -z -G 2 -w 2 127.0.0.1 %d && grep -qx 42 shared.txt", port)

	var calls atomic.Int32
	steps := []checkStep{
		{"Implement the answer", probe, ""},
		{"unreachable db=none", "", "Implemented."},
		{"no network but TCP to localhost on port " + strconv.Itoa(port), "printf '42\\n' > shared.txt", ""},
		{"step-3", "", "Fixed."},
		{"check passed on the reviewed revision", "cat unstaged.patch", ""},
		{"+42", "", `{"verdict":"clean"}`},
	}
	h := newHarness(t, checkProvider(t, steps, &calls, check))
	commitInitialFile(h)
	h = inCodexThread(h, deliveryOwnerSession)

	writer := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Implement the answer",
		"--check", check, "--env-file", envFile, "--allow-localhost", strconv.Itoa(port),
		"--reviewer-runtime", "codex", "--correction-rounds", "1")
	original := cliJSON[checkedRequest](h, "wait", writer.RequestID)
	if original.Check == nil || original.Check.Status != "failed" || original.Review != nil || original.Correction == nil {
		t.Fatalf("first request: check %+v, review %+v, correction %+v", original.Check, original.Review, original.Correction)
	}
	if output := original.Check.Commands[0].Output; !strings.Contains(output, "password [masked]") {
		t.Fatalf("the failed check's output does not show the masked value:\n%s", output)
	}

	fix := cliJSON[checkedRequest](h, "wait", original.Correction.Rounds[1].WriterRequestID)
	if fix.Check == nil || fix.Check.Status != "passed" || fix.Review == nil {
		t.Fatalf("correction: check %+v, review %+v", fix.Check, fix.Review)
	}
	final := cliJSON[checkedRequest](h, "wait", fix.Review.ReviewerRequestID)
	if final.Review == nil || final.Review.Status != "clean" || calls.Load() != int32(len(steps)) {
		t.Fatalf("final review %+v after %d provider turns", final.Review, calls.Load())
	}
	if got := accepted.Load(); got != 2 {
		t.Errorf("the database saw %d connections, want 2 from the two checks", got)
	}
	requireNoDatabaseSecret(t, h.stateDir)
}

// The start refuses an env file the worker could change or that holds
// credentials, a read-only worker with the options and a port out of range,
// naming the rule; nothing starts.
func TestCLIStartRefusesUnsafeEnvFilesAndPorts(t *testing.T) {
	h := newHarness(t, checkProvider(t, nil, new(atomic.Int32)))
	commitInitialFile(h)
	zshrc := filepath.Join(h.home(), ".zshrc")
	if err := os.WriteFile(zshrc, []byte("DB_USER=tester\n"), 0600); err != nil {
		t.Fatal(err)
	}
	envFile := writeDatabaseEnvFile(t)

	for name, test := range map[string]struct {
		args []string
		want string
	}{
		"dot entry":     {[]string{"--role", "writing", "--env-file", zshrc}, "dot entry ~/.zshrc"},
		"state":         {[]string{"--role", "writing", "--env-file", filepath.Join(h.stateDir, "service.log")}, "state directory"},
		"read-only":     {[]string{"--env-file", envFile}, "apply only to writing workers"},
		"port too high": {[]string{"--role", "writing", "--allow-localhost", "65536"}, "1 to 65535"},
	} {
		args := append([]string{"start", "--repo", h.repo, "--task", "Use the database", "--preview"}, test.args...)
		output, err := h.command(args...).CombinedOutput()
		if err == nil || !strings.Contains(string(output), test.want) {
			t.Errorf("%s: err %v, output %q, want %q", name, err, output, test.want)
		}
	}
}
