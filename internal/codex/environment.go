package codex

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

func (p WorkerPolicy) configureShell(config map[string]any, environment string) {
	variables := map[string]string{}
	if p == WorkspaceWrite {
		variables = workerShellEnvironment(environment)
	}

	// Apply the same PATH filter as the App Server before overriding its PATH.
	inherited, _ := sandbox.RemoveClaudePathEntries(os.Getenv("PATH"), "")
	if path := sandbox.PathWithDeveloperTools(inherited); path != inherited {
		// macOS login shells run path_helper, putting the xcrun shims back
		// ahead of the developer tools. The shims probe caches outside the sandbox.
		config["allow_login_shell"] = false
		variables["PATH"] = path
		// Direct clang invocations lack the SDK selected by Apple's launcher.
		if p == WorkspaceWrite && os.Getenv("SDKROOT") == "" {
			if sdk := sandbox.SDKRootWithDeveloperTools(inherited); sdk != "" {
				variables["SDKROOT"] = sdk
			}
		}
	}
	if len(variables) > 0 {
		config["shell_environment_policy"] = map[string]any{"set": variables}
	}
}

// workerEnvironment holds a Codex writing worker's temporary files and caches.
//
// Codex sets the same environment for every command, also for one the user
// allows to run outside the sandbox. Inside the sandbox the worker can write
// these directories, and tools trust their caches, so a command running
// outside must not use them. The variables therefore name a symbolic link,
// current, that Better Orchestrator points at sandbox normally and at
// escalated while an allowed command runs outside the sandbox. Only sandbox
// is a writable root; the link and escalated are out of the worker's reach,
// and a sandboxed write through the link fails while it points at escalated.
type workerEnvironment struct {
	base, sandbox, escalated string
	messageTemp              sandbox.PrivateDir

	mu      sync.Mutex
	outside map[string]bool // command items running outside the sandbox
	// attempt is the record of the App Server's start. A command outside the
	// sandbox is noted in it for good: its processes are found by no sandbox
	// once the App Server ended, so a later service cannot tell that they
	// ended unless the session confirmed it (runtimeowner.Record.Outside).
	attempt *runtimeowner.Attempt
}

func newWorkerEnvironment(checkout string) (*workerEnvironment, error) {
	created, err := os.MkdirTemp("", sandbox.RuntimeDirectoryPrefix+"codex-")
	if err != nil {
		return nil, fmt.Errorf("create the Codex worker's temporary directory: %w", err)
	}
	base, err := filepath.EvalSymlinks(created)
	if err == nil && (within(checkout, base) || within(base, checkout)) {
		err = errors.New("set TMPDIR outside the checkout to run a Codex writing worker")
	}

	e := &workerEnvironment{
		base: base, sandbox: filepath.Join(base, "sandbox"), escalated: filepath.Join(base, "escalated"),
		outside: make(map[string]bool),
	}
	if err == nil {
		e.messageTemp, err = sandbox.NewPrivateDir(e.sandbox)
	}
	if err == nil {
		err = os.Mkdir(e.escalated, 0700)
	}
	if err == nil {
		err = createWorkerCaches(e.sandbox, e.escalated)
	}
	if err == nil {
		err = e.point(e.sandbox)
	}
	if err != nil {
		_ = os.RemoveAll(created)
		return nil, err
	}
	return e, nil
}

func createWorkerCaches(roots ...string) error {
	for _, root := range roots {
		variables := workerShellEnvironment(root)
		for _, name := range []string{"GOCACHE", "CLANG_MODULE_CACHE_PATH"} {
			if err := os.Mkdir(variables[name], 0700); err != nil {
				return fmt.Errorf("create the Codex worker's %s directory: %w", name, err)
			}
		}
	}
	return nil
}

func workerShellEnvironment(root string) map[string]string {
	variables := map[string]string{
		// zsh adds a suffix to this file prefix when it needs a here-document.
		"TMPPREFIX": filepath.Join(root, "zsh"),
		// Swift's Clang importer and the Swift compiler use this cache too.
		"CLANG_MODULE_CACHE_PATH": filepath.Join(root, "clang-module-cache"),
	}
	for _, entry := range sandbox.CacheEnvironment(root) {
		name, value, _ := strings.Cut(entry, "=")
		variables[name] = value
	}
	return variables
}

// current is the path the command environment names.
func (e *workerEnvironment) current() string {
	return filepath.Join(e.base, "current")
}

// point replaces the link atomically.
func (e *workerEnvironment) point(target string) error {
	next := e.current() + ".next"
	_ = os.Remove(next)
	if err := os.Symlink(target, next); err != nil {
		return err
	}
	return os.Rename(next, e.current())
}

// escalate points the environment at escalated before the command item runs
// outside the sandbox.
func (e *workerEnvironment) escalate(itemID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.attempt != nil {
		if err := e.attempt.SetOutside(true); err != nil {
			return fmt.Errorf("note the command outside the sandbox: %w", err)
		}
	}
	if len(e.outside) == 0 {
		if err := e.point(e.escalated); err != nil {
			return err
		}
	}
	e.outside[itemID] = true
	return nil
}

// finish points the environment back at sandbox once no allowed command
// runs outside it anymore.
func (e *workerEnvironment) finish(itemID string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if !e.outside[itemID] {
		return
	}
	delete(e.outside, itemID)
	if len(e.outside) == 0 {
		// A failed switch leaves escalated current: sandboxed writes fail, which is safe.
		_ = e.point(e.sandbox)
	}
}

// finishAll ends every escalation, at the end of a turn.
func (e *workerEnvironment) finishAll() {
	e.mu.Lock()
	defer e.mu.Unlock()

	if len(e.outside) != 0 {
		clear(e.outside)
		// A failed switch leaves escalated current: sandboxed writes fail, which is safe.
		_ = e.point(e.sandbox)
	}
}

// environmentPath is the path the command environment names, or "" for a
// read-only worker.
func (s *Session) environmentPath() string {
	if s.environment == nil {
		return ""
	}
	return s.environment.current()
}

// outsideSandbox turns the user's decision into the answer to a command
// escalation. Before an allowed command starts outside the sandbox, the
// environment leads away from the worker's directories, and back once the
// command item ends. A granted command never runs outside the sandbox: the
// escalation is declined and the worker is told to run it inside.
func (s *Session) outsideSandbox(a *ApprovalObserver, op Operation, answer func(bool) error, turnID string) func(runtime.Decision) error {
	environment := s.environment
	if environment != nil && op.Kind == "command" {
		a.finished = environment.finish
	}
	return func(decision runtime.Decision) error {
		switch decision {
		case runtime.AllowOnce:
			if environment != nil && op.Kind == "command" {
				if err := environment.escalate(op.ItemID); err != nil {
					_ = answer(false)
					return fmt.Errorf("prepare the environment outside the sandbox: %w", err)
				}
			}
			return answer(true)
		case runtime.AllowGranted:
			if op.Invocation == nil {
				return answer(false)
			}
			if err := answer(false); err != nil {
				return err
			}
			s.steer(turnID, grantedSteer(op.Command))
			return nil
		default:
			return answer(false)
		}
	}
}

// EndWorkerProcesses ends every process a writing worker left running: the
// processes of its sandbox, found by the sandbox itself even when they left
// the process tree, and the processes below the App Server, which include
// commands the user allowed outside the sandbox and their children. A child
// of such a command that left the process tree has no sandbox to find it
// by and keeps running.
func (s *Session) EndWorkerProcesses() (err error) {
	s.processSweepMu.Lock()
	defer s.processSweepMu.Unlock()
	if s.environment == nil {
		return nil
	}
	defer func() { s.evidence.Ended(err) }()
	_, sandboxed := s.processes.EndProcesses(nil)
	if s.evidence.Closed() {
		// The App Server is gone and its PID may belong to another process
		// now: only the sandbox finds what is left. If the last sweep of
		// descendants outside the sandbox failed, this scan cannot confirm
		// their end.
		return errors.Join(sandboxed, s.outsideEndError)
	}
	root := s.process.Process.Pid
	_, outside := sandbox.EndDescendants(root, s.keepAppServerProcesses(root))
	s.outsideEndError = outside
	return errors.Join(sandboxed, outside)
}

func (s *Session) keepAppServerProcesses(root int) func(pid, parent int) bool {
	host := installedCommandHost(sandbox.ProcessExecutable(root))
	if !sandbox.OutsideWritableRoots(host, s.checkout, s.environment.sandbox) {
		host = ""
	}

	return func(pid, parent int) bool {
		return s.ownProcesses[pid] || (parent == root && host != "" && sandbox.ProcessExecutable(pid) == host)
	}
}

// installedCommandHost locates the packaged helper from the running App
// Server, after any launcher has exec'd Codex. Never search the worker's PATH.
func installedCommandHost(server string) string {
	if !filepath.IsAbs(server) || filepath.Base(server) != "codex" {
		return ""
	}
	if root, bundled := strings.CutSuffix(server, "/CodexCLI.app/Contents/MacOS/codex"); bundled {
		return filepath.Join(root, "bin", "codex-code-mode-host")
	}
	return filepath.Join(filepath.Dir(server), "codex-code-mode-host")
}

func (e *workerEnvironment) close() {
	_ = os.RemoveAll(e.base)
}
