package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestBrokerChainedStepsWithConcurrentForks(t *testing.T) {
	tree := newTestWorktree(t)
	b := fixtureBroker(tree, new(bytes.Buffer), func(_ string, args []string) *exec.Cmd {
		return exec.CommandContext(t.Context(), "git", args...)
	})
	steps, err := validatedBrokerSteps("git add a.txt && git add a.txt", Scope{Checkout: tree.checkout})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	var noise sync.WaitGroup
	noise.Go(func() {
		for ctx.Err() == nil {
			_ = exec.CommandContext(ctx, "/usr/bin/true").Run()
		}
	})
	defer func() { stop(); noise.Wait() }()
	const lines = 150
	var failed int
	var first error
	started := time.Now()
	for range lines {
		for _, step := range steps {
			if code, err := b.runStep(step); err != nil || code != 0 {
				failed++
				if first == nil {
					first = fmt.Errorf("exit %d, error %v", code, err)
				}
				break
			}
		}
	}
	t.Logf("%d of %d chained lines failed in %v", failed, lines, time.Since(started))
	if failed != 0 {
		t.Fatal(first)
	}
}

func TestBrokerLeaseReleasesAnInheritedDescriptor(t *testing.T) {
	tree := newTestWorktree(t)
	b := fixtureBroker(tree, new(bytes.Buffer), func(_ string, args []string) *exec.Cmd {
		if args[0] == "symbolic-ref" {
			// A just-forked child keeps the directory's open file description
			// until exec. Dup it here so the window is deterministic.
			var target unix.Stat_t
			if err := unix.Stat(filepath.Join(tree.metadata.GitDir, brokerStateDir), &target); err != nil {
				t.Fatal(err)
			}
			held := -1
			for fd := 3; fd < 128; fd++ {
				var info unix.Stat_t
				if unix.Fstat(fd, &info) == nil && info.Dev == target.Dev && info.Ino == target.Ino {
					var err error
					held, err = unix.Dup(fd)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = unix.Close(held) })
					break
				}
			}
			if held < 0 {
				t.Fatal("the broker's lease descriptor was not found")
			}
		}
		return exec.CommandContext(t.Context(), "git", args...)
	})
	if code, err := b.runStep(brokerStep{kind: stagePaths, args: []string{"add", "a.txt"}}); err != nil || code != 0 {
		t.Fatalf("stage: %d, %v", code, err)
	}
	lease, err := lockBrokerState(tree.metadata.GitDir)
	if err != nil {
		t.Fatal(err)
	}
	lease.Close()
}

func TestBrokerSettlementWaitsForLease(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, brokerStateDir), 0700); err != nil {
		t.Fatal(err)
	}
	lease, err := lockBrokerState(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Millisecond)
	defer cancel()
	if err := settleGitBroker(ctx, dir, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("settlement with a busy lease = %v, want the caller's deadline", err)
	}
	release := make(chan struct{})
	go func() {
		defer close(release)
		time.Sleep(30 * time.Millisecond)
		_ = unix.Flock(int(lease.Fd()), unix.LOCK_UN)
	}()
	err = settleGitBroker(t.Context(), dir, nil)
	<-release
	if err != nil {
		t.Errorf("settlement while lease was released = %v", err)
	}
}
