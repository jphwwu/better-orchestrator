package local

import (
	"context"
	debugbuild "debug/buildinfo"
	"encoding/json"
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
	"github.com/jphwwu/better-orchestrator/internal/core"
	"golang.org/x/sys/unix"
)

const (
	updateWorkerPoll = 10 * time.Second
	updateWaitLimit  = 2 * time.Hour
	updateStopLimit  = 30 * time.Second
)

var (
	ErrUpdateBusy        = errors.New("shared service has busy workers")
	errServiceTransition = errors.New("shared service is starting or stopping; run update again when it settles")
)

// Update stages a Go install and switches the shared service to the installed
// executable only after checking that every shared worker is idle. harnesses
// are the buildinfo IDs of the clients with a registration; the update tells
// each how to load the new tools.
func Update(ctx context.Context, wait bool, out io.Writer, harnesses []string) error {
	dir, err := StateDirectory()
	if err != nil {
		return err
	}
	executable, err := resolvedExecutable()
	if err != nil {
		return err
	}
	if err := checkUpdateExecutable(executable); err != nil {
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
	if err := verifyUpdateCandidate(ctx, candidate, installed); err != nil {
		return err
	}
	if err := verifyCandidateHistory(ctx, candidate, dir); err != nil {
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
	sameService := servicePID != 0 && previous.PID == servicePID && previous.Build == installed
	if sameService {
		disk, err := debugbuild.ReadFile(executable)
		if err == nil && buildinfo.From(disk) == installed {
			fmt.Fprintf(out, "Shared service (pid %d) already runs the current build: %s\n", servicePID, installed)
			return nil
		}
	}

	// Once the executable is replaced, finish the restart or rollback even
	// if the caller interrupts the command.
	restart := context.WithoutCancel(ctx)
	var launched *os.Process
	var failedPID int
	start := func(cmd *exec.Cmd) error {
		if err := cmd.Start(); err != nil {
			return err
		}
		launched = cmd.Process
		return nil
	}
	identity, err := activateInstalledBuild(dir, executable, candidate, func() (ServiceIdentity, error) {
		if sameService {
			return previous, nil
		}
		identity, err := restartUpdatedService(restart, dir, executable, servicePID, client, installed, start)
		if err != nil {
			// Identify any replacement already answering from this installation
			// while the candidate is still at the executable path.
			failedPID, _ = updateServicePID(restart, dir, executable)
		}
		return identity, err
	}, func() error {
		return restorePreviousService(restart, dir, executable, client, servicePID, failedPID, launched, installed)
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s: %s\nNew build: %s\n", oldLabel, old, installed)
	if sameService {
		fmt.Fprintf(out, "Shared service (pid %d) already runs the current build.\n", identity.PID)
		return nil
	}

	fmt.Fprintf(out, "Shared service is running (pid %d). To load the new tools: %s\n", identity.PID, buildinfo.HarnessHints(harnesses))
	return nil
}

func checkUpdateExecutable(executable string) error {
	if root := RepositoryRoot(filepath.Dir(executable)); root != "" {
		return fmt.Errorf("%s: this binary is built from a checkout; run scripts/update-service.sh in that checkout (%s)", executable, root)
	}
	return nil
}

func verifyUpdateCandidate(ctx context.Context, candidate string, expected buildinfo.Build) error {
	probe, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	command := exec.CommandContext(probe, candidate, "version", "--json")
	command.WaitDelay = time.Second
	output, err := command.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			return fmt.Errorf("run the installed binary's version command: %w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return fmt.Errorf("run the installed binary's version command: %w", err)
	}

	var reported buildinfo.Build
	if err := json.Unmarshal(output, &reported); err != nil {
		return fmt.Errorf("read the installed binary's version command: %w", err)
	}
	if reported != expected {
		return fmt.Errorf("installed binary reports %s; expected %s", reported, expected)
	}
	return nil
}

// historyCheckLimit bounds the candidate's read of the history.
const historyCheckLimit = time.Minute

// verifyCandidateHistory lets the candidate read the state directory the way
// its service start would, before anything replaces the executable or stops
// the service. The check takes no lock and writes nothing.
func verifyCandidateHistory(ctx context.Context, candidate, dir string) error {
	probe, cancel := context.WithTimeout(ctx, historyCheckLimit)
	defer cancel()
	command := exec.CommandContext(probe, candidate, "serve", "--check-history")
	command.Env = append(os.Environ(), stateDirectoryEnv+"="+dir)
	command.WaitDelay = time.Second
	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("the installed build cannot restore the history in %s (%w); the running service stays as it is:\n%s",
			dir, err, strings.TrimSpace(string(output)))
	}
	return nil
}

func activateInstalledBuild(dir, executable, candidate string, restart func() (ServiceIdentity, error), restore func() error) (ServiceIdentity, error) {
	previous := executable + ".previous"
	backup := candidate + ".previous"
	if err := os.Link(executable, backup); err != nil {
		return ServiceIdentity{}, fmt.Errorf("back up %s: %w", executable, err)
	}
	defer os.Remove(backup)
	if err := os.Rename(backup, previous); err != nil {
		return ServiceIdentity{}, fmt.Errorf("save the previous executable at %s: %w", previous, err)
	}
	if err := os.Rename(candidate, executable); err != nil {
		return ServiceIdentity{}, fmt.Errorf("replace %s with the installed build: %w", executable, err)
	}

	identity, err := restart()
	if err == nil {
		return identity, nil
	}
	logPath := filepath.Join(dir, "service.log")
	if rollbackErr := os.Rename(previous, executable); rollbackErr != nil {
		return ServiceIdentity{}, fmt.Errorf("new service failed: %w; restore %s manually from %s: %w; see %s", err, executable, previous, rollbackErr, logPath)
	}
	if rollbackErr := restore(); rollbackErr != nil {
		return ServiceIdentity{}, fmt.Errorf("new service failed: %w; restored the previous binary but could not start it: %w; see %s", err, rollbackErr, logPath)
	}
	return ServiceIdentity{}, fmt.Errorf("new service failed: %w; restored the previous binary and service; see %s", err, logPath)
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
		for _, line := range BusyWorkers(workers) {
			busy = append(busy, "  "+line)
		}

		if len(busy) == 0 {
			if current, err := servicePID(ctx); current != pid || err != nil {
				return 0, errors.New("shared service changed while checking workers; run update again")
			}
			return pid, nil
		}
		if !wait || !time.Now().Before(deadline) {
			return 0, fmt.Errorf("%w:\n%s\nRun the update again with --wait to wait for them", ErrUpdateBusy, strings.Join(busy, "\n"))
		}

		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(min(updateWorkerPoll, time.Until(deadline))):
		}
	}
}

// BusyWorkers names the workers a restart of the service would interrupt, one
// line each. update refuses to restart while there are any; doctor lists
// them.
func BusyWorkers(workers core.WorkerList) []string {
	var busy []string
	for _, worker := range workers.Workers {
		name := worker.Name
		if name == "" {
			name = worker.ID
		}
		switch {
		case worker.InCorrectionLoop:
			// A restart would end the loop as interrupted, also during
			// a correction hold while the worker itself is ready.
			busy = append(busy, fmt.Sprintf("%s: %s, in an active correction loop", name, worker.Status))
		case worker.Status == "ready", worker.Status == "failed", worker.Status == "closed":
		default:
			busy = append(busy, fmt.Sprintf("%s: %s", name, worker.Status))
		}
	}
	return busy
}

// updateServicePID reads the live coordinator socket's peer PID, independently
// of the pid file. Earlier builds provide the socket and executable record
// even when they have no service identity endpoint.
func updateServicePID(ctx context.Context, dir, executable string) (int, error) {
	pid, err := coordinatorPeerPID(ctx, dir)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		active, err := serviceLockHeld(dir)
		if err == nil && active {
			err = errServiceTransition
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
	path := strings.TrimSpace(string(recorded))
	if path != executable {
		return 0, updateInstallationMismatch(pid, path, executable)
	}
	recordedPID, err := os.ReadFile(ServicePIDPath(dir))
	if err != nil || strings.TrimSpace(string(recordedPID)) != strconv.Itoa(pid) {
		return 0, fmt.Errorf("cannot verify shared service pid %d against its pid file", pid)
	}

	return pid, nil
}

func updateInstallationMismatch(pid int, recorded, executable string) error {
	if err := checkUpdateExecutable(recorded); err != nil {
		return fmt.Errorf("shared service pid %d: %w", pid, err)
	}
	return fmt.Errorf("shared service pid %d runs %s; run %s update to update that installation instead of %s", pid, recorded, shellQuote(recorded), executable)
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

func restartUpdatedService(ctx context.Context, dir, executable string, oldPID int, client *Client, installed buildinfo.Build, start func(*exec.Cmd) error) (ServiceIdentity, error) {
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
		if err := client.startSharedService(ctx, dir, executable, os.Stderr, start); err != nil {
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

func restorePreviousService(ctx context.Context, dir, executable string, client *Client, oldPID, failedPID int, launched *os.Process, installed buildinfo.Build) error {
	if launched != nil {
		if err := launched.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.ESRCH) {
			return err
		}
		if err := waitForServiceShutdown(ctx, dir, launched.Pid); err != nil {
			return err
		}
	}

	// An MCP process can start the candidate in the gap between services.
	// Only stop that process if both its current build and path match.
	identity, err := updateServiceIdentity(ctx, client)
	if err == nil && identity.Build == installed && identity.PID != oldPID {
		failedPID = identity.PID
	}
	if failedPID != 0 && failedPID != oldPID {
		pid, err := updateServicePID(ctx, dir, executable)
		if err != nil {
			return err
		}
		if pid == failedPID {
			if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
				return err
			}
			if err := waitForServiceShutdown(ctx, dir, pid); err != nil {
				return err
			}
		}
	}

	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	_, err = client.List(probe, true)
	cancel()
	if err == nil {
		_, err = updateServicePID(ctx, dir, executable)
		return err
	}
	if !errors.Is(err, errUnreachable) {
		return err
	}
	return client.startSharedService(ctx, dir, executable, os.Stderr, (*exec.Cmd).Start)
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
