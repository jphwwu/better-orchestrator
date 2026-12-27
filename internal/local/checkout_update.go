package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Checkout builds may need to restore a large history before serving HTTP.
// The bound applies only to inspection, never to the service process.
const checkoutReadinessLimit = 2 * time.Minute

// ActivateCheckoutBuild installs the signed candidate running this command.
// It leaves a service restoring history alive, even if inspection times out.
func ActivateCheckoutBuild(ctx context.Context, installed string, wait bool, out io.Writer, checkHistory func(context.Context, io.Writer) error) error {
	candidate, err := resolvedExecutable()
	if err != nil {
		return err
	}
	dir, err := StateDirectory()
	if err != nil {
		return err
	}
	if checkoutBuildID == "" {
		return errors.New("the checkout candidate has no build ID")
	}
	return activateCheckoutBuild(ctx, dir, candidate, installed, checkoutBuildID, wait, checkoutReadinessLimit, out, checkHistory)
}

func activateCheckoutBuild(ctx context.Context, dir, candidate, installed, buildID string, wait bool, limit time.Duration, out io.Writer, checkHistory func(context.Context, io.Writer) error) error {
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
	servicePID := func(ctx context.Context) (int, error) {
		return updateServicePID(ctx, dir, installed)
	}
	oldPID, serviceErr := servicePID(ctx)
	same := sameCheckoutBuild(ctx, candidate, installed)
	if err := ctx.Err(); err != nil {
		return err
	}
	if serviceErr != nil && !errors.Is(serviceErr, errServiceTransition) {
		return serviceErr
	}
	if same && (oldPID != 0 || serviceErr != nil) {
		if serviceErr != nil {
			return confirmCheckoutReadiness(ctx, dir, client, servicePID, 0, buildID, limit, nil, out)
		}
		probe, cancel := context.WithTimeout(ctx, limit)
		identity, err := updateServiceIdentity(probe, client)
		deadline, _ := probe.Deadline()
		cancel()
		if err := ctx.Err(); err != nil {
			return err
		}
		switch {
		case err == nil && identity.BuildID == buildID && identity.PID == oldPID:
			return reportReadiness(out, oldPID, "The service (pid %d) already runs the current build.\n", oldPID)
		case err == nil && identity.PID != oldPID:
			return errors.New("shared service changed while checking its build; run the update again")
		case err != nil && !errors.Is(err, ErrServiceBuildUnsupported):
			// A repeat invocation after a timeout joins the existing start.
			return confirmCheckoutReadiness(ctx, dir, client, servicePID, oldPID, buildID, time.Until(deadline), nil, out)
		}
	}
	if serviceErr != nil {
		return serviceErr
	}

	fmt.Fprintln(out, "== Check that the new build restores the history")
	checked := time.Now()
	historyErr := checkHistory(ctx, out)
	if err := ctx.Err(); err != nil {
		return err
	}
	if historyErr != nil {
		return fmt.Errorf("not restarted; the new build cannot restore the history in %s. The installed binary and the running service stay as they are", dir)
	}
	fmt.Fprintf(out, "History check completed in %s.\n", time.Since(checked).Round(time.Millisecond))

	pid, err := waitForIdleService(ctx, client, servicePID, wait, time.Now().Add(updateWaitLimit))
	if err != nil {
		return err
	}
	var logFile *os.File
	if pid != 0 {
		logPath := filepath.Join(dir, "service.log")
		logFile, err = os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return fmt.Errorf("open service log: %w", err)
		}
		defer logFile.Close()
		current, err := servicePID(ctx)
		if err != nil || current != pid {
			if err := ctx.Err(); err != nil {
				return err
			}
			return errors.New("shared service changed while checking workers; run the update again")
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if pid == 0 {
		// Do not race an autostart between the idle check and the swap.
		// An existing lock holder may have opened the previous binary.
		idle, err := reserveIdleService(dir)
		if err != nil {
			return fmt.Errorf("readiness unconfirmed: cannot reserve the idle service for update: %w; run the update again", err)
		}
		defer idle.Close()
	}
	if !same {
		if err := os.Rename(candidate, installed); err != nil {
			return fmt.Errorf("install checkout build: %w", err)
		}
	}
	if pid == 0 {
		// A start that loaded the previous binary and has not taken the lock
		// yet is invisible here, so no build is named for it.
		_, err := fmt.Fprintln(out, "No shared service ran, so none was restarted. A command that starts one from now on runs the new build. A start already under way may still run the previous build; run the update again to check.")
		if err != nil {
			return fmt.Errorf("the new build is installed, but the outcome could not be delivered: %w. Run the update again to check it", err)
		}
		return nil
	}

	fmt.Fprintf(out, "== Restart the shared service (pid %d)\n", pid)
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("stop the old service: %w", err)
	}
	// Once the stop is sent, finish the handoff even if readiness inspection
	// has been cancelled. The shutdown wait still has its own deadline.
	if err := waitForServiceShutdown(context.WithoutCancel(ctx), dir, pid); err != nil {
		return err
	}
	active, err := serviceLockHeld(dir)
	if err != nil {
		return err
	}
	expectedPID := 0
	var exited <-chan error
	if !active {
		expectedPID, exited, err = launchSharedService(dir, installed, serviceEnvironment(dir), logFile, (*exec.Cmd).Start)
		if err != nil {
			return err
		}
	}
	return confirmCheckoutReadiness(ctx, dir, client, servicePID, expectedPID, buildID, limit, exited, out)
}

func sameCheckoutBuild(ctx context.Context, first, second string) bool {
	if runtime.GOOS != "darwin" {
		return exec.CommandContext(ctx, "cmp", "-s", first, second).Run() == nil
	}
	codeHash := func(path string) string {
		output, err := exec.CommandContext(ctx, "codesign", "-d", "-vvv", path).CombinedOutput()
		if err == nil {
			for line := range strings.SplitSeq(string(output), "\n") {
				if hash, ok := strings.CutPrefix(line, "CDHash="); ok {
					return hash
				}
			}
		}
		return ""
	}
	hash := codeHash(first)
	return hash != "" && hash == codeHash(second)
}

// The caller reads success from the exit status, so a confirmation that
// cannot be written is a failure. The service is left as it is.
func reportReadiness(out io.Writer, pid int, format string, args ...any) error {
	if _, err := fmt.Fprintf(out, format, args...); err != nil {
		return fmt.Errorf("pid %d is ready, but the confirmation could not be delivered: %w. Run the update again to check it", pid, err)
	}
	return nil
}

func confirmCheckoutReadiness(ctx context.Context, dir string, client *Client, servicePID func(context.Context) (int, error), expectedPID int, buildID string, limit time.Duration, exited <-chan error, out io.Writer) error {
	began := time.Now()
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	var last error
	for {
		identity, err := updateServiceIdentity(ctx, client)
		if err == nil {
			switch {
			case identity.BuildID != buildID || identity.PID <= 0:
				err = fmt.Errorf("pid %d replied with build ID %q, expected %q", identity.PID, identity.BuildID, buildID)
			case expectedPID != 0 && identity.PID != expectedPID:
				err = fmt.Errorf("pid %d replied, expected pid %d", identity.PID, expectedPID)
			case expectedPID == 0:
				var peer int
				peer, err = servicePID(ctx)
				if err == nil && peer != identity.PID {
					err = fmt.Errorf("shared service changed from pid %d to %d during the readiness check", identity.PID, peer)
				}
			}
		}
		var exitErr error
		if err == nil && ctx.Err() == nil {
			select {
			case exitErr = <-exited:
			default:
				return reportReadiness(out, identity.PID, "The service runs the new build (pid %d). Readiness confirmed in %s. Reopen open TUIs if they do not reconnect.\n",
					identity.PID, time.Since(began).Round(time.Millisecond))
			}
		} else {
			// Keep an informative mismatch if the final request itself timed out.
			if ctx.Err() == nil || last == nil {
				switch {
				case err == nil:
					last = ctx.Err()
				case errors.Is(err, errUnreachable):
					last = errors.New("the coordinator socket could not be reached")
				case errors.Is(err, context.DeadlineExceeded):
					last = errors.New("the service did not answer the identity request")
				default:
					last = err
				}
			}
			select {
			case exitErr = <-exited:
			case <-ctx.Done():
				return fmt.Errorf("readiness unconfirmed after %s (%v): %w. Any service still running was left in place; see service.log and run the update again to check it",
					time.Since(began).Round(time.Millisecond), last, ctx.Err())
			case <-tick.C:
				continue
			}
		}

		// The launched child may have lost the service lock to an autostart.
		// Check the winner's build and socket peer within the original deadline.
		active, err := serviceLockHeld(dir)
		if err != nil {
			return fmt.Errorf("readiness unconfirmed after the new service exited: check the service lock: %w", err)
		}
		if !active {
			if exitErr == nil {
				return errors.New("readiness unconfirmed; the new service exited. See service.log")
			}
			return fmt.Errorf("readiness unconfirmed; the new service exited (%w). See service.log", exitErr)
		}
		expectedPID, exited = 0, nil
	}
}
