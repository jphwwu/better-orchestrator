package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestRestartableClientStartsOnlyFromTheBinaryTheServiceLastRan(t *testing.T) {
	own, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "other-build")
	if err := os.WriteFile(other, []byte("another build"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link-to-own")
	if err := os.Symlink(own, link); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(t.TempDir(), "gone")

	for _, test := range []struct {
		name     string
		recorded string // empty: nothing recorded
		launches bool
	}{
		{"nothing recorded", "", true},
		{"same binary", own, true},
		{"same binary through a link", link, true},
		{"recorded binary is gone", gone, true},
		{"another binary", other, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, dir := autostartClient(t)
			client.RestartServiceOnLoss()
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if test.recorded != "" {
				if err := os.WriteFile(ServiceExecutablePath(dir), []byte(test.recorded+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			launched := false
			start := func(*exec.Cmd) error {
				launched = true
				return errors.New("reached service launch")
			}

			err := client.ensureSharedService(t.Context(), &strings.Builder{}, start)

			if launched != test.launches {
				t.Fatalf("launched = %v, want %v (error %v)", launched, test.launches, err)
			}
			if !test.launches && (err == nil || !strings.Contains(err.Error(), test.recorded) || !strings.Contains(err.Error(), own) ||
				!strings.Contains(err.Error(), "scripts/update-service.sh")) {
				t.Fatalf("error = %v, want both binaries and the update script named", err)
			}
		})
	}
}

func TestClientThatIsNotRestartableStartsFromItsOwnBinaryWhateverWasRecorded(t *testing.T) {
	client, dir := autostartClient(t)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ServiceExecutablePath(dir), []byte("/somewhere/else\n"), 0600); err != nil {
		t.Fatal(err)
	}
	launched := false
	_ = client.ensureSharedService(t.Context(), &strings.Builder{}, func(*exec.Cmd) error {
		launched = true
		return errors.New("reached service launch")
	})
	if !launched {
		t.Fatal("a CLI client did not start the service")
	}
}

func TestAServiceStillShuttingDownDoesNotEndInTheStartHint(t *testing.T) {
	client, sent := lostServiceClient(t, io.EOF)

	_, err := client.Submit(t.Context(), core.SubmitInput{WorkerID: "worker", Task: "work"})

	if err == nil || strings.Contains(err.Error(), "better-orchestrator serve") || sent.Load() != 1 {
		t.Fatalf("error = %v (sent %d)", err, sent.Load())
	}

	plain, _ := lostServiceClient(t, io.EOF)
	plain.restartable = false
	_, err = plain.List(t.Context(), false)
	if err == nil || strings.Contains(err.Error(), "better-orchestrator serve") || !strings.Contains(err.Error(), "EOF") {
		t.Fatalf("list error = %v, want the real cause without the start hint", err)
	}
}

func TestADialRefusedForItsPermissionsNamesTheCauseAndSendsNothingAgain(t *testing.T) {
	cause := fmt.Errorf("%w: %w", errNotSent, errors.New("socket is writable by others"))
	client, sent := lostServiceClient(t, cause)

	_, err := client.List(t.Context(), false)

	if err == nil || sent.Load() != 1 || strings.Contains(err.Error(), "better-orchestrator serve") || !strings.Contains(err.Error(), "writable by others") {
		t.Fatalf("list sent %d times, error %v", sent.Load(), err)
	}
}

func TestStartRetriesWhileTheOldServiceStillHoldsTheLock(t *testing.T) {
	client, dir := autostartClient(t)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// Every start exits at once, as a serve that lost the lock does. The client
	// keeps starting and probing until its deadline instead of giving up after
	// a few seconds.
	starts := 0
	start := func(cmd *exec.Cmd) error {
		starts++
		// Model an actual process that lost the race for the service lock.
		*cmd = *exec.Command("/usr/bin/true")
		return cmd.Start()
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	_ = client.ensureSharedService(ctx, &strings.Builder{}, start)

	if starts < 2 {
		t.Fatalf("starts = %d, want the client to start again after a start that exited", starts)
	}
}
