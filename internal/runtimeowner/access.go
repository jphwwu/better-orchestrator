package runtimeowner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// A diagnostic counts only if both observations associate its exact bytes
// with the same pair of file systems. Other platforms have no exceptions.
type mountPair struct {
	local, remote [2]int32
}
type mountWarnings map[string]mountPair

var (
	errDirectoryBusy    = errors.New("lsof reported possible use of the private directory; close open files or leave the directory and let cleanup retry")
	errTargetAccess     = errors.New("cannot verify the recorded directory; check its identity and read access before cleanup retries")
	errListingUncertain = errors.New("inconclusive open file check; inspect the local lsof +D output and let cleanup retry")
)

var checkTemporaryAccess = func(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	binary := "/usr/sbin/lsof"
	if runtime.GOOS == "linux" {
		binary = "/usr/bin/lsof"
	}
	command := exec.CommandContext(ctx, binary, "-nP", "-F", "p", "+D", path)
	return checkListing(ctx, path, command, unrelatedMountWarnings)
}

// lsof exits with status one both for an empty selection and for errors.
// Never log the listing, stderr or an exec error: each can include private paths.
func checkListing(ctx context.Context, path string, command *exec.Cmd, warnings func(string) mountWarnings) error {
	id, err := identify(path)
	if err != nil {
		return errTargetAccess
	}
	before := warnings(path)
	targetErrors := []string{
		"lsof: WARNING: can't opendir(" + path + "): Permission denied\n",
		"lsof: WARNING: can't opendir(" + path + "): Operation not permitted\n",
		"lsof: WARNING: can't stat(" + path + "): Permission denied\n",
		"lsof: WARNING: can't stat(" + path + "): No such file or directory\n",
		"lsof: WARNING: not a directory: " + path + "\n",
	}
	// A target access failure can follow the mount warning. Neither it
	// nor any unfamiliar output can authorize cleanup.
	var mountLimit, targetLimit int
	for message := range before {
		mountLimit = max(mountLimit, len(message))
	}
	for _, message := range targetErrors {
		targetLimit = max(targetLimit, len(message))
	}
	hits, diagnostics, err := readListing(ctx, command, mountLimit+targetLimit)
	if interrupted := ctx.Err(); interrupted != nil {
		return fmt.Errorf("open file check interrupted; let cleanup retry: %w", interrupted)
	}
	var exit *exec.ExitError
	if hits {
		return errDirectoryBusy
	}
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return errListingUncertain
	}
	if current, err := identify(path); err != nil || current != id {
		return errTargetAccess
	}
	if diagnostics != "" {
		for _, message := range targetErrors {
			if prefix, ok := strings.CutSuffix(diagnostics, message); ok {
				if _, known := before[prefix]; prefix == "" || known {
					return errTargetAccess
				}
			}
		}
		pair, ok := before[diagnostics]
		current, present := warnings(path)[diagnostics]
		if !ok || !present || current != pair {
			return errListingUncertain
		}
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return ctx.Err()
}

// An ExitError from Cmd.Run can hide a pipe read error. Require EOF on
// both pipes, even if a child inherits one after the command has exited.
func readListing(ctx context.Context, command *exec.Cmd, limit int) (bool, string, error) {
	stdout, err := command.StdoutPipe()
	if err != nil {
		return false, "", err
	}
	stderr, err := command.StderrPipe()
	if err != nil {
		stdout.Close()
		command.Stdout.(io.Closer).Close()
		return false, "", err
	}
	if err := command.Start(); err != nil {
		return false, "", err
	}
	defer context.AfterFunc(ctx, func() {
		stdout.Close()
		stderr.Close()
	})()
	done := make(chan struct{})
	var hits int64
	var readErr error
	go func() {
		hits, readErr = io.Copy(io.Discard, stdout)
		close(done)
	}()
	// Retain one byte beyond the longest recognized message so no prefix
	// can pass for a complete response. Still drain the pipe to EOF.
	diagnostics, err := io.ReadAll(io.LimitReader(stderr, int64(limit)+1))
	if err == nil {
		_, err = io.Copy(io.Discard, stderr)
	}
	<-done
	status := command.Wait()
	if err != nil || readErr != nil {
		return false, "", errListingUncertain
	}
	return hits != 0, string(diagnostics), status
}
