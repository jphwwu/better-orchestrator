//go:build darwin

package opencode

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// recordFixture is a Session whose ACP process is a scripted OpenCode. The
// script answers `session export` with the JSON in EXPORT and writes the
// arguments and a sample of the environment it got to LOG.
type recordFixture struct {
	session *Session
	log     string
	out     string
}

func newRecordFixture(t *testing.T, script string, env ...string) *recordFixture {
	t.Helper()
	directory := t.TempDir()
	binary := filepath.Join(directory, "opencode")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\ncase \"$*\" in acp) cat >/dev/null; exit 0;; esac\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(directory, "log")
	process := exec.CommandContext(t.Context(), sandboxExecutable, "-p", "(version 1)(allow default)", binary, "acp")
	process.Dir = directory
	process.Env = append(os.Environ(), "LOG="+log, "XDG_DATA_HOME="+filepath.Join(directory, "data"))
	process.Env = append(process.Env, env...)
	session, err := startProcess(t.Context(), process, directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	session.sessionID = "ses_probe"
	return &recordFixture{session: session, log: log, out: filepath.Join(t.TempDir(), "records")}
}

func (f *recordFixture) logged(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(f.log)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

const exportScript = `printf '%s\n' "$*" > "$LOG"
printf '%s\n' "$PROBE_VALUE" >> "$LOG"
printf '{"info":{"id":"ses_probe"},"messages":[{"finish":"error","error":{"status":500}}]}'
`

// The export is the sanitized session of the worker's own OpenCode, read
// by a standalone server in the worker's sandbox and environment.
func TestKeepRecordSavesTheSanitizedExportInTheWorkersEnvironment(t *testing.T) {
	f := newRecordFixture(t, exportScript, "PROBE_VALUE=from-the-workers-environment")

	record, err := f.session.KeepRecord(t.Context(), f.out, "request-1.json")
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(f.out, "request-1.json")
	if record.Kind != "export" || record.Path != path {
		t.Fatalf("record = %+v, want an export at %s", record, path)
	}
	content, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(content), `"finish":"error"`) {
		t.Fatalf("export = %q, %v", content, err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("export mode = %v", info.Mode().Perm())
	}
	if logged := f.logged(t); logged != "--standalone session export --sanitize ses_probe\nfrom-the-workers-environment\n" {
		t.Fatalf("OpenCode ran as %q", logged)
	}
	if want := filepath.Join(filepath.Dir(f.log), "data", "opencode", "log"); record.LogDirectory != want {
		t.Fatalf("log directory = %q, want %q", record.LogDirectory, want)
	}
	entries, _ := os.ReadDir(f.out)
	if len(entries) != 1 {
		t.Fatalf("the export directory holds %v", entries)
	}
}

// An export that runs into its timeout is a failed export: no file stays,
// and the process does not outlive the wait.
func TestKeepRecordCountsATimeoutAsAFailedExport(t *testing.T) {
	previous := exportTimeout
	exportTimeout = 300 * time.Millisecond
	t.Cleanup(func() { exportTimeout = previous })
	f := newRecordFixture(t, "sleep 30\n")

	started := time.Now()
	record, err := f.session.KeepRecord(t.Context(), f.out, "request-1.json")

	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("export of a hanging OpenCode = %v", err)
	}
	if time.Since(started) > 5*time.Second {
		t.Fatalf("the failed export took %v", time.Since(started))
	}
	if record.Kind != "export" || record.Path != "" {
		t.Fatalf("record = %+v", record)
	}
	if entries, _ := os.ReadDir(f.out); len(entries) != 0 {
		t.Fatalf("a failed export left %v", entries)
	}
}

// An OpenCode without `session export` fails the export with a reason and
// no file.
func TestKeepRecordSaysWhyOpenCodeCannotExport(t *testing.T) {
	f := newRecordFixture(t, "echo 'unknown command: session' >&2\nexit 2\n")

	_, err := f.session.KeepRecord(t.Context(), f.out, "request-1.json")

	if err == nil || !strings.Contains(err.Error(), "unknown command: session") {
		t.Fatalf("export without the command = %v", err)
	}
	if entries, _ := os.ReadDir(f.out); len(entries) != 0 {
		t.Fatalf("a failed export left %v", entries)
	}
}

// A secret the worker's environment holds never reaches the file, also when
// a provider's error text echoes it.
func TestKeepRecordRedactsTheWorkersEnvironmentSecrets(t *testing.T) {
	const secret = "sentinel-provider-key-8841"
	f := newRecordFixture(t, `printf '{"messages":[{"error":{"message":"bad key %s"}}]}' "$PROVIDER_API_KEY"`+"\n",
		"PROVIDER_API_KEY="+secret)

	record, err := f.session.KeepRecord(t.Context(), f.out, "request-1.json")
	if err != nil {
		t.Fatal(err)
	}

	content, _ := os.ReadFile(record.Path)
	if strings.Contains(string(content), secret) || !strings.Contains(string(content), "[redacted]") {
		t.Fatalf("export = %s", content)
	}
}

// The values of a writer's env file of at least 8 characters never reach
// the file either.
func TestKeepRecordRedactsTheEnvFileValues(t *testing.T) {
	const secret = "env-file-database-password"
	t.Setenv("HOME", t.TempDir())
	envFile, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	envFile = filepath.Join(envFile, "db.env")
	if err := os.WriteFile(envFile, []byte("DB_PASSWORD="+secret+"\nDB_PORT=5432\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newRecordFixture(t, `printf '{"messages":[{"parts":[{"text":"password %s port 5432"}]}]}' "$ECHOED"`+"\n",
		"ECHOED="+secret)
	f.session.hostDirs.EnvFile = envFile

	record, err := f.session.KeepRecord(t.Context(), f.out, "request-1.json")
	if err != nil {
		t.Fatal(err)
	}

	content, _ := os.ReadFile(record.Path)
	if strings.Contains(string(content), secret) || !strings.Contains(string(content), "password [redacted] port 5432") {
		t.Fatalf("export = %s", content)
	}
}
