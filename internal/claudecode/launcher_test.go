package claudecode

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestLoginRenewalWaitEndsWithItsContext(t *testing.T) {
	// Another worker's renewal is running.
	loginRenewal <- struct{}{}
	defer func() { <-loginRenewal }()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- launcher{}.renewLogin(ctx) }()
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("renewLogin error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a canceled renewal kept waiting for another worker's renewal")
	}
}

func TestProjectFoldersNameOnlyTheWorktreesOwnFolder(t *testing.T) {
	got := projectFolders("/c/projects", "/Users/someone/.better-orchestrator/worktrees/worker_AB")
	if got != `(subpath "/c/projects/-Users-someone--better-orchestrator-worktrees-worker-AB")` {
		t.Errorf("projectFolders = %s", got)
	}

	long := "/" + strings.Repeat("a", 250)
	got = projectFolders("/c/projects", long)
	want := `(regex #"^/c/projects/-` + strings.Repeat("a", 199) + `-[A-Za-z0-9]+(/|$)")`
	if got != want {
		t.Errorf("long projectFolders = %s, want %s", got, want)
	}
}
