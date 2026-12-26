package local

import (
	"errors"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSocketRegistrationRequiresProvenIdleOwnership(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "bo-socket-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	lock, err := acquireServiceLock(dir, unix.O_CREAT)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if other, err := acquireServiceLock(dir, 0); !errors.Is(err, unix.EWOULDBLOCK) {
		if other != nil {
			other.Close()
		}
		t.Fatalf("concurrent lock = %v", err)
	}

	original, err := registerSocket(dir, coordinator)
	if err != nil {
		t.Fatal(err)
	}
	defer original.listener.Close()
	info, err := os.Lstat(original.path)
	if err != nil {
		t.Fatal(err)
	}
	// The receipt names an earlier process with the current PID. The live
	// listener still protects the socket even when that earlier process ended.
	previous := original.owner
	previous.Process.Started++
	if err := saveSocketOwner(original.file, previous); err != nil {
		t.Fatal(err)
	}
	if _, err := registerSocket(dir, coordinator); err == nil || !strings.Contains(err.Error(), "accepts connections") {
		t.Fatalf("registered a live socket: %v", err)
	}
	if current, err := os.Lstat(original.path); err != nil || !os.SameFile(info, current) {
		t.Fatalf("live socket changed: %v", err)
	}
	if err := original.listener.Close(); err != nil {
		t.Fatal(err)
	}

	// Interrupt cleanup after unlinking, but before retiring its receipt.
	if err := removeRegisteredSocket(original.path, previous, true); err != nil {
		t.Fatal(err)
	}
	replacement, err := registerSocket(dir, coordinator)
	if err != nil {
		t.Fatal(err)
	}
	replacement.close()
	for _, path := range []string{replacement.path, replacement.file} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s survived a confirmed shutdown: %v", path, err)
		}
	}
}

func TestSocketRegistrationPreservesAnUnregisteredStaleSocket(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "bo-socket-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	listener, err := listen(dir, coordinator)
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	path := socketPath(dir, coordinator)
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registerSocket(dir, coordinator); err == nil || !strings.Contains(err.Error(), "inspect") {
		t.Fatalf("unregistered socket was accepted: %v", err)
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("unregistered socket changed: %v", err)
	}
}
