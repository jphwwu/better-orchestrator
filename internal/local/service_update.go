package local

import (
	"context"
	debugbuild "debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/processgroup"
	"golang.org/x/sys/unix"
)

const (
	updateWorkerPoll     = 10 * time.Second
	updateWaitLimit      = 2 * time.Hour
	updateStopLimit      = 30 * time.Second
	updateReadinessLimit = 2 * time.Minute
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
	return updateGoInstallation(ctx, dir, executable, wait, updateReadinessLimit, out, harnesses)
}

func updateGoInstallation(ctx context.Context, dir, executable string, wait bool, readinessLimit time.Duration, out io.Writer, harnesses []string) error {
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

	if err := updateService(ctx, dir, executable, wait, readinessLimit, out, harnesses); err != nil {
		return err
	}
	// Keep the update lock through the skill check. The updater may be an
	// older build, and a repeat may have confirmed an earlier installation.
	command := exec.CommandContext(ctx, executable, "update", "--sync-skill")
	command.Stdout, command.Stderr = out, out
	command.WaitDelay = time.Second
	if err := command.Run(); err != nil {
		return fmt.Errorf("shared service confirmed, but the use-better-orchestrator skill update failed: %w. Check the paths above and run update again", err)
	}
	return nil
}

func updateService(ctx context.Context, dir, executable string, wait bool, readinessLimit time.Duration, out io.Writer, harnesses []string) error {
	pending, err := readGoServiceUpdate(dir, executable)
	if err != nil {
		return err
	}
	client := clientForDirectory(dir, coordinator)
	deadline := time.Now().Add(updateWaitLimit)
	getServicePID := func(ctx context.Context) (int, error) {
		return updateServicePID(ctx, dir, executable)
	}
	if pending != nil {
		identity, err := resumeServiceUpdate(ctx, dir, *pending, readinessLimit)
		if err != nil {
			return err
		}
		if err := reportUpdatedService(dir, identity, out, harnesses); err != nil {
			return err
		}
		// Workers can start between the original update and this confirmation.
		// Keep the confirmation even if the skill check now has to wait.
		pid, err := waitForIdleService(ctx, client, getServicePID, wait, deadline)
		if err != nil {
			return fmt.Errorf("shared service confirmed, skill update deferred: %w", err)
		}
		if pid != identity.PID {
			return fmt.Errorf("shared service changed after confirmation, skill update deferred: %w", errServiceTransition)
		}
		return nil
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
			return reportReadiness(out, servicePID, "Shared service (pid %d) already runs the current build: %s\n", servicePID, installed)
		}
		if err := replaceUpdateExecutable(executable, candidate); err != nil {
			return err
		}
		fmt.Fprintf(out, "%s: %s\nNew build: %s\n", oldLabel, old, installed)
		return reportReadiness(out, previous.PID, "Shared service (pid %d) already runs the current build.\n", previous.PID)
	}

	update := goServiceUpdate{Executable: executable, Build: installed, OldPID: servicePID}
	if servicePID != 0 {
		update.oldStart, err = processgroup.LeaderStart(servicePID)
		if err != nil {
			return fmt.Errorf("identify shared service pid %d before update: %w", servicePID, err)
		}
	}
	restart, restore := serviceHandover(ctx, dir, update, readinessLimit)
	identity, err := activateInstalledBuild(dir, candidate, update, restart, restore)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s: %s\nNew build: %s\n", oldLabel, old, installed)
	return reportUpdatedService(dir, identity, out, harnesses)
}

// The pending record stays when the confirmation could not be written, so that
// the next update reports the start again. A successful write is no
// confirmation from the reader of the output.
func reportUpdatedService(dir string, identity ServiceIdentity, out io.Writer, harnesses []string) error {
	err := reportReadiness(out, identity.PID, "Shared service is running (pid %d). To load the new tools: %s\n", identity.PID, buildinfo.HarnessHints(harnesses))
	if err != nil {
		return err
	}
	if err := os.Remove(goServiceUpdatePath(dir)); err != nil {
		return fmt.Errorf("clear the shared service update record: %w", err)
	}
	return nil
}

// serviceHandover returns how an activation starts the installed build and how
// it brings back the previous one.
func serviceHandover(ctx context.Context, dir string, update goServiceUpdate, limit time.Duration) (restart func() (ServiceIdentity, error), restore func() error) {
	restart = func() (ServiceIdentity, error) {
		return restartUpdatedService(ctx, dir, update, limit)
	}
	restore = func() error {
		return restorePreviousService(context.WithoutCancel(ctx), dir, update.Executable, update.Build, limit)
	}
	return restart, restore
}

// resumeServiceUpdate checks the start an earlier update left unconfirmed. With
// neither a socket peer nor a lock holder that start is over and can answer no
// more, so this update starts the installed build again. It never restores the
// previous one: the earlier start may have served and migrated the state, which
// an older build must not run on, and nothing records whether it did.
func resumeServiceUpdate(ctx context.Context, dir string, update goServiceUpdate, limit time.Duration) (ServiceIdentity, error) {
	pid, err := updateServicePID(ctx, dir, update.Executable)
	if err != nil || pid != 0 || ctx.Err() != nil {
		return confirmGoServiceReadiness(ctx, dir, limit, anyLockHolder, update.probe(dir, anyLockHolder), nil)
	}
	identity, err := restartUpdatedService(ctx, dir, update, limit)
	var failed serviceStartFailure
	if errors.As(err, &failed) {
		return ServiceIdentity{}, fmt.Errorf("the installed build did not start again: %w. It may have served and migrated the state before, so nothing was restored; do not run %s on this state. See %s, fix the cause and run update again. If this build cannot start, remove %s and run update again to install the current main",
			err, update.Executable+".previous", filepath.Join(dir, "service.log"), goServiceUpdatePath(dir))
	}
	return identity, err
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

func replaceUpdateExecutable(executable, candidate string) error {
	previous := executable + ".previous"
	backup := candidate + ".previous"
	if err := os.Link(executable, backup); err != nil {
		return fmt.Errorf("back up %s: %w", executable, err)
	}
	defer os.Remove(backup)
	if err := os.Rename(backup, previous); err != nil {
		return fmt.Errorf("save the previous executable at %s: %w", previous, err)
	}
	if err := os.Rename(candidate, executable); err != nil {
		return fmt.Errorf("replace %s with the installed build: %w", executable, err)
	}
	return nil
}

// Record the activation before replacing the executable. A later updater can
// inspect the same start even if the first updater died before recording a PID.
type goServiceUpdate struct {
	Executable string          `json:"executable"`
	Build      buildinfo.Build `json:"build"`
	OldPID     int             `json:"old_pid"`
	Previous   executableFile  `json:"previous"`
	Candidate  executableFile  `json:"candidate"`
	oldStart   int64
}

type executableFile struct {
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
}

func updateExecutableFile(path string) (executableFile, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return executableFile{}, err
	}
	if !info.Mode().IsRegular() {
		return executableFile{}, fmt.Errorf("%s is not a regular executable file", path)
	}
	stat := info.Sys().(*syscall.Stat_t)
	return executableFile{Device: uint64(stat.Dev), Inode: stat.Ino}, nil
}

func goServiceUpdatePath(dir string) string { return filepath.Join(dir, "go-update.json") }

func writeGoServiceUpdate(dir string, update goServiceUpdate) error {
	file, err := os.CreateTemp(dir, ".go-update-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(update)
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), goServiceUpdatePath(dir))
}

func readGoServiceUpdate(dir, executable string) (*goServiceUpdate, error) {
	path := goServiceUpdatePath(dir)
	if err := checkPrivate(path, 0, 0600); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read the pending shared service update: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the pending shared service update: %w", err)
	}
	var update goServiceUpdate
	if err := json.Unmarshal(data, &update); err != nil {
		return nil, fmt.Errorf("read the pending shared service update: %w", err)
	}
	if update.Executable != executable {
		return nil, fmt.Errorf("a shared service update is pending for %s; run that installation's update to check it", update.Executable)
	}
	current, err := updateExecutableFile(executable)
	if err != nil {
		return nil, err
	}
	switch current {
	case update.Candidate:
		return &update, nil
	case update.Previous:
		// Activation had not replaced the executable, or rollback restored it.
		return nil, os.Remove(path)
	default:
		return nil, fmt.Errorf("cannot verify the executable at %s against the pending shared service update in %s; if you replaced it yourself, remove that record and run update again", executable, path)
	}
}

type serviceStartFailure struct{ cause error }

func (e serviceStartFailure) Error() string { return e.cause.Error() }
func (e serviceStartFailure) Unwrap() error { return e.cause }

func activateInstalledBuild(dir, candidate string, update goServiceUpdate, restart func() (ServiceIdentity, error), restore func() error) (ServiceIdentity, error) {
	var err error
	update.Previous, err = updateExecutableFile(update.Executable)
	if err != nil {
		return ServiceIdentity{}, err
	}
	update.Candidate, err = updateExecutableFile(candidate)
	if err != nil {
		return ServiceIdentity{}, err
	}
	if err := swapInstalledBuild(dir, candidate, update); err != nil {
		return ServiceIdentity{}, err
	}
	return settleInstalledBuild(dir, update, restart, restore)
}

// swapInstalledBuild records the activation and replaces the executable. With
// no shared service it holds the service lock meanwhile: a client's autostart
// would otherwise run the previous executable beside the update.
func swapInstalledBuild(dir, candidate string, update goServiceUpdate) error {
	if update.OldPID == 0 {
		idle, err := reserveIdleService(dir)
		if err != nil {
			return fmt.Errorf("cannot reserve the idle service for update: %w; run the update again", err)
		}
		defer idle.Close()
	}
	if err := writeGoServiceUpdate(dir, update); err != nil {
		return fmt.Errorf("record the shared service update: %w", err)
	}
	return replaceUpdateExecutable(update.Executable, candidate)
}

// reserveIdleService keeps service starts out while an update replaces the
// executable of an installation without a running service. A test wraps it to
// let an autostart meet the swap right before or during the reservation.
var reserveIdleService = func(dir string) (*os.File, error) {
	return acquireServiceLock(dir, unix.O_CREAT)
}

// settleInstalledBuild starts the replaced executable and rolls it back if that
// start fails. An unconfirmed start stays pending.
func settleInstalledBuild(dir string, update goServiceUpdate, restart func() (ServiceIdentity, error), restore func() error) (ServiceIdentity, error) {
	identity, err := restart()
	var failed serviceStartFailure
	if !errors.As(err, &failed) {
		return identity, err
	}
	executable := update.Executable
	previous := executable + ".previous"
	logPath := filepath.Join(dir, "service.log")
	if rollbackErr := rollBackUpdateExecutable(dir, update); rollbackErr != nil {
		return ServiceIdentity{}, fmt.Errorf("new service failed: %w; rollback withheld (%v). See %s and run update again to check the service", err, rollbackErr, logPath)
	}
	if rollbackErr := restore(); rollbackErr != nil {
		return ServiceIdentity{}, fmt.Errorf("new service failed: %w; restored the previous binary from %s; previous service readiness unconfirmed: %w; see %s", err, previous, rollbackErr, logPath)
	}
	if clearErr := os.Remove(goServiceUpdatePath(dir)); clearErr != nil {
		return ServiceIdentity{}, fmt.Errorf("new service failed: %w; restored the previous binary and service; clear the update record: %w", err, clearErr)
	}
	return ServiceIdentity{}, fmt.Errorf("new service failed: %w; restored the previous binary and service; see %s", err, logPath)
}

func rollBackUpdateExecutable(dir string, update goServiceUpdate) error {
	lock, err := acquireServiceLock(dir, unix.O_CREAT)
	if err != nil {
		return fmt.Errorf("cannot reserve the shared service for rollback: %w", err)
	}
	defer lock.Close()
	if err := noCoordinatorPeer(context.Background(), dir); err != nil {
		return err
	}
	previous := update.Executable + ".previous"
	for path, expected := range map[string]executableFile{update.Executable: update.Candidate, previous: update.Previous} {
		current, err := updateExecutableFile(path)
		if err != nil {
			return err
		}
		if current != expected {
			return fmt.Errorf("%s changed during the update", path)
		}
	}
	return os.Rename(previous, update.Executable)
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
	conn, err := dialUpdateCoordinator(ctx, dir)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	return updateConnectionPID(conn)
}

func dialUpdateCoordinator(ctx context.Context, dir string) (*net.UnixConn, error) {
	path := socketPath(dir, coordinator)
	if err := checkPrivate(path, os.ModeSocket, 0600); err != nil {
		return nil, err
	}
	dialer := net.Dialer{Timeout: time.Second}
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	return conn.(*net.UnixConn), nil
}

func updateConnectionPID(conn *net.UnixConn) (int, error) {
	raw, err := conn.SyscallConn()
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

func noCoordinatorPeer(ctx context.Context, dir string) error {
	pid, err := coordinatorPeerPID(ctx, dir)
	switch {
	case errors.Is(err, os.ErrNotExist), errors.Is(err, syscall.ECONNREFUSED):
		return nil
	case err != nil:
		return err
	default:
		return fmt.Errorf("coordinator socket belongs to pid %d", pid)
	}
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

func restartUpdatedService(ctx context.Context, dir string, update goServiceUpdate, limit time.Duration) (ServiceIdentity, error) {
	// Complete the handover after installation, even if the caller cancels
	// the readiness check. The new service is detached from the updater.
	handover := context.WithoutCancel(ctx)
	if err := stopPreviousService(handover, dir, update); err != nil {
		return ServiceIdentity{}, unconfirmedGoService(dir, err)
	}
	var launched int
	var exited <-chan error
	if pid, err := updateServicePID(handover, dir, update.Executable); err == nil && pid == 0 {
		launched, exited, err = launchGoUpdateService(dir, update.Executable)
		if err != nil {
			return ServiceIdentity{}, err
		}
	}
	return confirmStartedService(ctx, dir, limit, launched, func(wantPID int) func(context.Context) (ServiceIdentity, error) {
		return update.probe(dir, wantPID)
	}, exited)
}

// anyLockHolder is the PID a readiness probe expects when whichever service
// holds the lock counts.
const anyLockHolder = 0

// confirmStartedService confirms the launched service. That start may have lost
// the service lock to one by another client; then it confirms the lock's holder
// within the same limit. probeFor returns the check for the service with wantPID.
func confirmStartedService(ctx context.Context, dir string, limit time.Duration, launched int, probeFor func(wantPID int) func(context.Context) (ServiceIdentity, error), exited <-chan error) (ServiceIdentity, error) {
	deadline := time.Now().Add(limit)
	identity, err := confirmGoServiceReadiness(ctx, dir, limit, launched, probeFor(launched), exited)
	var failed serviceStartFailure
	if errors.As(err, &failed) {
		if held, lockErr := serviceLockHeld(dir); lockErr == nil && held {
			return confirmGoServiceReadiness(ctx, dir, time.Until(deadline).Round(time.Millisecond), anyLockHolder, probeFor(anyLockHolder), nil)
		}
	}
	return identity, err
}

func stopPreviousService(ctx context.Context, dir string, update goServiceUpdate) error {
	if update.OldPID == 0 {
		return nil
	}
	pid, err := updateServicePID(ctx, dir, update.Executable)
	if errors.Is(err, errServiceTransition) {
		return waitForServiceShutdown(ctx, dir, update.OldPID)
	}
	if err != nil || pid != update.OldPID {
		return err
	}
	started, err := processgroup.LeaderStart(pid)
	if err != nil {
		return err
	}
	if started == 0 || started != update.oldStart {
		return fmt.Errorf("previous shared service pid %d changed before shutdown", pid)
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return waitForServiceShutdown(ctx, dir, pid)
}

func launchGoUpdateService(dir, executable string) (int, <-chan error, error) {
	logFile, err := os.OpenFile(filepath.Join(dir, "service.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return 0, nil, unconfirmedGoService(dir, fmt.Errorf("open the service log: %w", err))
	}
	defer logFile.Close()
	environment := append(serviceEnvironment(dir), stateDirectoryEnv+"="+dir)
	pid, exited, err := launchSharedService(dir, executable, environment, logFile, (*exec.Cmd).Start)
	if err != nil {
		return 0, nil, serviceStartFailure{err}
	}
	return pid, exited, nil
}

func (update goServiceUpdate) probe(dir string, launched int) func(context.Context) (ServiceIdentity, error) {
	return func(ctx context.Context) (ServiceIdentity, error) {
		client, pid, err := updateReadinessClient(ctx, dir, update.Executable, launched)
		if err != nil {
			return ServiceIdentity{}, err
		}
		if pid == update.OldPID {
			return ServiceIdentity{}, fmt.Errorf("previous shared service pid %d still answers", pid)
		}
		identity, err := client.ServiceIdentity(ctx)
		if err != nil {
			return ServiceIdentity{}, err
		}
		// Go installations report build metadata. BuildID is stamped only
		// by the checkout updater.
		if identity.PID != pid || identity.Build.Version == "" || identity.Build.Version == "unknown" || identity.Build != update.Build {
			return ServiceIdentity{}, fmt.Errorf("peer pid %d reported pid %d on %s; expected build %s", pid, identity.PID, identity.Build, update.Build)
		}
		return identity, nil
	}
}

// Tie the HTTP reply to the socket peer we checked against the service
// registration. A separate PID probe alone can race a replacement.
func updateReadinessClient(ctx context.Context, dir, executable string, launched int) (*Client, int, error) {
	pid, err := updateServicePID(ctx, dir, executable)
	if err != nil {
		return nil, 0, err
	}
	if pid == 0 {
		return nil, 0, errors.New("the coordinator socket could not be reached")
	}
	if launched != 0 && launched != pid {
		return nil, 0, fmt.Errorf("coordinator pid %d differs from launched pid %d", pid, launched)
	}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, err := dialUpdateCoordinator(ctx, dir)
			if err != nil {
				return nil, err
			}
			peer, err := updateConnectionPID(conn)
			if err == nil && peer == pid {
				return conn, nil
			}
			conn.Close()
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("coordinator changed from pid %d to %d during the readiness check", pid, peer)
		},
	}
	return &Client{http: &http.Client{Transport: transport}, actor: coordinator}, pid, nil
}

func confirmGoServiceReadiness(ctx context.Context, dir string, limit time.Duration, launched int, probe func(context.Context) (ServiceIdentity, error), exited <-chan error) (ServiceIdentity, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	var last error
	for ctx.Err() == nil {
		attempt, done := context.WithTimeout(ctx, 2*time.Second)
		identity, err := probe(attempt)
		if err == nil {
			err = attempt.Err()
		}
		done()
		if ctx.Err() != nil {
			break
		}
		select {
		case exit := <-exited:
			return ServiceIdentity{}, serviceStartFailure{fmt.Errorf("service pid %d exited before readiness was confirmed (%v)", launched, exit)}
		default:
		}
		if err == nil {
			return identity, nil
		}
		last = err
		select {
		case <-ctx.Done():
		case <-tick.C:
		case exit := <-exited:
			if ctx.Err() == nil {
				return ServiceIdentity{}, serviceStartFailure{fmt.Errorf("service pid %d exited before readiness was confirmed (%v)", launched, exit)}
			}
		}
	}
	if last == nil {
		last = ctx.Err()
	}
	detail := fmt.Errorf("inspection ended after at most %s (%v): %w", limit, last, ctx.Err())
	if launched != 0 {
		detail = fmt.Errorf("waiting for launched pid %d: %w", launched, detail)
	}
	return ServiceIdentity{}, unconfirmedGoService(dir, detail)
}

func unconfirmedGoService(dir string, cause error) error {
	return fmt.Errorf("shared service readiness unconfirmed: %w. See %s and run update again to check the existing start", cause, filepath.Join(dir, "service.log"))
}

// restorePreviousService starts the rolled back executable, or confirms the
// service a client has started on it meanwhile.
func restorePreviousService(ctx context.Context, dir, executable string, failed buildinfo.Build, limit time.Duration) error {
	pid, err := updateServicePID(ctx, dir, executable)
	var launched int
	var exited <-chan error
	switch {
	case errors.Is(err, errServiceTransition):
	case err != nil:
		return err
	case pid == 0:
		launched, exited, err = launchGoUpdateService(dir, executable)
		if err != nil {
			return err
		}
	}
	_, err = confirmStartedService(ctx, dir, limit, launched, func(wantPID int) func(context.Context) (ServiceIdentity, error) {
		return func(ctx context.Context) (ServiceIdentity, error) {
			client, pid, err := updateReadinessClient(ctx, dir, executable, wantPID)
			if err != nil {
				return ServiceIdentity{}, err
			}
			// Only a service another client started needs its build checked.
			// A previous build may predate the identity endpoint.
			if wantPID == anyLockHolder {
				identity, err := client.ServiceIdentity(ctx)
				switch {
				case errors.Is(err, ErrServiceBuildUnsupported):
				case err != nil:
					return ServiceIdentity{}, err
				case identity.Build == failed:
					return ServiceIdentity{}, fmt.Errorf("pid %d still runs the failed build %s", pid, failed)
				}
			}
			_, err = client.List(ctx, true)
			return ServiceIdentity{PID: pid}, err
		}
	}, exited)
	return err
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
