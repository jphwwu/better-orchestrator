// Package heavyslots limits how many heavy commands (xcodebuild, simctl,
// check commands) run at once on the whole machine. Every service of one
// state root, the shared one and each session's, opens the same directory:
// a slot is a file there that the running command's service holds with
// flock, so the kernel frees the slots of a service that dies. A command
// the service cannot hold, such as a Codex command inside the Codex
// sandbox, is counted with a marker file instead: it occupies a place but
// never waits.
package heavyslots

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const (
	// MinLimit, MaxLimit and DefaultLimit bound the number of heavy
	// commands that run at once (heavy_command_limit).
	MinLimit     = 1
	MaxLimit     = 8
	DefaultLimit = 2

	// pollInterval is how often the first waiter of a store looks for a
	// free slot. Another service frees its slots without telling this one,
	// so a freed slot is found within this time.
	pollInterval = 200 * time.Millisecond

	storeLock    = "store.lock"
	markerPrefix = "marker-"
	lockSuffix   = ".lock"
)

// ValidLimit reports whether n is an allowed heavy_command_limit.
func ValidLimit(n int) bool { return n >= MinLimit && n <= MaxLimit }

// Wait is what a waiting command shows: its place in this service's queue
// (1 is next), the places in use across all services and the limit.
type Wait struct {
	Position int
	Running  int
	Limit    int
}

// Usage is the places in use across all services of the state root and the
// current limit.
type Usage struct {
	Running int
	Limit   int
}

// Store is one service's handle on the slot directory. Its waiters get
// slots in the order they asked; across services the first waiter that
// finds a free slot wins.
type Store struct {
	dir   string
	limit func() int
	poll  time.Duration

	mu    sync.Mutex
	queue []*waiter
	// changed is closed and replaced whenever the queue or this store's
	// slots change, so waiters look again at once.
	changed chan struct{}
}

// waiter is one Acquire in the queue. It has a field, because pointers to
// zero-size values need not differ.
type waiter struct{ _ byte }

// Open returns the store in dir, created private if missing. limit is read
// at every slot request, so a changed setting applies without a restart;
// a value outside MinLimit to MaxLimit counts as DefaultLimit.
func Open(dir string, limit func() int) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create the heavy-command slots: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("heavy-command slots %s must be a private directory", dir)
	}

	return &Store{dir: dir, limit: limit, poll: pollInterval, changed: make(chan struct{})}, nil
}

// Slot is a place taken in the store. Release frees it; a second call does
// nothing.
type Slot struct {
	file   *os.File
	marker bool
	store  *Store
	once   sync.Once
}

func (slot *Slot) Release() {
	if slot == nil {
		return
	}
	slot.once.Do(func() {
		if slot.marker {
			_ = os.Remove(slot.file.Name())
		}
		_ = slot.file.Close()
		slot.store.notify()
	})
}

// Acquire waits for a free slot and takes it. It reports the wait to
// waiting (which may be nil) each time it changes; a slot that is free at
// once reports nothing. Only the context ends the wait; a canceled wait
// takes no slot and leaves the queue.
func (s *Store) Acquire(ctx context.Context, waiting func(Wait)) (*Slot, error) {
	me := &waiter{}
	s.mu.Lock()
	s.queue = append(s.queue, me)
	s.mu.Unlock()
	defer s.leave(me)

	var last Wait
	for {
		s.mu.Lock()
		position := 1
		for position <= len(s.queue) && s.queue[position-1] != me {
			position++
		}
		changed := s.changed
		s.mu.Unlock()

		var usage Usage
		if position == 1 {
			slot, current, err := s.take()
			if err != nil || slot != nil {
				return slot, err
			}
			usage = current
		} else {
			usage = s.Usage()
		}

		wait := Wait{Position: position, Running: usage.Running, Limit: usage.Limit}
		if waiting != nil && wait != last {
			waiting(wait)
		}
		last = wait

		timer := time.NewTimer(s.poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-changed:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// Count takes a marker place for a command that runs anyway: it never
// waits, and other commands wait for it while it is held.
func (s *Store) Count() (*Slot, error) {
	unlock, err := s.lockStore()
	if err != nil {
		return nil, err
	}
	defer unlock()

	path := filepath.Join(s.dir, markerPrefix+rand.Text()+lockSuffix)
	file, err := openLock(path, unix.O_CREAT|unix.O_EXCL)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		file.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("lock a heavy-command marker: %w", err)
	}
	return &Slot{file: file, marker: true, store: s}, nil
}

// Usage counts the places in use across every service of the state root.
func (s *Store) Usage() Usage {
	unlock, err := s.lockStore()
	if err != nil {
		return Usage{Limit: s.currentLimit()}
	}
	defer unlock()

	return Usage{Running: s.runningLocked(), Limit: s.currentLimit()}
}

func (s *Store) currentLimit() int {
	if s.limit == nil {
		return DefaultLimit
	}
	if n := s.limit(); ValidLimit(n) {
		return n
	}
	return DefaultLimit
}

// take tries to take a slot under the store lock, so no other service
// counts or takes meanwhile. It returns no slot while the places in use
// reach the limit.
func (s *Store) take() (*Slot, Usage, error) {
	unlock, err := s.lockStore()
	if err != nil {
		return nil, Usage{}, err
	}
	defer unlock()

	usage := Usage{Running: s.runningLocked(), Limit: s.currentLimit()}
	if usage.Running >= usage.Limit {
		return nil, usage, nil
	}
	for index := range usage.Limit {
		file, err := openLock(s.slotPath(index), unix.O_CREAT)
		if err != nil {
			return nil, usage, err
		}
		if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err == nil {
			return &Slot{file: file, store: s}, usage, nil
		}
		file.Close()
	}
	// The slots below the limit are held, after the limit was lowered.
	return nil, usage, nil
}

// runningLocked counts the held slots, of every index a former limit may
// have used, and the live markers; it removes markers of services that
// died. The caller holds the store lock.
func (s *Store) runningLocked() int {
	running := 0
	for index := range MaxLimit {
		if held(s.slotPath(index), false) {
			running++
		}
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return running
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, markerPrefix) || !strings.HasSuffix(name, lockSuffix) {
			continue
		}
		if held(filepath.Join(s.dir, name), true) {
			running++
		}
	}
	return running
}

// held reports whether another open file holds path's lock. A free marker
// belongs to a service that died and is removed.
func held(path string, marker bool) bool {
	file, err := openLock(path, 0)
	if err != nil {
		return false
	}
	defer file.Close()
	err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return true
	}
	if err == nil && marker {
		_ = os.Remove(path)
	}
	return false
}

func (s *Store) slotPath(index int) string {
	return filepath.Join(s.dir, fmt.Sprintf("slot-%d%s", index, lockSuffix))
}

// lockStore holds the store lock, which every service takes only for the
// moment of counting or taking.
func (s *Store) lockStore() (func(), error) {
	file, err := openLock(filepath.Join(s.dir, storeLock), unix.O_CREAT)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX); err != nil {
		file.Close()
		return nil, fmt.Errorf("lock the heavy-command slots: %w", err)
	}
	return func() { file.Close() }, nil
}

func openLock(path string, create int) (*os.File, error) {
	fd, err := unix.Open(path, create|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, fmt.Errorf("heavy-command slot %s is not a regular file", path)
	}
	return file, nil
}

func (s *Store) leave(me *waiter) {
	s.mu.Lock()
	for i, queued := range s.queue {
		if queued == me {
			s.queue = append(s.queue[:i:i], s.queue[i+1:]...)
			break
		}
	}
	s.mu.Unlock()
	s.notify()
}

func (s *Store) notify() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.changed)
	s.changed = make(chan struct{})
}
