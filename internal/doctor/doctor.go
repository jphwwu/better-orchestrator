// Package doctor checks a Better Orchestrator setup and names the fix for
// every problem. It only reads: it registers nothing, restarts nothing and
// writes no file.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilotquota"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// probeTimeout bounds every program doctor runs; waitDelay then bounds the wait
// for its output pipes after a kill, so a stuck child cannot hang doctor.
const (
	probeTimeout = 15 * time.Second
	waitDelay    = 2 * time.Second
)

// Status is the outcome of one check.
type Status string

const (
	// OK means the check passed.
	OK Status = "ok"
	// Fail means something needed is wrong; the report carries a fix.
	Fail Status = "fail"
	// Note means something optional or informational; it never fails the run.
	Note Status = "note"
)

// Check is one line of the report.
type Check struct {
	ID      string `json:"id"`
	Status  Status `json:"status"`
	Summary string `json:"summary"`
	// Fix is the command that repairs a failed check. Doctor never runs it.
	Fix string `json:"fix,omitempty"`
}

// Report is the result of all checks.
type Report struct {
	OK     bool    `json:"ok"`
	Checks []Check `json:"checks"`
}

// Process describes a running process.
type Process struct {
	// Executable is the file the process runs; empty when unknown.
	Executable string
	// Args is the full command line.
	Args    string
	Started time.Time
}

// Environment holds everything doctor reads from the machine, so tests can
// replace it.
type Environment struct {
	// Executable is the path of the running binary.
	Executable string
	Version    string
	Home       string
	StateDir   string
	// WorkDir is where a project .mcp.json and a local-scope registration of
	// Claude Code are looked up.
	WorkDir  string
	Getenv   func(string) string
	LookPath func(string) (string, error)
	// Run runs a program with extra environment entries and returns its
	// standard output.
	Run func(ctx context.Context, env []string, name string, args ...string) (string, error)
	// Process looks up a process; an error means it is not running.
	Process func(ctx context.Context, pid int) (Process, error)
	// CopilotSignedIn asks the Copilot CLI whether it is signed in; nil skips
	// the question.
	CopilotSignedIn func(ctx context.Context, binary string) error
}

// DefaultEnvironment reads the real machine. stateDir is the shared
// service's state directory.
func DefaultEnvironment(stateDir string) (Environment, error) {
	executable, err := os.Executable()
	if err != nil {
		return Environment{}, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Environment{}, err
	}
	workDir, _ := os.Getwd()

	return Environment{
		Executable: executable, Version: buildVersion(), Home: home, StateDir: stateDir, WorkDir: workDir,
		Getenv: os.Getenv, LookPath: exec.LookPath, Run: runCommand, Process: lookupProcess,
		CopilotSignedIn: copilotquota.SignedIn,
	}, nil
}

func buildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	version := info.Main.Version
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			version += " " + setting.Value[:min(12, len(setting.Value))]
		case "vcs.modified":
			if setting.Value == "true" {
				version += " (modified)"
			}
		}
	}

	return strings.TrimSpace(version)
}

func runCommand(ctx context.Context, env []string, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	command := exec.CommandContext(ctx, name, args...)
	command.WaitDelay = waitDelay
	command.Env = append(os.Environ(), env...)
	output, err := command.Output()

	return string(output), err
}

// Run performs every check. It changes nothing.
func Run(ctx context.Context, env Environment) Report {
	var checks []Check
	own, ownCheck := checkOwnBinary(env)
	checks = append(checks, ownCheck)
	checks = append(checks, checkService(ctx, env, own))
	checks = append(checks, checkRegistrations(env, own)...)
	checks = append(checks, checkRuntimes(ctx, env)...)
	checks = append(checks, checkCopilot(ctx, env))

	report := Report{OK: true, Checks: checks}
	for _, check := range checks {
		if check.Status == Fail {
			report.OK = false
		}
	}

	return report
}

// Write prints the report as one line per check, with the fix under a failed
// one.
func (r Report) Write(out io.Writer) {
	for _, check := range r.Checks {
		mark := map[Status]string{OK: "✓", Fail: "✗", Note: "·"}[check.Status]
		fmt.Fprintf(out, "%s %s\n", mark, check.Summary)
		if check.Fix != "" {
			fmt.Fprintf(out, "    fix: %s\n", check.Fix)
		}
	}
	if r.OK {
		fmt.Fprintln(out, "Everything needed is in place. After any change, restart the client: a running session does not pick up new MCP tools.")
	} else {
		fmt.Fprintln(out, "Something needed is missing. Run the fix commands above, then restart the client: a running session does not pick up new MCP tools.")
	}
}

func checkOwnBinary(env Environment) (string, Check) {
	path, err := filepath.EvalSymlinks(env.Executable)
	if err != nil {
		return env.Executable, Check{
			ID: "binary", Status: Fail, Summary: "binary " + env.Executable + ": cannot be read: " + err.Error(),
			Fix: "go install github.com/jphwwu/better-orchestrator/cmd/better-orchestrator@latest",
		}
	}

	return path, Check{ID: "binary", Status: OK, Summary: fmt.Sprintf("binary %s (version %s)", path, env.Version)}
}

func checkService(ctx context.Context, env Environment, own string) Check {
	pidFile := local.ServicePIDPath(env.StateDir)
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return Check{ID: "service", Status: OK, Summary: "shared service: not running; it starts on first use"}
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return Check{ID: "service", Status: OK, Summary: "shared service: not running (unreadable " + pidFile + "); it starts on first use"}
	}
	process, err := env.Process(ctx, pid)
	if err != nil || !isServe(process.Args) {
		return Check{ID: "service", Status: OK, Summary: fmt.Sprintf("shared service: not running (stale pid %d); it starts on first use", pid)}
	}

	// The fix is one pasteable command. The warning belongs to the message: the
	// next command starts the service on this build, but stopping it
	// interrupts a busy worker.
	restart := fmt.Sprintf("kill %d", pid)
	const stopAdvice = "; run `better-orchestrator ps` first and stop it only when no worker is busy, the next command starts it on this build, and running MCP processes recover on their next call without restarting their session"
	check := func(status Status, text, fix string) Check {
		if fix != "" {
			text += stopAdvice
		}
		return Check{ID: "service", Status: status, Summary: fmt.Sprintf("shared service: pid %d %s", pid, text), Fix: fix}
	}

	if process.Executable == "" {
		return check(Note, "is running; its executable path could not be read, so its build is not compared", "")
	}
	running, err := filepath.EvalSymlinks(process.Executable)
	if err != nil {
		running = process.Executable
	}
	if running != own {
		same, err := sameContent(running, own)
		switch {
		case err != nil:
			// A healthy service must not fail doctor because a file is unreadable.
			return check(Note, "runs "+running+", which cannot be compared with this binary: "+err.Error(), "")
		case !same:
			return check(Fail, "runs another build ("+running+"); doctor runs "+own, restart)
		}
	} else if info, err := os.Stat(own); err == nil && !process.Started.IsZero() && info.ModTime().After(process.Started.Add(2*time.Second)) {
		return check(Fail, "runs an older build of "+running+": the binary changed after the service started; doctor runs "+own, restart)
	}

	return check(OK, "runs this build ("+running+")", "")
}

func isServe(args string) bool {
	fields := strings.Fields(args)

	return len(fields) > 0 && fields[len(fields)-1] == "serve"
}

func sameContent(a, b string) (bool, error) {
	left, err := os.ReadFile(a)
	if err != nil {
		return false, err
	}
	right, err := os.ReadFile(b)
	if err != nil {
		return false, err
	}

	return string(left) == string(right), nil
}

func lookupProcess(ctx context.Context, pid int) (Process, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	id := strconv.Itoa(pid)
	output := func(name string, args ...string) (string, error) {
		command := exec.CommandContext(ctx, name, args...)
		command.WaitDelay = waitDelay
		data, err := command.Output()

		return strings.TrimSpace(string(data)), err
	}

	args, err := output("ps", "-p", id, "-o", "args=")
	if err != nil || args == "" {
		return Process{}, errors.New("no such process")
	}
	process := Process{Args: args}
	process.Executable = executablePath(id, output)

	// lstart reads like "Mon Jan  2 15:04:05 2006" in local time.
	if started, err := output("ps", "-p", id, "-o", "lstart="); err == nil {
		process.Started, _ = time.ParseInLocation("Mon Jan _2 15:04:05 2006", started, time.Local)
	}

	return process, nil
}

// executablePath finds the file a process runs: /proc on Linux, otherwise the
// text mapping that lsof lists first, which is the executable on macOS. ps
// comm= is the last resort and only counts when it is an absolute path.
func executablePath(id string, output func(string, ...string) (string, error)) string {
	if target, err := os.Readlink("/proc/" + id + "/exe"); err == nil {
		return target
	}
	if listing, err := output("lsof", "-a", "-p", id, "-d", "txt", "-Fn"); err == nil {
		for _, line := range strings.Split(listing, "\n") {
			if path, ok := strings.CutPrefix(line, "n"); ok && filepath.IsAbs(path) {
				return path
			}
		}
	}
	if comm, err := output("ps", "-p", id, "-o", "comm="); err == nil && filepath.IsAbs(comm) {
		return comm
	}

	return ""
}
