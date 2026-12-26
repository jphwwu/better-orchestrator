// Package runtimeowner keeps what the service needs to tell, after it died,
// whether a runtime process of a writing worker can still change the worker's
// worktree. A runtime that starts something writes an attempt record first. The
// record names the attempt, the service that made it and the evidence the
// runtime's processes are found by: the kernel's sandbox marker, and the
// process group of a runtime process outside the sandbox with the time its
// leader started. It stays until the end of every process is confirmed.
//
// After a crash, Settle looks at each record the same way for every runtime and
// answers one of three things (see doc.go): the attempt ended, it is still
// active and Settle ended it, or it is unknown and the worktree stays held.
package runtimeowner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// recordVersion is the layout of Record. A record of another version is
// unknown evidence: it is neither read nor removed.
const recordVersion = 1
const temporaryRecordVersion = 2

// Directory is the directory of a worker's attempt records in a state
// directory.
func Directory(stateDir, workerID string) string {
	return filepath.Join(stateDir, "runtime-owner", workerID)
}

// Process names a process by its number and the time it started. The number
// alone names nobody: the system hands it out again.
type Process struct {
	PID     int   `json:"pid"`
	Started int64 `json:"started"`
}

// Marker names the two directories the kernel tells a worker's sandbox by
// (sandbox.ProcessMarker): a process of the sandbox may write Writable and may
// not write Protected.
//
// Both are canonical paths. WritableID and ProtectedID name the directories
// themselves by device and inode, as Begin found them, so that a directory
// someone put in their place is not taken for them (checkMarker says when a new
// Protected is).
type Marker struct {
	Writable    string `json:"writable"`
	Protected   string `json:"protected"`
	WritableID  string `json:"writable_id"`
	ProtectedID string `json:"protected_id"`
}

// Record is what the service saves about one start attempt of a runtime.
type Record struct {
	Version int    `json:"version"`
	Attempt string `json:"attempt"`
	Runtime string `json:"runtime"`
	// Boot names the boot of the machine that made the record. No process
	// survives another boot.
	Boot string `json:"boot,omitempty"`
	// Service is the service process that made the attempt.
	Service Process `json:"service"`
	// Marker finds the processes of the attempt's sandbox, wherever they are
	// in the process tree. Nil for a runtime without a sandbox.
	Marker *Marker `json:"marker,omitempty"`
	// Group and Started are the process group of a runtime process outside
	// the sandbox, and when its leader started.
	Group   int   `json:"group,omitempty"`
	Started int64 `json:"started,omitempty"`
	// Starting says that the process of Group is about to run and its
	// identity is not saved yet. The gate (Attempt.Start) lets it run only
	// after the record names it.
	Starting bool `json:"starting,omitempty"`
	// Outside says that a command may run outside the sandbox, which no
	// evidence of the record finds after the runtime ended.
	Outside   bool       `json:"outside,omitempty"`
	Temporary *Temporary `json:"temporary,omitempty"`
	Ended     bool       `json:"ended,omitempty"`
}

var (
	// idPattern guards a path: attempt IDs and file names are made of it.
	idPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

	// errReleased answers a write after the attempt's record was removed.
	errReleased = errors.New("the attempt's record was removed")

	// ErrForeignFiles marks the error of Pending for files that are no
	// attempt's: the IDs it returns with it are complete.
	ErrForeignFiles = errors.New("foreign files")

	pathLocks sync.Map
)

// lockPath serializes everything that reads and changes one record in this
// process.
func lockPath(path string) (unlock func()) {
	lock, _ := pathLocks.LoadOrStore(path, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	return lock.(*sync.Mutex).Unlock
}

func recordPath(dir, id string) string { return filepath.Join(dir, id+".json") }

// Attempt is the record of one start attempt that this service made.
type Attempt struct {
	mu       sync.Mutex
	dir      string
	record   Record
	released bool
}

// Begin saves the record of a new attempt before the runtime starts anything
// that can change the worktree. The caller does not start it when Begin fails.
// runtimeName, marker and starting fill what the record names; a nil marker
// has none. starting says that Start launches a process outside the sandbox.
func Begin(dir, runtimeName string, marker *Marker, starting bool) (*Attempt, error) {
	return begin(dir, runtimeName, marker, starting, nil)
}

// BeginWithTemporary also records the identity of the private directory that
// must survive until the processes end and the worker's results are delivered.
func BeginWithTemporary(dir, runtimeName string, marker *Marker, temporary string) (*Attempt, error) {
	original, err := os.Lstat(temporary)
	if err != nil || !original.IsDir() {
		return nil, fmt.Errorf("cannot identify the private runtime directory %s: %v", temporary, err)
	}
	path, err := filepath.EvalSymlinks(temporary)
	if err != nil {
		return nil, err
	}
	if current, err := os.Lstat(path); err != nil || !os.SameFile(original, current) {
		return nil, fmt.Errorf("%s changed while its ownership was recorded", temporary)
	}
	id, err := identify(path)
	if err != nil {
		return nil, err
	}
	return begin(dir, runtimeName, marker, true, &Temporary{Path: path, ID: id})
}

func begin(dir, runtimeName string, marker *Marker, starting bool, temporary *Temporary) (*Attempt, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, fmt.Errorf("name the runtime attempt: %w", err)
	}
	record := Record{
		Version: recordVersion, Attempt: hex.EncodeToString(raw[:]), Runtime: runtimeName,
		Boot: probes.boot(), Starting: starting,
	}
	if marker != nil {
		named := *marker
		var err error
		if named.WritableID, err = identify(named.Writable); err == nil {
			named.ProtectedID, err = identify(named.Protected)
		}
		if err != nil {
			return nil, fmt.Errorf("name the sandbox of the %s attempt before it starts: %w", runtimeName, err)
		}
		record.Marker = &named
	}
	if temporary != nil {
		record.Version, record.Temporary = temporaryRecordVersion, temporary
		if !validTemporary(record) {
			return nil, fmt.Errorf("cannot identify %s as the private directory of %s", temporary.Path, runtimeName)
		}
	}

	record.Service, _ = CurrentProcess()
	if record.Temporary != nil && (record.Service.Started <= 0 || record.Boot == "") {
		return nil, errors.New("cannot establish the service's process identity")
	}
	a := &Attempt{dir: dir, record: record}
	if err := a.save(); err != nil {
		return nil, fmt.Errorf("save the record of the %s attempt before it starts: %w", runtimeName, err)
	}
	return a, nil
}

// Kept reports whether the attempt's record still stands, as one does that a
// start could not show to have run nothing, or that nobody released yet.
func (a *Attempt) Kept() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.released
}

// ID names the attempt.
func (a *Attempt) ID() string { return a.record.Attempt }

// Release removes the record once the end of every process of the attempt is
// confirmed. Later calls of this attempt, a late result of its start among
// them, change nothing. Release reports a record that could not be removed;
// the attempt stays unconfirmed then.
func (a *Attempt) Release() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.released {
		return nil
	}
	return a.removeLocked()
}

// ReleaseIfEnded releases an attempt whose runtime this service ended itself,
// only when the evidence shows that nothing of it runs now: the
// process group has no member and the sandbox has no process, whatever an earlier
// sweep confirmed and spared. It is the removal the session makes after its Close
// (worker.ProcessEvidence.ReleaseOnConfirmedEnd). An attempt that owns a
// temporary directory keeps its retired record for collection. Evidence that is
// missing or unreadable keeps the attempt unsettled for the next check.
func (a *Attempt) ReleaseIfEnded() error {
	a.mu.Lock()
	if a.released {
		a.mu.Unlock()
		return nil
	}
	id := a.record.Attempt
	a.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*endGroupLimit)
	defer cancel()
	if err := settleAs(ctx, a.dir, id, true); err != nil {
		return err
	}
	a.mu.Lock()
	a.released = true
	a.mu.Unlock()
	return nil
}

// SetOutside records that a command may run outside the sandbox, or that none
// does any more. Where saving fails, the record keeps what it said before, so a
// failed "none" stays unsafe, and a failed "may run" is returned to the caller,
// who must not start the command.
func (a *Attempt) SetOutside(outside bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.released {
		return errReleased
	}
	next := a.record
	next.Outside = outside
	if next.Outside == a.record.Outside {
		return nil
	}
	previous := a.record
	a.record = next
	if err := a.saveLocked(); err != nil {
		a.record = previous
		return err
	}
	return nil
}

func (a *Attempt) save() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.saveLocked()
}

// saveLocked replaces the record file atomically: the complete new version is
// flushed before it takes the place of the old one, so a power loss leaves
// either version, with valid contents.
func (a *Attempt) saveLocked() error {
	if a.released {
		return errReleased
	}
	path := recordPath(a.dir, a.record.Attempt)
	defer lockPath(path)()
	return writeRecord(a.dir, a.record)
}

// writeRecord saves a record in dir. It is the one writer; tests use it to
// make the records of earlier services.
func writeRecord(dir string, record Record) error {
	if err := ensureDirectory(dir); err != nil {
		return err
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	path := recordPath(dir, record.Attempt)
	file, err := os.CreateTemp(dir, "."+record.Attempt+".json.tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	return syncDirectory(dir)
}

func syncDirectory(dir string) error {
	handle, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(unix.Fsync(int(handle.Fd())), handle.Close())
}

// ensureDirectory makes dir, closed for others, and checks that it is a real
// directory of this user: a link in its place would send the records
// elsewhere.
func ensureDirectory(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(owner.Uid) != os.Getuid() {
		return fmt.Errorf("%s is not a directory of this user", dir)
	}
	return nil
}

// Pending lists the attempt records of dir, the names Settle takes. A name
// that is no attempt's is reported, so that it cannot go unseen: the files of
// another build are unknown evidence.
func Pending(dir string) (ids []string, err error) {
	if err := checkRecordDirectory(dir); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list the runtime attempt records: %w", err)
	}
	var unknown []string
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if ok && idPattern.MatchString(id) {
			ids = append(ids, id)
			continue
		}
		stage, _, staging := strings.Cut(strings.TrimPrefix(entry.Name(), "."), ".json.tmp-")
		if !strings.HasSuffix(entry.Name(), ".json.tmp") && !(staging && idPattern.MatchString(stage)) {
			unknown = append(unknown, entry.Name())
		}
	}
	if len(unknown) != 0 {
		err = fmt.Errorf("%w: %s holds files that are no runtime attempt records (%s); check what runs in the worker's worktree, then remove them",
			ErrForeignFiles, dir, strings.Join(unknown, ", "))
	}
	return ids, err
}

// readRecord reads one record. A record that is damaged or of another version
// is an error: a process may still run.
func readRecord(dir, id string) (Record, error) {
	if err := checkRecordDirectory(dir); err != nil {
		return Record{}, err
	}
	path := recordPath(dir, id)
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Record{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Record{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > 4096 {
		return Record{}, fmt.Errorf("the runtime attempt record %s is not a small regular file", path)
	}
	if owner, ok := info.Sys().(*syscall.Stat_t); !ok || int(owner.Uid) != os.Getuid() || info.Mode().Perm() != 0o600 || owner.Nlink != 1 {
		return Record{}, fmt.Errorf("the runtime attempt record %s is not a private file of this user", path)
	}
	data := make([]byte, info.Size())
	if _, err := file.ReadAt(data, 0); err != nil && info.Size() != 0 {
		return Record{}, err
	}
	var record Record
	if err := json.Unmarshal(data, &record); err != nil || record.Attempt != id {
		return Record{}, fmt.Errorf("the runtime attempt record %s is damaged; check what runs in the worker's worktree, then remove it", path)
	}
	switch {
	case record.Version == recordVersion && record.Temporary == nil && !record.Ended:
	case record.Version == temporaryRecordVersion && validTemporary(record) &&
		record.Service.PID > 1 && record.Service.Started > 0 && record.Boot != "":
	default:
		return Record{}, fmt.Errorf("the runtime attempt record %s has version %d, which this build does not know; check what runs in the worker's worktree, then remove it", path, record.Version)
	}
	if record.Group < 0 || record.Group == 1 || (record.Group == 0) != (record.Started == 0) {
		return Record{}, fmt.Errorf("the runtime attempt record %s names no process group; check what runs in the worker's worktree, then remove it", path)
	}
	return record, nil
}

func checkRecordDirectory(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if owner, ok := info.Sys().(*syscall.Stat_t); !ok || int(owner.Uid) != os.Getuid() || !info.IsDir() || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is not a private runtime record directory; inspect its owner and permissions", dir)
	}
	if parent := filepath.Dir(dir); filepath.Base(parent) == "runtime-owner" {
		return checkRecordDirectory(parent)
	}
	return nil
}
