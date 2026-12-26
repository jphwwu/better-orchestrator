package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// HostTimeout bounds a command in the host sandbox unless the caller sets
// its own limit. Builds and tests take longer than Git (RunTimeout).
const HostTimeout = 30 * time.Minute

// HostOutputLimit caps the output a command in the host sandbox returns
// unless the caller sets its own limit.
const HostOutputLimit = 1 << 20

// HostCommand is a worker's shell command that Better Orchestrator runs
// itself in the host sandbox, instead of the runtime (ADR 0009).
type HostCommand struct {
	// Command is the shell command line; zsh runs it without startup files.
	Command string
	// Worktree is the worker's worktree, the working directory unless Dir
	// names one inside it.
	Worktree string
	// Dir, if set, is the working directory; it must resolve inside the
	// worktree.
	Dir string
	// TempDir is the worker's private temporary directory (TMPDIR).
	TempDir PrivateDir
	// CacheDir is the worker's private cache directory (the Go build cache
	// and the Clang module cache live below it).
	CacheDir PrivateDir
	// CommonGitDir is the repository's shared Git directory, readable but
	// not writable. It may be empty.
	CommonGitDir string
	// ReadPaths are the worker's read paths, directories outside the
	// worktree that are readable but not writable.
	ReadPaths []string
	// StateDirectories are the service's state directories, which no
	// dependency cache may lead into (DependencyCaches).
	StateDirectories []string
	// EnvFile, if set, is the worker's env file as ResolveEnvFile returned
	// it. RunCommand reads it for this command, sets its variables, masks
	// their values in the output and keeps the file itself unreadable.
	EnvFile string
	// MaskOutput passes the exact values read for this run to a runtime
	// that also filters its own session export, even after file rotation.
	MaskOutput func([]string)
	// LocalhostPorts are the TCP ports on localhost the command may
	// connect to; the network stays closed otherwise.
	LocalhostPorts []int

	// Timeout and OutputLimit replace HostTimeout and HostOutputLimit if
	// they are positive. The limit counts stdout and stderr together.
	Timeout     time.Duration
	OutputLimit int

	// Stdout and Stderr, if set, receive the output as it arrives, within
	// the output limit. They are called from other goroutines.
	Stdout, Stderr io.Writer

	// argv, if set, is run directly instead of Command through zsh
	// (RunDependencyCacheCommand).
	argv []string
	// killAtLimit ends the command once its output reaches the limit, so
	// an endless output (an archive that unpacks without end) stops there.
	killAtLimit bool
}

// CommandRun is the outcome of RunCommand.
type CommandRun struct {
	Stdout, Stderr string
	// ExitCode is the shell's exit status, 128 plus the signal number if a
	// signal ended it.
	ExitCode int
	// Truncated says that the output reached the limit; the stream that
	// reached it ends with a notice.
	Truncated bool
	// TimedOut and Canceled say why Better Orchestrator ended the command.
	TimedOut, Canceled bool

	// Denials are the operations Seatbelt denied the command and reported,
	// at most maxDenials of them; DenialsOmitted counts the rest. Seatbelt
	// does not report every denial, so an empty list does not prove that
	// nothing was denied (docs/worktree-commands.md, Host sandbox).
	Denials        []Denial
	DenialsOmitted int
	// DenialsIncomplete says that the system log did not confirm that it
	// delivered every report in time.
	DenialsIncomplete bool

	// LocalhostPorts are the localhost ports the command could reach.
	LocalhostPorts []int
}

// RunCommand runs command in the host sandbox: without network, Unix
// sockets included except a JVM's attach socket in the private temporary
// directory (jvmAttachRules); reading only the worktree, the private
// directories, the shared Git directory, system and toolchain resources and
// the Go, SwiftPM and Maven caches (which can hold private modules); writing only
// the worktree and the private directories; without the iOS Simulator,
// LaunchServices, Apple Events or launchd jobs; and under the worker Git
// rules (WorkerGitRules). It runs in its own session and process group.
// Cancellation and the timeout kill the group, and so does the command's
// end, together with every process that left the group but kept the
// sandbox. A denial does not stop the command; its exit status and output
// are reported with the denials.
//
// SwiftPM sandboxes its manifests and plugins itself, which macOS does not
// allow inside a sandbox: swift build and swift test need
// --disable-sandbox here, and HostReport tells the model so. The runtime's
// own sandbox cannot nest one either, so the failure is no reason to ask.
func RunCommand(ctx context.Context, command HostCommand) (CommandRun, error) {
	return runHostCommand(ctx, command, hostProfile, nil)
}

// runHostCommand runs command in the profile build returns; prepare, if
// set, completes the paths before the run.
func runHostCommand(ctx context.Context, command HostCommand, build func(hostPaths, string) (string, error),
	prepare func(*hostPaths) error) (CommandRun, error) {
	if runtime.GOOS != "darwin" {
		return CommandRun{}, errors.New("the host sandbox requires macOS")
	}
	if strings.TrimSpace(command.Command) == "" {
		return CommandRun{}, errors.New("the command is empty")
	}
	paths, err := resolveHostPaths(command)
	if err != nil {
		return CommandRun{}, err
	}
	if err := paths.addEnvFile(command.EnvFile); err != nil {
		return CommandRun{}, err
	}
	if command.MaskOutput != nil && paths.masker != nil {
		command.MaskOutput(paths.masker.Values())
	}
	if paths.ports, err = checkedPorts(command.LocalhostPorts); err != nil {
		return CommandRun{}, err
	}
	if prepare != nil {
		if err := prepare(&paths); err != nil {
			return CommandRun{}, err
		}
	}
	run, err := runInHostProfile(ctx, command, paths, build)
	run.LocalhostPorts = paths.ports
	return run, err
}

// addEnvFile reads the env file for one run: its variables join the
// environment, and its values the masker.
func (p *hostPaths) addEnvFile(path string) error {
	if path == "" {
		return nil
	}
	contents, err := LoadEnvFile(path, EnvFileRules{StateDirectories: p.state, Refused: []RefusedDirectory{
		{Path: p.worktree, Reason: "it is inside the worker's worktree, which the worker can write"},
		{Path: p.temp, Reason: "it is in the worker's private temporary directory, which the worker can write"},
		{Path: p.cache, Reason: "it is in the worker's private cache directory, which the worker can write"},
	}})
	if err != nil {
		return err
	}
	p.envFile = path
	p.env = append(p.env, contents.Variables...)
	p.masker = contents.Masker()
	return nil
}

// ValidLocalhostPort reports whether port is a TCP port, 1 to 65535.
func ValidLocalhostPort(port int) bool {
	return port >= 1 && port <= 65535
}

// checkedPorts refuses a port outside 1 to 65535.
func checkedPorts(ports []int) ([]int, error) {
	for _, port := range ports {
		if !ValidLocalhostPort(port) {
			return nil, fmt.Errorf("localhost port %d is outside 1 to 65535", port)
		}
	}
	return slices.Clone(ports), nil
}

// runInHostProfile runs command with the profile build returns for paths.
// A read-only run (paths.readOnly) has no private directories of its own:
// its TMPDIR and cache are the run's process marker directory, and it gets
// no copy of the Maven settings.
func runInHostProfile(ctx context.Context, command HostCommand, paths hostPaths,
	build func(hostPaths, string) (string, error)) (CommandRun, error) {
	// Not in the user's temporary directory, which the profile hides.
	marker, err := os.MkdirTemp("/private/tmp", "bo-host-sandbox-")
	if err != nil {
		return CommandRun{}, err
	}
	defer os.RemoveAll(marker)
	if paths.marker, err = filepath.EvalSymlinks(marker); err != nil {
		return CommandRun{}, err
	}
	probe := filepath.Join(paths.marker, "probe")
	for _, dir := range []string{"run", "protected"} {
		if err := os.Mkdir(filepath.Join(paths.marker, dir), 0700); err != nil {
			return CommandRun{}, err
		}
	}
	if err := os.WriteFile(probe, nil, 0600); err != nil {
		return CommandRun{}, err
	}
	if paths.readOnly {
		paths.temp = filepath.Join(paths.marker, "run")
		paths.cache = paths.temp
		paths.env = hostEnvironment(paths)
	} else {
		// The marker directory is readable only where the profile names it
		// and writable only in run, so the settings copy cannot be replaced.
		paths.mavenSettings = writeMavenSettings(paths.home, paths.marker)
		paths.env = append(paths.env, mavenEnvironment(paths.mavenSettings)...)
	}

	tag, err := denialTag()
	if err != nil {
		return CommandRun{}, err
	}
	profile, err := build(paths, tag)
	if err != nil {
		return CommandRun{}, err
	}

	log, err := startDenialLog(tag, probe)
	if err != nil {
		return CommandRun{}, err
	}
	if err := log.sync(10 * time.Second); err != nil {
		log.stop()
		return CommandRun{}, fmt.Errorf("observe Seatbelt denials: %w", err)
	}

	run, err := runSandboxed(ctx, command, paths, profile)
	if log.sync(5*time.Second) != nil {
		run.DenialsIncomplete = true
	}
	run.Denials, run.DenialsOmitted = log.stop()
	for i := range run.Denials {
		run.Denials[i].Process = paths.masker.Mask(run.Denials[i].Process)
		run.Denials[i].Target = paths.masker.Mask(run.Denials[i].Target)
	}
	return run, err
}

func denialTag() (string, error) {
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return "better-orchestrator-host-sandbox-" + hex.EncodeToString(random), nil
}

// runSandboxed runs the command and ends every process it leaves.
func runSandboxed(ctx context.Context, command HostCommand, paths hostPaths, profile string) (CommandRun, error) {
	if err := ctx.Err(); err != nil {
		return CommandRun{Canceled: true}, err
	}
	process := exec.Command(sandboxExecutable, "-p", profile, "/bin/zsh", "-f", "-c", command.Command)
	if len(command.argv) != 0 {
		process = exec.Command(sandboxExecutable, append([]string{"-p", profile}, command.argv...)...)
	}
	process.Dir = paths.dir
	process.Env = paths.env
	// A new session also takes away the controlling terminal, the TUI's.
	process.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	limit := command.OutputLimit
	if limit <= 0 {
		limit = HostOutputLimit
	}
	budget := &outputBudget{left: limit, limit: limit, full: make(chan struct{})}
	var stdout, stderr strings.Builder
	// The values of the env file are masked before the output is kept or
	// passed on, also when a value is split across two writes.
	maskedStdout := paths.masker.Writer(budget.writer(&stdout, command.Stdout))
	maskedStderr := paths.masker.Writer(budget.writer(&stderr, command.Stderr))
	outputs, err := attachOutput(process, maskedStdout, maskedStderr)
	if err != nil {
		return CommandRun{}, err
	}
	if err := process.Start(); err != nil {
		outputs.close()
		return CommandRun{}, fmt.Errorf("start the host sandbox: %w", err)
	}
	outputs.started()

	timeout := command.Timeout
	if timeout <= 0 {
		timeout = HostTimeout
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	exited := make(chan error, 1)
	go func() { exited <- process.Wait() }()

	run := CommandRun{}
	group := process.Process.Pid
	select {
	case err = <-exited:
	case <-ctx.Done():
		run.Canceled = true
		_ = syscall.Kill(-group, syscall.SIGKILL)
		err = <-exited
	case <-timer.C:
		run.TimedOut = true
		_ = syscall.Kill(-group, syscall.SIGKILL)
		err = <-exited
	case <-budget.fullIf(command.killAtLimit):
		_ = syscall.Kill(-group, syscall.SIGKILL)
		err = <-exited
	}

	// Nothing of the command outlives it: its group, and processes that
	// left the group (setsid) but kept the sandbox.
	_ = syscall.Kill(-group, syscall.SIGKILL)
	var leftErr error
	if processes, markerErr := NewProcessMarker(filepath.Join(paths.marker, "run"), filepath.Join(paths.marker, "protected")); markerErr != nil {
		leftErr = markerErr
	} else if _, endErr := processes.EndProcesses(nil); endErr != nil {
		leftErr = fmt.Errorf("end the host sandbox's processes: %w", endErr)
	}
	outputs.wait(2 * time.Second)
	maskedStdout.Flush()
	maskedStderr.Flush()

	run.Stdout, run.Stderr, run.Truncated = stdout.String(), stderr.String(), budget.truncated
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		run.ExitCode = exitCode(exit)
	case err != nil:
		return run, errors.Join(err, leftErr)
	}
	return run, leftErr
}

// outputBudget limits the output of both streams together.
type outputBudget struct {
	mu          sync.Mutex
	left, limit int
	truncated   bool
	// full is closed when the output reaches the limit.
	full chan struct{}
}

// fullIf returns the channel closed at the limit, or nil, which never
// delivers, when the command keeps running past it.
func (b *outputBudget) fullIf(kill bool) <-chan struct{} {
	if !kill {
		return nil
	}
	return b.full
}

func (b *outputBudget) writer(kept *strings.Builder, live io.Writer) io.Writer {
	return writerFunc(func(data []byte) (int, error) {
		b.mu.Lock()
		defer b.mu.Unlock()

		part := data[:min(b.left, len(data))]
		b.left -= len(part)
		if len(part) < len(data) && !b.truncated {
			b.truncated = true
			close(b.full)
			part = append(part[:len(part):len(part)],
				fmt.Sprintf("\n[Better Orchestrator truncated the output at %d bytes.]\n", b.limit)...)
		}
		if len(part) > 0 {
			kept.Write(part)
			if live != nil {
				_, _ = live.Write(part)
			}
		}
		return len(data), nil
	})
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(data []byte) (int, error) { return f(data) }

func exitCode(exit *exec.ExitError) int {
	if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return exit.ExitCode()
}

// hostOutput copies the command's pipes. The command gets the write ends
// directly, so its exit does not wait for descendants that keep them open.
type hostOutput struct {
	readers, writers []*os.File
	done             sync.WaitGroup
}

func attachOutput(process *exec.Cmd, stdout, stderr io.Writer) (*hostOutput, error) {
	output := &hostOutput{}
	for _, sink := range []io.Writer{stdout, stderr} {
		reader, writer, err := os.Pipe()
		if err != nil {
			output.close()
			return nil, err
		}
		output.readers = append(output.readers, reader)
		output.writers = append(output.writers, writer)

		output.done.Add(1)
		go func() {
			defer output.done.Done()
			_, _ = io.Copy(sink, reader)
		}()
	}
	process.Stdout, process.Stderr = output.writers[0], output.writers[1]
	return output, nil
}

// started closes the parent's write ends, so the readers end with the last
// process that holds them.
func (o *hostOutput) started() {
	for _, writer := range o.writers {
		writer.Close()
	}
}

// wait waits for the readers, at most limit, and closes the read ends.
func (o *hostOutput) wait(limit time.Duration) {
	finished := make(chan struct{})
	go func() {
		o.done.Wait()
		close(finished)
	}()

	select {
	case <-finished:
	case <-time.After(limit):
	}
	for _, reader := range o.readers {
		reader.Close()
	}
	<-finished
}

func (o *hostOutput) close() {
	for _, file := range append(o.readers, o.writers...) {
		file.Close()
	}
}
