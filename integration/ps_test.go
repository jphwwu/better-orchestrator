package integration

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestPSPrintsAvailableWorkersAndExitsOneOnPartialResults(t *testing.T) {
	h := newSessionFixture(t)
	const name = "available"
	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--name", name, "--task", independent)
	waitForDeliveryWorkerReady(h, receipt.WorkerID)

	const session = "stale"
	dir := filepath.Join(h.stateDir, "sessions", session)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "tui.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}

	out, stderr, err := cliOutput(h, "ps")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(out, name) ||
		!strings.Contains(stderr, "1 unavailable, 1 received: connection refused") || strings.Contains(stderr, dir) {
		t.Fatalf("partial ps = %q, stderr %q, err %v", out, stderr, err)
	}
}

func TestPSLeavesResultReadAndDeliveryStateUntouched(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	const name = "inspect"
	receipt := cliJSON[testReceipt](owner, "start", "--repo", owner.repo, "--name", name, "--task", independent)
	waitForDeliveryWorkerReady(owner, receipt.WorkerID)

	inspect := func() {
		t.Helper()
		out, stderr, err := cliOutput(owner, "ps", "--mine")
		if err != nil || stderr != "" || !strings.Contains(out, name) || !strings.Contains(out, "ready, unread") ||
			strings.Contains(out, "Independent session ready.") {
			t.Fatalf("ps = %q, stderr %q, err %v", out, stderr, err)
		}
		if got := cliJSON[core.RequestStatus](owner, "status", receipt.RequestID); got.ResultRead {
			t.Fatal("ps marked the reply read")
		}
	}
	waitWithoutConfirming := func(wantRepeat bool) string {
		t.Helper()
		result := <-startDeliveryWait(owner)
		id := result.bundle(t)
		_, line, _ := strings.Cut(string(result.output), "\n")
		var event struct {
			testReceipt
			Repeat bool `json:"repeat"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil || event.testReceipt != receipt || event.Repeat != wantRepeat {
			t.Fatalf("wait result = %q, want %s with repeat=%t: %v", line, receipt.RequestID, wantRepeat, err)
		}
		return id
	}

	inspect()
	id := waitWithoutConfirming(false)
	inspect()
	if repeated := waitWithoutConfirming(true); repeated != id {
		t.Fatalf("ps changed the unconfirmed delivery from %s to %s", id, repeated)
	}
}
