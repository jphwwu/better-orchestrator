package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/redact"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// exportTimeout bounds one `opencode session export`. A timeout counts as a
// failed export, so a cancel never waits longer for it.
var exportTimeout = 10 * time.Second

// maxExportBytes bounds what one export may hold in memory and on disk.
const maxExportBytes = 64 << 20

// loopbackOnly lets the standalone server of an export talk to itself and
// nothing else: the export needs no network.
const loopbackOnly = `(deny network*)
(allow network* (local ip "localhost:*"))
(allow network* (remote ip "localhost:*"))
`

// KeepRecord saves the session's own record before its process or private
// profile goes: `opencode session export --standalone --sanitize ID`, run
// in the worker's sandbox and environment, so it reads the database the
// worker used without opening a connection to OpenCode's background service.
// --sanitize redacts the transcript text, tool input and output and the
// directories; message and part IDs, roles, timestamps, finish and error
// fields and tool status stay. Filter errors and omit raw headers and bodies
// while keeping HTTP status. The database itself, which also holds the worker's
// imported logins, is never copied.
func (s *Session) KeepRecord(ctx context.Context, directory, name string) (worker.RuntimeRecord, error) {
	record := worker.RuntimeRecord{Kind: worker.RecordExport, LogDirectory: s.logDirectory(), At: time.Now()}
	if s.sessionID == "" {
		return record, errors.New("OpenCode has no session to export")
	}

	ctx, cancel := context.WithTimeout(ctx, exportTimeout)
	defer cancel()
	command := standaloneCommand(ctx, s.process, "session", "export", "--sanitize", s.sessionID)
	// Args[1] is -p and Args[2] the profile; the export needs no network.
	command.Args[2] += "\n" + loopbackOnly
	var output, failure limitedBuffer
	output.limit, failure.limit = maxExportBytes, 4<<10
	command.Stdout, command.Stderr = &output, &failure
	secrets, err := s.exportSecrets()
	if err != nil {
		return record, err
	}

	err = command.Run()
	switch {
	case ctx.Err() != nil:
		return record, fmt.Errorf("opencode session export timed out after %s", exportTimeout)
	case err != nil && failure.exceeded:
		return record, errors.New("opencode session export failed: diagnostic exceeded the output limit")
	case err != nil:
		return record, fmt.Errorf("opencode session export failed: %s", exportFailure(err, failure.String(), secrets))
	case output.exceeded:
		return record, fmt.Errorf("opencode session export is larger than %d MiB", maxExportBytes>>20)
	}
	data, err := redact.New(secrets).Record(output.Bytes())
	if err != nil {
		return record, errors.New("opencode session export did not return JSON")
	}

	path := filepath.Join(directory, name)
	if err := writePrivateFile(path, data); err != nil {
		return record, fmt.Errorf("save the OpenCode session export: %w", err)
	}

	record.Path = path
	return record, nil
}

// logResumeSent writes the service log line of a resume: the prompt that
// hands the results of commands Better Orchestrator ran to the session after
// OpenCode interrupted its turn. The first event after it follows
// (logFirstEventAfterResume). A stall that comes right after an interrupted
// batch shows in these two lines whether the resume went out and whether
// OpenCode answered it.
func (s *Session) logResumeSent(results int) {
	s.resumeSentAt = time.Now()
	log.Printf("%sOpenCode resume sent after an interrupted turn: %d tool results, session %s", s.logPrefix(), results, s.sessionID)
}

// logFirstEventAfterResume logs the first thing OpenCode sends after a
// resume, once per resume.
func (s *Session) logFirstEventAfterResume(event message) {
	if s.resumeSentAt.IsZero() {
		return
	}
	waited := time.Since(s.resumeSentAt).Round(time.Millisecond)
	s.resumeSentAt = time.Time{}

	what := "response"
	if event.Method != "" {
		what = event.Method
		var update struct {
			Update struct {
				Type string `json:"sessionUpdate"`
			}
		}
		if json.Unmarshal(event.Params, &update) == nil && update.Update.Type != "" {
			what += " " + update.Update.Type
		}
	}
	log.Printf("%sfirst OpenCode event after the resume: %s, after %s", s.logPrefix(), redact.New(s.credentials).Text(what), waited)
}

func (s *Session) logPrefix() string {
	if s.logLabel == "" {
		return ""
	}
	return s.logLabel + ": "
}

// logDirectory is where this worker's OpenCode writes its log.
func (s *Session) logDirectory() string {
	for _, entry := range s.process.Env {
		if data, ok := strings.CutPrefix(entry, "XDG_DATA_HOME="); ok && data != "" {
			return filepath.Join(data, "opencode", "log")
		}
	}
	return ""
}

// exportFailure names the first line of what OpenCode said, without any
// secret, or the exit error.
func exportFailure(err error, stderr string, secrets []string) string {
	filter := redact.New(secrets)
	line, _, _ := strings.Cut(strings.TrimSpace(filter.Text(stderr)), "\n")
	line = providerMessage(line)
	if len(line) > 200 {
		line = line[:200]
	}
	if line == "" {
		return filter.Text(err.Error())
	}
	return line
}

// writePrivateFile writes data to path through a temporary file, so a reader
// never sees half an export.
func writePrivateFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".export-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Chmod(file.Name(), 0o600); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// Host commands can run concurrently. Retain each credential only once
// for the lifetime of the OpenCode session, never in the request record.
func (s *Session) rememberEnvFile(values []string) {
	s.envMu.Lock()
	defer s.envMu.Unlock()
	if s.envValues == nil {
		s.envValues = make(map[string]struct{})
	}
	for _, value := range values {
		s.envValues[value] = struct{}{}
	}
}

func (s *Session) exportSecrets() ([]string, error) {
	if s.hostDirs.EnvFile == "" {
		return s.credentials, nil
	}
	contents, err := sandbox.LoadEnvFile(s.hostDirs.EnvFile, sandbox.EnvFileRules{StateDirectories: s.hostDirs.StateDirectories})
	if err != nil {
		return nil, errors.New("cannot filter the OpenCode export because the env file is unavailable")
	}
	values := contents.Masker().Values()
	s.envMu.Lock()
	defer s.envMu.Unlock()
	for value := range s.envValues {
		values = append(values, value)
	}
	return append(values, s.credentials...), nil
}

// limitedBuffer keeps at most limit bytes and remembers that more came.
type limitedBuffer struct {
	bytes.Buffer
	limit    int
	exceeded bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	written := len(p)
	if room := b.limit - b.Len(); len(p) > room {
		b.exceeded = true
		p = p[:max(room, 0)]
	}
	b.Buffer.Write(p)
	// Report everything as written: the command goes on and the caller
	// reads exceeded.
	return written, nil
}
