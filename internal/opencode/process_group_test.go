//go:build darwin

package opencode

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/processgroup"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// waitUntilGroupExited waits until every member of the group has exited
// while the leader stays unreaped.
func waitUntilGroupExited(t *testing.T, pgid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if live, err := processgroup.HasLiveMember(pgid); err == nil && !live {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the process group did not exit")
}

func TestStoppingASessionWhoseProcessAlreadyExitedGivesNoWarning(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	process := exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
	session, err := startProcess(ctx, process, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	// The leader exits, and nothing reaps it before the stop.
	waitUntilGroupExited(t, process.Process.Pid)
	t.Logf("kernel probe of the exited, unreaped group: %v", syscall.Kill(-process.Process.Pid, 0))
	session.retired.Store(true)

	if err := session.StopBackgroundTerminals(); err != nil {
		t.Fatalf("stop after the leader exited = %v, want no warning", err)
	}
}

// The adapter or its child keeps the process group alive, without
// holding ACP output open, until the test closes the pipe. Only the
// signal results are simulated. The kernel supplies group membership.
func deniedGroupStop(t *testing.T, keepAdapter bool) (*Session, func()) {
	t.Helper()
	reader, gate, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	t.Cleanup(func() { _ = gate.Close() })
	script := `printf '{"jsonrpc":"2.0","method":"ready"}\n'
IFS= read -r line
/bin/cat <&3 >/dev/null &
exit 0`
	if keepAdapter {
		script = `printf '{"jsonrpc":"2.0","method":"ready"}\n'
exec /bin/cat <&3 >/dev/null`
	}
	process := exec.CommandContext(context.Background(), "/bin/sh", "-c", script)
	process.ExtraFiles = []*os.File{reader}
	dir := t.TempDir()
	session, err := startProcess(t.Context(), process, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	group := process.Process.Pid
	signaled := false
	process.Cancel = func() error {
		if signaled {
			t.Error("attempted to signal the group again")
		}
		signaled = true
		return processgroup.KillResult(syscall.EPERM, group)
	}
	marker, err := sandbox.NewProcessMarker(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if keepAdapter {
		session.killLeader = func() error { return syscall.EPERM }
	}
	session.processes = &marker
	session.ownProcesses = map[int]bool{group: true}
	select {
	case event := <-session.updates:
		if event.Method != "ready" {
			t.Fatalf("adapter did not start: %+v", event)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("adapter did not report ready")
	}
	return session, func() {
		_ = gate.Close()
		waitUntilGroupExited(t, group)
	}
}

func TestDeniedGroupStopHoldsOnlyUntilTheLastMemberExits(t *testing.T) {
	for _, late := range []bool{false, true} {
		name := "cancel"
		if late {
			name = "close after a confirmed sweep"
		}
		t.Run(name, func(t *testing.T) {
			s, release := deniedGroupStop(t, false)
			if _, ok := any(s).(worker.WorktreeHolder); !ok {
				t.Error("the service will not recheck this session after Close")
			}
			if !late {
				s.endProcess()
			}
			err := s.EndWorkerProcesses()
			if (late && err != nil) || (!late && !errors.Is(err, syscall.EPERM)) {
				t.Fatalf("first sweep = %v", err)
			}
			_ = s.input.Close()
			select {
			case <-s.stopped:
			case <-time.After(5 * time.Second):
				t.Fatal("adapter kept ACP output open")
			}
			if err := s.StopBackgroundTerminals(); !errors.Is(err, syscall.EPERM) || !strings.Contains(err.Error(), "live member") {
				t.Errorf("stop with live child = %v", err)
			}
			if _, err := os.Stat(s.temporaryDirectory); err != nil {
				t.Errorf("lost evidence with live child: %v", err)
			}
			if err := s.EndWorkerProcesses(); !errors.Is(err, syscall.EPERM) {
				t.Errorf("sweep after adapter exited with child still running = %v", err)
			}
			release()
			if err := s.EndWorkerProcesses(); err != nil {
				t.Fatalf("sweep after the group emptied = %v", err)
			}
			if _, err := os.Stat(s.temporaryDirectory); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("evidence after confirmation = %v", err)
			}
		})
	}
}

func TestDeniedGroupStopKeepsEvidenceUntilBothChecksSucceed(t *testing.T) {
	s, release := deniedGroupStop(t, false)
	attempts := 0
	s.evidence.ReleaseOnConfirmedEnd(func() error {
		attempts++
		if attempts == 1 {
			return errors.New("unknown record version")
		}
		return nil
	})
	s.Close()
	release()
	s.groupLive = func(int) (bool, error) { return false, errors.New("listing refused") }
	if err := s.EndWorkerProcesses(); !errors.Is(err, syscall.EPERM) ||
		!strings.Contains(err.Error(), "unknown") || !strings.Contains(err.Error(), "sandbox markers") || attempts != 0 {
		t.Fatalf("inconclusive group probe = %v, releases = %d", err, attempts)
	}
	s.groupLive = processgroup.HasLiveMember
	if err := s.EndWorkerProcesses(); err == nil || !strings.Contains(err.Error(), "ownership") || attempts != 1 {
		t.Fatalf("unresolved record = %v, releases = %d", err, attempts)
	}
	if _, err := os.Stat(s.temporaryDirectory); err != nil {
		t.Fatalf("lost evidence before ownership was confirmed: %v", err)
	}

	// Simultaneous retries must see the same confirmed end and neither
	// repeat the release nor look up a marker that is already gone.
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- s.EndWorkerProcesses() }()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Errorf("retry = %v", err)
		}
	}
	if attempts != 2 {
		t.Errorf("release attempts = %d, want one failure and one success", attempts)
	}
}

func TestDeniedGroupStopDoesNotWaitForeverForTheAdapter(t *testing.T) {
	s, release := deniedGroupStop(t, true)
	s.retired.Store(true)
	result := make(chan error, 1)
	go func() { result <- s.StopBackgroundTerminals() }()
	select {
	case err := <-result:
		if !errors.Is(err, syscall.EPERM) {
			t.Fatalf("stop while adapter still runs = %v", err)
		}
	case <-time.After(5 * time.Second):
		release()
		t.Fatal("stop blocked on the live adapter")
	}
	if err := s.EndWorkerProcesses(); !errors.Is(err, syscall.EPERM) || !strings.Contains(err.Error(), "adapter exit is still unconfirmed") {
		t.Fatalf("sweep while adapter still runs = %v", err)
	}
	release()
	select {
	case <-s.waited:
	case <-time.After(5 * time.Second):
		t.Fatal("adapter was not reaped after its late exit")
	}
	if err := s.EndWorkerProcesses(); err != nil {
		t.Fatalf("sweep after the adapter exited = %v", err)
	}
}

func TestDeniedGroupStopWhenWorktreeCheckPrecedesClose(t *testing.T) {
	s, release := deniedGroupStop(t, false)
	_ = s.input.Close()
	select {
	case <-s.stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("adapter kept ACP output open")
	}
	if err := s.EndWorkerProcesses(); !errors.Is(err, syscall.EPERM) {
		t.Fatalf("sweep before Close let the service drop a spent handle: %v", err)
	}
	s.Close()
	release()
	if err := s.EndWorkerProcesses(); err != nil {
		t.Fatalf("sweep after the group emptied = %v", err)
	}
}

func TestDisconnectedWriterBeforeFirstTurnKeepsItsOwnershipCheck(t *testing.T) {
	dir := t.TempDir()
	marker, err := sandbox.NewProcessMarker(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, err := startProcess(t.Context(), exec.CommandContext(t.Context(), "/bin/sh", "-c", "exit 0"), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.processes = &marker
	var confirmed bool
	s.evidence.ReleaseOnConfirmedEnd(func() error {
		if !confirmed {
			return errors.New("marker identity uncertain")
		}
		return nil
	})
	waitUntilGroupExited(t, s.process.Process.Pid)
	s.Close()
	if err := s.EndWorkerProcesses(); err == nil || !strings.Contains(err.Error(), "ownership") {
		t.Fatalf("first check after Close = %v, want the unresolved ownership", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("lost evidence before ownership was confirmed: %v", err)
	}
	confirmed = true
	if err := s.EndWorkerProcesses(); err != nil {
		t.Fatalf("retry after confirmation = %v", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("evidence after confirmation = %v", err)
	}
}
