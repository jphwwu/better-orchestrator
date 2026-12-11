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
	extra   map[string]json.RawMessage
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

	for key, value := range raw {
		switch key {
		case "version", "codex", "claude", "copilot":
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

// merge folds other into d, newest read first.
func (d *planLimitsDocument) merge(other planLimitsDocument) {
	d.mergeCodex(other.Codex)
	d.mergeClaude(other.Claude)
	d.mergeCopilot(other.Copilot)
}

// planLimitsFile is plan-limits.json. Reads need no lock because a write
// replaces the file atomically; writes of the services of one root take a
// lock file, so none loses the value another just wrote.
type planLimitsFile struct {
	path string
	mu   sync.Mutex
}

func (f *planLimitsFile) read() planLimitsDocument {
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
	f.mu.Lock()
	defer f.mu.Unlock()

	unlock, err := lockPlanLimits(f.path + ".lock")
	if err != nil {
		log.Printf("%s not written: %v", PlanLimitsFileName, err)
		return
	}
	defer unlock()

	// A broken file is replaced: its content was ignored anyway.
	doc := f.read()
	apply(&doc)
	if err := writePrivateFileAtomically(f.path, doc); err != nil {
		log.Printf("%s not written: %v", PlanLimitsFileName, err)
	}
}

func lockPlanLimits(path string) (func(), error) {
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}

	deadline := time.Now().Add(planLimitsLockWait)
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

// persistPlanLimits merges a read into the shared file, when the service has one.
func (s *Service) persistPlanLimits(apply func(*planLimitsDocument)) {
	if s.planLimitsFile != nil {
		s.planLimitsFile.update(apply)
	}
}

// SetPlanLimitsFile turns on the file that the services of a state root share.
// Without it a service keeps what it reads in memory only.
func (s *Service) SetPlanLimitsFile(path string) {
	s.planLimitsFile = &planLimitsFile{path: filepath.Clean(path)}
}
