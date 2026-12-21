// Package doctor checks a Better Orchestrator setup and names the fix for
// every problem. It only reads: it registers nothing, restarts nothing and
// writes no file.
package doctor

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/signin"
)

// probeTimeout bounds every program doctor runs; waitDelay then bounds the wait
// for its output pipes after a kill, so a stuck child cannot hang doctor.
const (
	probeTimeout = signin.ProbeTimeout
	waitDelay    = signin.WaitDelay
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
	// PIDs lists the MCP processes of a build; set only on MCP build checks.
	PIDs []int `json:"pids,omitempty"`
}

// Report is the result of all checks.
type Report struct {
	OK     bool    `json:"ok"`
	Checks []Check `json:"checks"`
	// Reconnect says how each registered client loads new MCP tools.
	Reconnect string `json:"reconnect,omitempty"`
}

// Process describes a running process.
type Process struct {
	// Executable is the file the process runs; empty when unknown.
	Executable string
	// Args is the full command line.
	Args    string
	Started time.Time
	// Path is the PATH the process started with; empty when unknown.
	Path string
}

// Environment holds everything doctor reads from the machine, so tests can
// replace it.
type Environment struct {
	// Executable is the path of the running binary.
	Executable string
	Build      buildinfo.Build
	Offline    bool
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
	// CopilotWorkerSignedIn checks whether a Copilot CLI worker has a stored
	// login. Nil uses the worker sign-in probe from package signin.
	CopilotWorkerSignedIn func(ctx context.Context, binary string) error
	// History reads the state directory the way a service start of this
	// build would, without writing; nil skips the check.
	History func(ctx context.Context) (local.HistoryReport, error)
	// Workers lists the running service's open workers without starting a
	// service; nil skips the check.
	Workers func(ctx context.Context) (core.WorkerList, error)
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
		Executable: executable, Build: buildinfo.Current(), Home: home, StateDir: stateDir, WorkDir: workDir,
		Getenv: os.Getenv, LookPath: exec.LookPath, Run: signin.RunCommand, Process: lookupProcess,
		History: func(ctx context.Context) (local.HistoryReport, error) { return local.CheckHistory(ctx, stateDir) },
		Workers: func(ctx context.Context) (core.WorkerList, error) { return local.RunningWorkers(ctx, stateDir) },
	}, nil
}

// Run performs every check. It changes nothing.
func Run(ctx context.Context, env Environment) Report {
	var checks []Check
	own, ownCheck := checkOwnBinary(env)
	checks = append(checks, ownCheck)
	if update := checkMain(ctx, env); update != nil {
		checks = append(checks, *update)
	}
	checks = append(checks, checkService(ctx, env, own))
	if path := checkServicePath(ctx, env); path != nil {
		checks = append(checks, *path)
	}
	if busy := checkBusyWorkers(ctx, env); busy != nil {
		checks = append(checks, *busy)
	}
	checks = append(checks, checkHistory(ctx, env)...)
	checks = append(checks, checkMCPBuilds(env)...)
	found := readRegistrations(env)
	checks = append(checks, checkRegistrations(env, own, found)...)
	checks = append(checks, checkRuntimes(ctx, env)...)

	report := Report{OK: true, Checks: checks, Reconnect: buildinfo.HarnessHints(found.harnesses())}
	for _, check := range checks {
		if check.Status == Fail {
			report.OK = false
		}
	}

	return report
}

// checkMCPBuilds reports one note per running MCP build with its process
// count. Processes of a build other than this binary's keep their old code
// until their session reconnects.
func checkMCPBuilds(env Environment) []Check {
	var order []buildinfo.Build
	pids := map[buildinfo.Build][]int{}
	for _, process := range local.RunningMCPBuilds(env.StateDir) {
		if _, seen := pids[process.Build]; !seen {
			order = append(order, process.Build)
		}
		pids[process.Build] = append(pids[process.Build], process.PID)
	}

	var checks []Check
	for i, build := range order {
		list := pids[build]
		slices.Sort(list)
		noun := "MCP processes"
		if len(list) == 1 {
			noun = "MCP process"
		}
		summary := fmt.Sprintf("%d %s run the current build (%s)", len(list), noun, build)
		if len(list) == 1 {
			summary = fmt.Sprintf("1 MCP process runs the current build (%s)", build)
		}
		if build != env.Build {
			summary = fmt.Sprintf("%d %s run another build than this doctor (%s). Their sessions must reconnect to use the current build (in Claude Code: /mcp → Reconnect)",
				len(list), noun, build)
			if len(list) == 1 {
				summary = fmt.Sprintf("1 MCP process runs another build than this doctor (%s). Its session must reconnect to use the current build (in Claude Code: /mcp → Reconnect)", build)
			}
		}
		checks = append(checks, Check{ID: "mcp-build-" + strconv.Itoa(i+1), Status: Note, Summary: summary, PIDs: list})
	}

	return checks
}

func checkMain(ctx context.Context, env Environment) *Check {
	if env.Offline || env.Build.Commit == "" {
		return nil
	}
	git, err := env.LookPath("git")
	if err != nil {
		return nil
	}

	args := []string{"ls-remote", buildinfo.Repository, buildinfo.MainRef}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	output, err := env.Run(ctx, []string{"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=true", "GIT_SSH_COMMAND=ssh -o BatchMode=yes"}, git, args...)
	fields := strings.Fields(output)
	if err != nil || len(fields) != 2 || fields[1] != buildinfo.MainRef {
		return nil
	}
	commit := fields[0]
	if decoded, err := hex.DecodeString(commit); err != nil || len(decoded) != 20 && len(decoded) != 32 {
		return nil
	}
	if strings.HasPrefix(commit, env.Build.Commit) {
		return nil
	}

	return &Check{ID: "main-build", Status: Note, Summary: fmt.Sprintf(
		"main is at %s, this build is %s; check with git %s",
		commit, env.Build.Commit, strings.Join(args, " "))}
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
	reconnect := r.Reconnect
	if reconnect == "" {
		reconnect = buildinfo.HarnessHints(nil)
	}
	if r.OK {
		fmt.Fprintln(out, "Everything needed is in place. After an MCP change, to load the new tools: "+reconnect)
	} else {
		fmt.Fprintln(out, "Something needed is missing. Run the fix commands above. After an MCP change, to load the new tools: "+reconnect)
	}
}

func checkOwnBinary(env Environment) (string, Check) {
	path, err := filepath.EvalSymlinks(env.Executable)
	if err != nil {
		return env.Executable, Check{
			ID: "binary", Status: Fail, Summary: "binary " + env.Executable + ": cannot be read: " + err.Error(),
			Fix: "GOPROXY=direct go install " + buildinfo.InstallMain,
		}
	}

	return path, Check{ID: "binary", Status: OK, Summary: fmt.Sprintf("binary %s (%s)", path, env.Build)}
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
	const stopAdvice = "; run `better-orchestrator ps` first and stop it only when no worker is busy. Older MCP processes need one CLI command (`better-orchestrator list`) to start the service again. Recent MCP processes can recover on their next tool call when they use the recorded binary path"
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

// checkServicePath names the entries of the running service's PATH that its
// workers do not get. The service inherits PATH from what started it, for
// example a Claude Code session with a directory of its own in front.
func checkServicePath(ctx context.Context, env Environment) *Check {
	data, err := os.ReadFile(local.ServicePIDPath(env.StateDir))
	if err != nil {
		return nil
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return nil
	}
	process, err := env.Process(ctx, pid)
	if err != nil || !isServe(process.Args) {
		return nil
	}
	_, removed := sandbox.RemoveClaudePathEntries(process.Path, env.Home)
	if len(removed) == 0 {
		return nil
	}
	return &Check{ID: "service-path", Status: Note,
		Summary: "the shared service's PATH holds " + strings.Join(removed, ", ") + ", where no worker may run a program; workers do not get it"}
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

	// ps e shows the environment of the user's own processes behind the
	// arguments, separated by spaces only.
	if environment, err := output("ps", "eww", "-p", id, "-o", "command="); err == nil {
		process.Path = pathVariable(environment)
	}

	return process, nil
}

var pathPattern = regexp.MustCompile(` PATH=(.*?)(?: [A-Za-z_][A-Za-z0-9_]*=|$)`)

// pathVariable finds PATH in what ps e prints. Its entries can hold spaces.
func pathVariable(environment string) string {
	if match := pathPattern.FindStringSubmatch(environment); match != nil {
		return match[1]
	}
	return ""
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
