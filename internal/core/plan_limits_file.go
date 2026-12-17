package core

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// PlanLimitsFileName is the file in the state root where every service of the
// root writes the plan limits and Copilot quota it reads, so the shared
// service and every session service show the same values (account_quotas).
const PlanLimitsFileName = "plan-limits.json"

const (
	planLimitsFileVersion = 1
	planLimitsFileMaxSize = 256 << 10
	// planLimitsLockWait bounds how long a write waits for another service
	// of the root; the value it would have written is lost then, and the
	// next read writes a newer one.
	planLimitsLockWait = 2 * time.Second
)

// storedWindow is one limit window. Codex windows share the read time of their
// snapshot; Claude windows carry their own.
type storedWindow struct {
	UsedPercent     *float64  `json:"used_percent,omitempty"`
	DurationMinutes int64     `json:"duration_minutes,omitempty"`
	ResetsAt        time.Time `json:"resets_at,omitzero"`
	// Status is the state Claude Code reports for the window.
	Status string    `json:"status,omitempty"`
	ReadAt time.Time `json:"read_at,omitzero"`
	// UtilizationExpiresAt is when the last usage reading of a Claude window
	// stops counting (ClaudePlanLimitWindow.UtilizationExpiresAt).
	UtilizationExpiresAt time.Time `json:"utilization_expires_at,omitzero"`
}

// storedCodex is one snapshot of the Codex account. A newer snapshot replaces
// an older one as a whole: a window Codex removed must not survive in it.
type storedCodex struct {
	ReadAt    time.Time     `json:"read_at"`
	PlanType  string        `json:"plan_type,omitempty"`
	Primary   *storedWindow `json:"primary,omitempty"`
	Secondary *storedWindow `json:"secondary,omitempty"`
}

// storedCopilot is the quota snapshot the Copilot CLI reported. It never holds
// the login name: nothing reads it.
type storedCopilot struct {
	ReadAt           time.Time `json:"read_at"`
	SnapshotKey      string    `json:"snapshot_key"`
	Unit             string    `json:"unit"`
	Unlimited        bool      `json:"unlimited,omitempty"`
	Entitled         float64   `json:"entitled"`
	Used             float64   `json:"used"`
	Remaining        float64   `json:"remaining"`
	RemainingPercent float64   `json:"remaining_percent"`
	ResetsAt         time.Time `json:"resets_at,omitzero"`
	// TokenBasedBilling is what the snapshot says about its billing.
	TokenBasedBilling *bool `json:"token_based_billing,omitempty"`
}

// planLimitsDocument is the content of plan-limits.json. Keys of a newer build
// that this build does not know stay in extra and are written back.
type planLimitsDocument struct {
	Codex   *storedCodex
	Claude  map[string]storedWindow
	Copilot *storedCopilot
	// CodexAccount is what a short App Server read gave besides the windows
	// (account_quotas_reads.go); OpenCodeGo and OpenRouter what their
	// endpoints answered.
	CodexAccount *storedCodexAccount
	OpenCodeGo   *storedOpenCodeGo
	OpenRouter   *storedOpenRouter
	// Reads holds, by source, the last attempt of a read that starts a
	// process or asks a provider, so every service of the root waits five
	// minutes after it.
	Reads map[string]storedRead
	// ClaudeStatuslineAt is when the statusline reporter last wrote.
	ClaudeStatuslineAt time.Time
	extra              map[string]json.RawMessage
	// notes say what a read ignored.
	notes []string
}

func (d planLimitsDocument) MarshalJSON() ([]byte, error) {
	out := map[string]any{"version": planLimitsFileVersion}
	for key, value := range d.extra {
		out[key] = value
	}
	if d.Codex != nil {
		out["codex"] = d.Codex
	}
	if len(d.Claude) > 0 {
		out["claude"] = d.Claude
	}
	if d.Copilot != nil {
		out["copilot"] = d.Copilot
	}
	if d.CodexAccount != nil {
		out["codex_account"] = d.CodexAccount
	}
	if d.OpenCodeGo != nil {
		out["opencode_go"] = d.OpenCodeGo
	}
	if d.OpenRouter != nil {
		out["openrouter"] = d.OpenRouter
	}
	if len(d.Reads) > 0 {
		out["reads"] = d.Reads
	}
	if !d.ClaudeStatuslineAt.IsZero() {
		out["claude_statusline_written_at"] = d.ClaudeStatuslineAt
	}

	return json.Marshal(out)
}

// parsePlanLimits reads a file's content. A file that is not JSON gives an
// empty document and a note; so does an entry that does not fit its shape.
// Fields this build does not know are ignored, so a file of an older or a
// newer build reads.
func parsePlanLimits(content []byte) planLimitsDocument {
	var doc planLimitsDocument
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(content, &raw); err != nil {
		doc.notes = append(doc.notes, PlanLimitsFileName+" is broken and was ignored: "+err.Error())
		return doc
	}

	var version int
	if json.Unmarshal(raw["version"], &version) == nil && version > planLimitsFileVersion {
		doc.notes = append(doc.notes, fmt.Sprintf("%s was written by a newer build (version %d); the fields this build knows are read", PlanLimitsFileName, version))
	}
	decode := func(key string, into any) {
		if raw[key] == nil {
			return
		}
		if err := json.Unmarshal(raw[key], into); err != nil {
			doc.notes = append(doc.notes, fmt.Sprintf("the %s entry of %s is broken and was ignored", key, PlanLimitsFileName))
		}
	}
	var codexSnapshot *storedCodex
	decode("codex", &codexSnapshot)
	doc.Codex = codexSnapshot
	decode("claude", &doc.Claude)
	var copilotSnapshot *storedCopilot
	decode("copilot", &copilotSnapshot)
	doc.Copilot = copilotSnapshot
	var codexAccount *storedCodexAccount
	decode("codex_account", &codexAccount)
	doc.CodexAccount = codexAccount
	var openCodeGo *storedOpenCodeGo
	decode("opencode_go", &openCodeGo)
	doc.OpenCodeGo = openCodeGo
	var openRouter *storedOpenRouter
	decode("openrouter", &openRouter)
	doc.OpenRouter = openRouter
	decode("reads", &doc.Reads)
	decode("claude_statusline_written_at", &doc.ClaudeStatuslineAt)

	for key, value := range raw {
		switch key {
		case "version", "codex", "claude", "copilot", "codex_account", "opencode_go", "openrouter", "reads", "claude_statusline_written_at":
		default:
			if doc.extra == nil {
				doc.extra = map[string]json.RawMessage{}
			}
			doc.extra[key] = value
		}
	}

	return doc
}

// mergeCodex keeps the snapshot with the later read time.
func (d *planLimitsDocument) mergeCodex(snapshot *storedCodex) {
	d.Codex = laterSnapshot(d.Codex, snapshot)
}

// mergeClaude keeps, per window, the one with the later read time.
func (d *planLimitsDocument) mergeClaude(windows map[string]storedWindow) {
	for kind, window := range windows {
		if window.ReadAt.IsZero() {
			continue
		}
		if current, found := d.Claude[kind]; found && window.ReadAt.Before(current.ReadAt) {
			continue
		}
		if d.Claude == nil {
			d.Claude = map[string]storedWindow{}
		}
		d.Claude[kind] = window
	}
}

// mergeCopilot keeps the snapshot with the later read time.
func (d *planLimitsDocument) mergeCopilot(snapshot *storedCopilot) {
	d.Copilot = laterSnapshot(d.Copilot, snapshot)
}

// laterSnapshot returns the snapshot with the later read time. One without a
// read time never replaces current; of two read at the same time, snapshot
// wins.
func laterSnapshot[S any, P interface {
	*S
	readAt() time.Time
}](current, snapshot P) P {
	if snapshot == nil || snapshot.readAt().IsZero() {
		return current
	}
	if current == nil || !snapshot.readAt().Before(current.readAt()) {
		return snapshot
	}
	return current
}

func (s *storedCodex) readAt() time.Time { return s.ReadAt }

func (s *storedCopilot) readAt() time.Time { return s.ReadAt }

// mergeRead keeps, per source, the later attempt.
func (d *planLimitsDocument) mergeRead(name string, read storedRead) {
	if read.AttemptedAt.IsZero() {
		return
	}
	if current, found := d.Reads[name]; found && read.AttemptedAt.Before(current.AttemptedAt) {
		return
	}
	if d.Reads == nil {
		d.Reads = map[string]storedRead{}
	}
	d.Reads[name] = read
}

// merge folds other into d, newest read first.
func (d *planLimitsDocument) merge(other planLimitsDocument) {
	d.mergeCodex(other.Codex)
	d.mergeClaude(other.Claude)
	d.mergeCopilot(other.Copilot)
	d.CodexAccount = laterSnapshot(d.CodexAccount, other.CodexAccount)
	d.OpenCodeGo = laterSnapshot(d.OpenCodeGo, other.OpenCodeGo)
	d.OpenRouter = laterSnapshot(d.OpenRouter, other.OpenRouter)
	for name, read := range other.Reads {
		d.mergeRead(name, read)
	}
	if other.ClaudeStatuslineAt.After(d.ClaudeStatuslineAt) {
		d.ClaudeStatuslineAt = other.ClaudeStatuslineAt
	}
}

// planLimitsFile is plan-limits.json. Reads need no lock because a write
// replaces the file atomically; writes of the services of one root take a
// lock file, so none loses the value another just wrote.
type planLimitsFile struct {
	path string
	mu   sync.Mutex
	// memory holds the document of a service without a file (path empty).
	memory []byte
}

func (f *planLimitsFile) read() planLimitsDocument {
	if f.path == "" {
		f.mu.Lock()
		content := f.memory
		f.mu.Unlock()
		if content == nil {
			return planLimitsDocument{}
		}
		return parsePlanLimits(content)
	}

	return f.readFile()
}

func (f *planLimitsFile) readFile() planLimitsDocument {
	content, err := readPrivateFile(f.path, planLimitsFileMaxSize)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return planLimitsDocument{}
	case err != nil:
		return planLimitsDocument{notes: []string{fmt.Sprintf("%s could not be read and was ignored: %v", PlanLimitsFileName, err)}}
	}

	return parsePlanLimits(content)
}

// update reads the file, lets apply merge into it and writes it back. It
// never fails its caller: a value that cannot be written is logged, and the
// next read replaces it.
func (f *planLimitsFile) update(apply func(*planLimitsDocument)) {
	err := f.updateIf(func(doc *planLimitsDocument) bool {
		apply(doc)
		return true
	})
	if err != nil {
		log.Printf("%s not written: %v", PlanLimitsFileName, err)
	}
}

// updateIf is update for a caller that decides under the lock whether to
// write, and handles the error itself.
func (f *planLimitsFile) updateIf(apply func(*planLimitsDocument) bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.path == "" {
		doc := planLimitsDocument{}
		if f.memory != nil {
			doc = parsePlanLimits(f.memory)
		}
		if !apply(&doc) {
			return nil
		}
		content, err := json.Marshal(doc)
		if err == nil {
			f.memory = content
		}
		return err
	}

	unlock, err := lockPlanLimits(f.path + ".lock")
	if err != nil {
		return err
	}
	defer unlock()

	// A broken file is replaced: its content was ignored anyway.
	doc := f.readFile()
	if !apply(&doc) {
		return nil
	}
	return writePrivateFileAtomically(f.path, doc)
}

func lockPlanLimits(path string) (func(), error) {
	return lockFileWithin(path, planLimitsLockWait)
}

// lockFileWithin takes the exclusive lock of path, waiting at most wait.
func lockFileWithin(path string, wait time.Duration) (func(), error) {
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}

	deadline := time.Now().Add(wait)
	for {
		err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return func() { _ = unix.Close(fd) }, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) || time.Now().After(deadline) {
			_ = unix.Close(fd)
			return nil, fmt.Errorf("lock: %w", err)
		}

		time.Sleep(5 * time.Millisecond)
	}
}

func writePrivateFileAtomically(path string, value any) error {
	content, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}

	temporary := fmt.Sprintf("%s.%s.tmp", path, rand.Text())
	file, err := os.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = file.Write(append(content, '\n'))
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err == nil {
		err = os.Rename(temporary, path)
	}
	if err != nil {
		_ = os.Remove(temporary)
	}

	return err
}

// readPrivateFile reads a regular file that the service user owns and nobody
// else can write, at most limit bytes, without following a symbolic link.
func readPrivateFile(path string, limit int64) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, fs.ErrNotExist
		}
		return nil, err
	}

	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, errors.New("not a regular file with mode 0600 owned by the service user")
	}

	content, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(content)) > limit {
		return nil, errors.New("file too large")
	}

	return content, nil
}

// currentTime is the service's clock; a Service built without one (a test
// fixture) uses the system clock.
func (s *Service) currentTime() time.Time {
	if s.now == nil {
		return time.Now()
	}

	return s.now()
}

// persistPlanLimits merges a read into the shared file, or into the memory of
// a service without one.
func (s *Service) persistPlanLimits(apply func(*planLimitsDocument)) {
	s.planLimitsStore().update(apply)
}

// planLimitsStore is the shared file, or the memory of a service without one.
// SetPlanLimitsFile runs before the service serves, so neither changes later.
func (s *Service) planLimitsStore() *planLimitsFile {
	if s.planLimitsFile == nil {
		s.memoryPlanLimitsOnce.Do(func() {
			if s.memoryPlanLimits == nil {
				s.memoryPlanLimits = &planLimitsFile{}
			}
		})
		return s.memoryPlanLimits
	}
	return s.planLimitsFile
}

// SetPlanLimitsFile turns on the file that the services of a state root share.
// Without it a service keeps what it reads in memory only.
func (s *Service) SetPlanLimitsFile(path string) {
	s.planLimitsFile = &planLimitsFile{path: filepath.Clean(path)}
}
