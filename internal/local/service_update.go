package local

import (
	"context"
	debugbuild "debug/buildinfo"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
	"golang.org/x/sys/unix"
)

const (
	updateWorkerPoll = time.Second
	updateWaitLimit  = 2 * time.Hour
	updateStopLimit  = 30 * time.Second
)

var ErrUpdateBusy = errors.New("shared service has busy workers")

// Update stages a Go install and switches the shared service to the installed
// executable only after checking that every shared worker is idle.
func Update(ctx context.Context, wait bool, out io.Writer) error {
	dir, err := StateDirectory()
	if err != nil {
		return err
	}
	executable, err := resolvedExecutable()
	if err != nil {
		return err
	}
	if err := ensurePrivateDirectory(dir); err != nil {
		return err
	}

	lock, err := acquirePrivateLock(filepath.Join(dir, "update.lock"), unix.O_CREAT)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return errors.New("another update is already running")
	}
	if err != nil {
		return fmt.Errorf("lock update: %w", err)
	}
	defer lock.Close()

	client := clientForDirectory(dir, coordinator)
	deadline := time.Now().Add(updateWaitLimit)
	getServicePID := func(ctx context.Context) (int, error) {
		return updateServicePID(ctx, dir, executable)
	}
	if _, err := waitForIdleService(ctx, client, getServicePID, wait, deadline); err != nil {
		return err
	}

	staging, err := os.MkdirTemp(filepath.Dir(executable), ".better-orchestrator-update-")
	if err != nil {
		return fmt.Errorf("stage the update next to %s: %w", executable, err)
	}
	defer os.RemoveAll(staging)
	candidate, installed, err := installMain(ctx, staging)
	if err != nil {
		return err
	}

	previous, _ := updateServiceIdentity(ctx, client)
	servicePID, err := waitForIdleService(ctx, client, getServicePID, wait, deadline)
	if err != nil {
		return err
	}
	old, oldLabel := buildinfo.Current(), "Old build (CLI)"
	if servicePID != 0 && previous.PID == servicePID {
		old, oldLabel = previous.Build, "Old build"
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(candidate, executable); err != nil {
		return fmt.Errorf("replace %s with the installed build: %w", executable, err)
	}
	fmt.Fprintf(out, "%s: %s\nNew build: %s\n", oldLabel, old, installed)

	// Once the executable has been replaced, finish the restart even if the
	// caller interrupts the command. The stop and startup each have a limit.
	restart := context.WithoutCancel(ctx)
	identity, err := restartUpdatedService(restart, dir, executable, servicePID, client, installed)
	if err != nil {
		return fmt.Errorf("installed the new build but could not restart the shared service: %w", err)
	}

	fmt.Fprintf(out, "Shared service is running (pid %d). In Claude Code, %s. In other clients, restart the session.\n",
		identity.PID, buildinfo.ReconnectHint)
	return nil
}

func installMain(ctx context.Context, staging string) (string, buildinfo.Build, error) {
	installer, err := exec.LookPath("go")
	if err != nil {
		return "", buildinfo.Build{}, errors.New("install main: Go is required on PATH")
	}
	command := exec.CommandContext(ctx, installer, "install", buildinfo.InstallMain)
	command.Dir = staging
	command.Env = append(os.Environ(), "GOBIN="+staging, "GOPROXY=direct", "GIT_TERMINAL_PROMPT=0")
	command.WaitDelay = time.Second
	output, err := command.CombinedOutput()
	if err != nil {
		return "", buildinfo.Build{}, fmt.Errorf("GOPROXY=direct go install %s failed; check your network connection and Go installation: %w\n%s",
			buildinfo.InstallMain, err, strings.TrimSpace(string(output)))
	}

	candidate := filepath.Join(staging, "better-orchestrator")
	info, err := debugbuild.ReadFile(candidate)
	if err != nil {
		return "", buildinfo.Build{}, fmt.Errorf("read installed build: %w", err)
	}
	if info.Path+"@main" != buildinfo.InstallMain {
		return "", buildinfo.Build{}, fmt.Errorf("installer produced an unexpected executable for %q", info.Path)
	}
	return candidate, buildinfo.From(info), nil
}

func waitForIdleService(ctx context.Context, client *Client, servicePID func(context.Context) (int, error), wait bool, deadline time.Time) (int, error) {
	for {
		pid, err := servicePID(ctx)
		if pid == 0 || err != nil {
			return pid, err
		}

		probe, cancel := context.WithTimeout(ctx, 2*time.Second)
		workers, err := client.List(probe, true)
		cancel()
		if err != nil {
			return 0, fmt.Errorf("read shared workers before update: %w", err)
		}
		var busy []string
		for _, worker := range workers.Workers {
			switch worker.Status {
			case "ready", "failed", "closed":
			default:
				name := worker.Name
				if name == "" {
					name = worker.ID
				}
				busy = append(busy, fmt.Sprintf("  %s: %s", name, worker.Status))
			}
		}

		if len(busy) == 0 {
			if current, err := servicePID(ctx); current != pid || err != nil {
				return 0, errors.New("shared service changed while checking workers; run update again")
			}
			return pid, nil
		}
		if !wait || !time.Now().Before(deadline) {
			return 0, fmt.Errorf("%w:\n%s\nRun better-orchestrator update --wait to wait for them", ErrUpdateBusy, strings.Join(busy, "\n"))
		}

		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(updateWorkerPoll):
		}
	}
}

// updateServicePID reads the live coordinator socket's peer PID, independently
// of the pid file. Earlier builds provide the socket and executable record
// even when they have no service identity endpoint.
func updateServicePID(ctx context.Context, dir, executable string) (int, error) {
	pid, err := coordinatorPeerPID(ctx, dir)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		active, err := serviceLockHeld(dir)
		if err == nil && active {
			err = errors.New("shared service is starting or stopping; run update again when it settles")
		}
		return 0, err
	}
	if err != nil {
		return 0, fmt.Errorf("identify shared service: %w", err)
	}

	recorded, err := os.ReadFile(ServiceExecutablePath(dir))
	if err != nil {
		return 0, fmt.Errorf("read the executable of shared service pid %d: %w", pid, err)
	}
	if path := strings.TrimSpace(string(recorded)); path != executable {
		return 0, fmt.Errorf("shared service pid %d runs %s; run the update from that installation instead of %s", pid, path, executable)
	}
	recordedPID, err := os.ReadFile(ServicePIDPath(dir))
	if err != nil || strings.TrimSpace(string(recordedPID)) != strconv.Itoa(pid) {
		return 0, fmt.Errorf("cannot verify shared service pid %d against its pid file", pid)
	}

	return pid, nil
}

func coordinatorPeerPID(ctx context.Context, dir string) (int, error) {
	path := socketPath(dir, coordinator)
	if err := checkPrivate(path, os.ModeSocket, 0600); err != nil {
		return 0, err
	}
	dialer := net.Dialer{Timeout: time.Second}
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	raw, err := conn.(*net.UnixConn).SyscallConn()
	if err != nil {
		return 0, err
	}

	var pid int
	var peerErr error
	if err := raw.Control(func(fd uintptr) { pid, peerErr = peerPID(int(fd)) }); err != nil {
		return 0, err
	}
	if peerErr == nil && pid <= 0 {
		peerErr = errors.New("the coordinator socket did not identify a process")
	}

	return pid, peerErr
}

func serviceLockHeld(dir string) (bool, error) {
	lock, err := acquireServiceLock(dir, 0)
	switch {
	case err == nil:
		lock.Close()
		return false, nil
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	case errors.Is(err, unix.EWOULDBLOCK):
		return true, nil
	default:
		return false, err
	}
}

func restartUpdatedService(ctx context.Context, dir, executable string, oldPID int, client *Client, installed buildinfo.Build) (ServiceIdentity, error) {
	if oldPID != 0 {
		peer, err := coordinatorPeerPID(ctx, dir)
		switch {
		case err == nil && peer == oldPID:
			if err := syscall.Kill(oldPID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
				return ServiceIdentity{}, err
			}
		case err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ECONNREFUSED):
			return ServiceIdentity{}, err
		}
		if err := waitForServiceShutdown(ctx, dir, oldPID); err != nil {
			return ServiceIdentity{}, err
		}
	}

	identity, err := updateServiceIdentity(ctx, client)
	if err != nil && errors.Is(err, errUnreachable) {
		if err := client.startSharedService(ctx, dir, executable, os.Stderr, (*exec.Cmd).Start); err != nil {
			return ServiceIdentity{}, err
		}
		identity, err = updateServiceIdentity(ctx, client)
	}
	if err != nil {
		return ServiceIdentity{}, err
	}
	if identity.PID == oldPID || identity.Build != installed {
		return ServiceIdentity{}, fmt.Errorf("pid %d is running %s; expected the installed build %s", identity.PID, identity.Build, installed)
	}
	pid, err := updateServicePID(ctx, dir, executable)
	if err != nil {
		return ServiceIdentity{}, err
	}
	if pid != identity.PID {
		return ServiceIdentity{}, fmt.Errorf("shared service changed from pid %d to %d during the restart", identity.PID, pid)
	}

	return identity, nil
}

func updateServiceIdentity(ctx context.Context, client *Client) (ServiceIdentity, error) {
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return client.ServiceIdentity(probe)
}

func waitForServiceShutdown(ctx context.Context, dir string, oldPID int) error {
	stop, cancel := context.WithTimeout(ctx, updateStopLimit)
	defer cancel()
	for {
		// If another client already restarted the service on the new binary,
		// that process now holds the lock and can be verified after startup.
		if peer, err := coordinatorPeerPID(stop, dir); err == nil && peer != oldPID {
			return nil
		}
		active, err := serviceLockHeld(dir)
		if err != nil || !active {
			return err
		}

		select {
		case <-stop.Done():
			return fmt.Errorf("old service pid %d did not stop within %s", oldPID, updateStopLimit)
		case <-time.After(100 * time.Millisecond):
		}
	}
}
