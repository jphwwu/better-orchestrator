package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestUserSocketCannotStartWorkersAndStateIsPrivate(t *testing.T) {
	harness := newHarness(t, http.HandlerFunc(scriptedReply))
	coordinatorPath := filepath.Join(harness.stateDir, "coordinator.sock")
	userPath := filepath.Join(harness.stateDir, "tui.sock")

	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", userPath)
		},
	}
	client := &http.Client{Transport: transport}
	input, err := json.Marshal(map[string]string{"repository": harness.repo, "task": "Unexpected worker"})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(harness.context, http.MethodPost, "http://orchestrator/workers", bytes.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("user socket accepted a coordinator-only call: HTTP %d", response.StatusCode)
	}

	workers := cliJSON[struct {
		Workers []json.RawMessage `json:"workers"`
	}](harness, "list")
	if len(workers.Workers) != 0 {
		t.Fatalf("unauthorized request created a worker: %s", workers.Workers)
	}

	receipt := cliJSON[testReceipt](harness, "start", "--repo", harness.repo, "--task", "Private request.")
	_ = cliJSON[testRequest](harness, "wait", receipt.RequestID)
	paths := []struct {
		path string
		mode os.FileMode
	}{
		{harness.stateDir, os.ModeDir | 0700},
		{coordinatorPath, os.ModeSocket | 0600},
		{userPath, os.ModeSocket | 0600},
		{filepath.Join(harness.stateDir, receipt.RequestID+".json"), 0600},
	}
	for _, target := range paths {
		info, err := os.Lstat(target.path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode() != target.mode || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
			t.Errorf("%s must be owned by the test account with mode %v, got %v", target.path, target.mode, info.Mode())
		}
	}
}
