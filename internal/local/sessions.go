package local

import (
	"context"
	"crypto/rand"
	debugbuild "debug/buildinfo"
	"encoding/json"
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
	"sync"
	"syscall"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
	"github.com/jphwwu/better-orchestrator/internal/copilotquota"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// SharedSessionID identifies the service started with `serve`. It lives
// directly in the state directory and accepts every coordinating agent.
const SharedSessionID = "shared"

const (
	sessionsDirectory = core.SessionsDirectory
	sessionFile       = "session.json"
	autostartEnv      = "BETTER_ORCHESTRATOR_NO_AUTOSTART"
	sessionHashBytes  = 11
)

var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// SessionInfo describes one orchestrator service. A coordinating session owns
// its service: only its MCP process can start and address workers there, and
// the user supervises them through the TUI.
type SessionInfo struct {
	ID        string `json:"session_id"`
	IDSource  string `json:"session_id_source,omitempty"`
	Label     string `json:"label"`
	Client    string `json:"client,omitempty"`
	Directory string `json:"working_directory,omitempty"`
	// Repository is the Git checkout containing Directory. The TUI command
	// scopes the view to it.
	Repository string    `json:"repository,omitempty"`
	StateDir   string    `json:"state_directory"`
	PID        int       `json:"pid,omitempty"`
	StartedAt  time.Time `json:"started_at,omitzero"`
	Shared     bool      `json:"shared,omitempty"`
}

// TUICommand is the command that opens the TUI on this session, scoped to the
// session's repository when it has one.
func (s SessionInfo) TUICommand() string {
	if s.Shared {
		return TUICommand("", s.Repository)
	}
	return TUICommand(s.ID, s.Repository)
}

// TUICommand builds the command that opens the TUI on a session first (empty
// for the shared service) and shows only the workers of repository (empty for
// all repositories).
func TUICommand(sessionID, repository string) string {
	executable, err := os.Executable()
	if err != nil {
		executable = "better-orchestrator"
	}
	command := shellQuote(executable) + " tui"
	if sessionID != "" {
		command += " --session " + shellQuote(sessionID)
	}
	if repository != "" {
		command += " --repo " + shellQuote(repository)
	}
	return command
}

// BinaryAssignment lets the examples use the running build from another
// directory, even when its installation directory is not on PATH.
func BinaryAssignment(executable string) string {
	if executable == "" {
		executable = "better-orchestrator"
	}
	return "BO_BIN=" + shellQuote(executable)
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9._/:@%+=,-]+$`)

// shellQuote quotes a word for a POSIX shell only when it needs it.
func shellQuote(word string) string {
	if shellSafe.MatchString(word) {
		return word
	}
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}

// SessionOptions selects the coordinating session an MCP process owns.
type SessionOptions struct {
	ID        string
	Label     string
	Directory string
}

// ValidateSessionID reports whether id can name a session directory.
func ValidateSessionID(id string) error {
	if id == SharedSessionID || !sessionIDPattern.MatchString(id) {
		return fmt.Errorf("invalid session ID %q: use up to 64 letters, digits, dots, hyphens, or underscores", id)
	}
	return nil
}

// Session is a coordinating session hosted by the current process.
type Session struct {
	mu   sync.Mutex
	info SessionInfo
}

// Info returns the session's description.
func (s *Session) Info() SessionInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.info
}

// SetClient records the name of the coordinating agent's app.
func (s *Session) SetClient(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if name == "" || name == s.info.Client {
		return
	}
	s.info.Client = name
	if err := writeSessionInfo(s.info); err != nil {
		fmt.Fprintln(os.Stderr, "record session client:", err)
	}
}

// ServeSession hosts a private service for one coordinating session. The
// service has no coordinator socket: run is its only coordinating agent. The
// TUI reaches it through the session's user socket. The service and its
// workers stop when run returns.
func ServeSession(ctx context.Context, codexBinary string, options SessionOptions, run func(context.Context, *core.Service, *Session) error) error {
	root, err := StateDirectory()
	if err != nil {
		return err
	}
	if err := ensurePrivateDirectory(root); err != nil {
		return err
	}
	parent := filepath.Join(root, sessionsDirectory)
	if err := ensurePrivateDirectory(parent); err != nil {
		return err
	}

	caller := currentConversation()
	id, source := options.ID, "explicit"
	switch {
	case id != "":
		if err := ValidateSessionID(id); err != nil {
			return err
		}
	case caller.id != "":
		id, source = caller.id, caller.source
	default:
		id = time.Now().Format("20060102-150405") + "-" + strings.ToLower(rand.Text()[:6])
		source = "random"
	}

	dir := filepath.Join(parent, id)
	if err := ensurePrivateDirectory(dir); err != nil {
		return err
	}

	label := strings.TrimSpace(options.Label)
	if label == "" && source == codexThreadSource {
		label = caller.owner(options.Directory).OwnerLabel
	}

	if label == "" && options.Directory != "" {
		label = filepath.Base(options.Directory)
	}
	if label == "" {
		label = id
	}
	session := &Session{info: SessionInfo{
		ID: id, IDSource: source, Label: label, Directory: options.Directory, StateDir: dir,
		PID: os.Getpid(), StartedAt: time.Now().UTC(), Repository: RepositoryRoot(options.Directory),
	}}

	return host(ctx, dir, root, codexBinary, label, false, func(ctx context.Context, service *core.Service) error {
		// Record the session only after the lock is held so a resumed session
		// cannot overwrite the description of a running one.
		if err := writeSessionInfo(session.Info()); err != nil {
			return err
		}
		return run(ctx, service, session)
	})
}

func writeSessionInfo(info SessionInfo) error {
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	temporary := filepath.Join(info.StateDir, sessionFile+".tmp")
	if err := os.WriteFile(temporary, data, 0600); err != nil {
		return err
	}
	return os.Rename(temporary, filepath.Join(info.StateDir, sessionFile))
}

// Sessions lists services whose TUI socket exists, the shared service first
// and then coordinating sessions from newest to oldest. A listed service may
// have stopped without removing its socket; the TUI shows it once it answers.
func Sessions() ([]SessionInfo, error) {
	sessions, _, err := SessionsForReport()
	return sessions, err
}

// SessionsForReport also counts inaccessible locations, so an incomplete
// inventory cannot be mistaken for an idle service. Never expose their paths.
func SessionsForReport() ([]SessionInfo, int, error) {
	return listSessionCandidates(false)
}

// SessionsForDiscovery counts abandoned private sockets as unavailable.
// The TUI needs to distinguish an interrupted session from a first launch.
// Process reports still omit services whose processes have exited.
func SessionsForDiscovery() ([]SessionInfo, int, error) {
	return listSessionCandidates(true)
}

func listSessionCandidates(countStopped bool) ([]SessionInfo, int, error) {
	rejected := 0
	available := func(path string, kind, mode os.FileMode) bool {
		err := checkPrivate(path, kind, mode)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			rejected++
		}
		return err == nil
	}
	root, err := StateDirectory()
	if err != nil {
		return nil, rejected, err
	}
	var sessions []SessionInfo
	if !available(root, os.ModeDir, 0700) {
		return nil, rejected, nil
	}
	if available(socketPath(root, user), os.ModeSocket, 0600) {
		sessions = append(sessions, SessionInfo{ID: SharedSessionID, Label: "shared", StateDir: root, Shared: true})
	}

	parent := filepath.Join(root, sessionsDirectory)
	if !available(parent, os.ModeDir, 0700) {
		return sessions, rejected, nil
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		return sessions, rejected, err
	}
	var owned []SessionInfo
	for _, entry := range entries {
		dir := filepath.Join(parent, entry.Name())
		if ValidateSessionID(entry.Name()) != nil || !available(dir, os.ModeDir, 0700) {
			continue
		}
		if !available(socketPath(dir, user), os.ModeSocket, 0600) {
			continue
		}
		info := SessionInfo{ID: entry.Name(), Label: entry.Name(), StateDir: dir}
		if data, err := os.ReadFile(filepath.Join(dir, sessionFile)); err == nil {
			_ = json.Unmarshal(data, &info)
			info.ID, info.StateDir, info.Shared = entry.Name(), dir, false
		}
		if info.PID > 0 && errors.Is(syscall.Kill(info.PID, 0), syscall.ESRCH) {
			if countStopped {
				rejected++
			}
			continue
		}
		owned = append(owned, info)
	}
	slices.SortFunc(owned, func(a, b SessionInfo) int {
		if c := b.StartedAt.Compare(a.StartedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return append(sessions, owned...), rejected, nil
}

// UserClientFor connects to the TUI socket of a listed session.
func UserClientFor(session SessionInfo) *Client {
	client := clientForDirectory(session.StateDir, user)
	client.privateSession = session.ID != "" && !session.Shared
	return client
}

// ServicePIDPath is the file in the state directory dir that holds the shared
// service's process ID.
func ServicePIDPath(dir string) string { return filepath.Join(dir, "service.pid") }

// ServiceExecutablePath is the file in the state directory dir that holds the
// resolved path of the binary the shared service last ran from. It stays
// after the service stops, so a client can tell which build may start it again.
func ServiceExecutablePath(dir string) string { return filepath.Join(dir, "service.exe") }

func writeServiceExecutable(dir string) error {
	executable, err := resolvedExecutable()
	if err != nil {
		return err
	}

	return os.WriteFile(ServiceExecutablePath(dir), []byte(executable+"\n"), 0600)
}

// InstalledBuild reads the build of the binary file this process started from,
// which an update may have replaced since. It is nil when the file cannot be
// read as a Go binary.
func InstalledBuild() *buildinfo.Build {
	executable, err := resolvedExecutable()
	if err != nil {
		return nil
	}

	return installedBuildOf(executable)
}

func installedBuildOf(path string) *buildinfo.Build {
	info, err := debugbuild.ReadFile(path)
	if err != nil {
		return nil
	}
	build := buildinfo.From(info)

	return &build
}

func resolvedExecutable() (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}

	return filepath.EvalSymlinks(executable)
}

// checkStartBinary refuses a start from another binary than the one the
// service last ran from. A missing record or a recorded file that is gone
// allows the start.
func checkStartBinary(dir, own string) error {
	data, err := os.ReadFile(ServiceExecutablePath(dir))
	if err != nil {
		return nil
	}
	recorded := strings.TrimSpace(string(data))
	if recorded == "" || recorded == own {
		return nil
	}
	recordedInfo, err := os.Stat(recorded)
	if err != nil {
		return nil
	}
	if ownInfo, err := os.Stat(own); err == nil && os.SameFile(recordedInfo, ownInfo) {
		return nil
	}

	return fmt.Errorf("the shared service is not running. It last ran from %s, but this MCP process runs %s, so it does not start the service from this binary. "+
		"Start the service from the recorded binary (maintainer: run scripts/update-service.sh), then call again", recorded, own)
}

func writeServicePID(dir string) error {
	return os.WriteFile(ServicePIDPath(dir), []byte(strconv.Itoa(os.Getpid())+"\n"), 0600)
}

// EnsureSharedService starts the shared service in the background when the
// coordinator socket is missing or stale.
func (c *Client) EnsureSharedService(ctx context.Context) error {
	return c.ensureSharedService(ctx, os.Stderr, (*exec.Cmd).Start)
}

func (c *Client) ensureSharedService(ctx context.Context, stderr io.Writer, start func(*exec.Cmd) error) error {
	if os.Getenv(autostartEnv) != "" {
		return nil
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	_, err := callOnce[core.WorkerList](probe, c, "GET", "/workers", nil)
	cancel()
	if !errors.Is(err, errUnreachable) {
		return nil
	}
	if errors.Is(err, os.ErrPermission) {
		return err
	}

	dir, err := StateDirectory()
	if err != nil {
		return err
	}
	if err := ensurePrivateDirectory(dir); err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	if c.restartable {
		own, err := resolvedExecutable()
		if err != nil {
			return err
		}
		if err := checkStartBinary(dir, own); err != nil {
			return err
		}
	}
	return c.startSharedService(ctx, dir, executable, stderr, start)
}

// servicePathVariables and serviceProgramVariables can hold paths relative to
// the directory of the command that starts the service. A program can also be a
// bare name, which PATH resolves. BETTER_ORCHESTRATOR_GH is left out, because
// the service refuses a relative path there.
var (
	servicePathVariables = []string{
		stateDirectoryEnv, "CODEX_HOME", "CLAUDE_CONFIG_DIR", "COPILOT_HOME", "GH_CONFIG_DIR",
		"XDG_CONFIG_HOME", "XDG_DATA_HOME", "SSL_CERT_FILE", "TMPDIR",
	}
	serviceProgramVariables = []string{
		"BETTER_ORCHESTRATOR_CODEX", "BETTER_ORCHESTRATOR_CLAUDE", "BETTER_ORCHESTRATOR_OPENCODE",
		copilotquota.BinaryEnv,
	}
)

// serviceEnvironment returns the caller's environment for a service that runs
// in dir. Relative paths keep the meaning they have in the caller's directory.
func serviceEnvironment(dir string) []string {
	variables := slices.Clone(servicePathVariables)
	for _, name := range serviceProgramVariables {
		if strings.Contains(os.Getenv(name), "/") {
			variables = append(variables, name)
		}
	}

	environment := os.Environ()
	for _, name := range variables {
		value := os.Getenv(name)
		if value == "" || filepath.IsAbs(value) {
			continue
		}
		// This fails when the caller's directory is gone. The relative path
		// leads nowhere then, whatever directory the service runs in.
		if absolute, err := filepath.Abs(value); err == nil {
			environment = append(environment, name+"="+absolute)
		}
	}

	return append(environment, "PWD="+dir)
}

func (c *Client) startSharedService(ctx context.Context, dir, executable string, stderr io.Writer, start func(*exec.Cmd) error) error {
	logPath := filepath.Join(dir, "service.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		fmt.Fprintln(stderr, "Warning: starting Better Orchestrator without a service log:", err)
	} else {
		defer logFile.Close()
	}

	environment := serviceEnvironment(dir)
	launch := func() (<-chan error, error) {
		_, exited, err := launchSharedService(dir, executable, environment, logFile, start)
		return exited, err
	}
	exited, err := launch()
	if err != nil {
		return err
	}

	// A start that finds the service lock taken exits at once: another client
	// won the race, or the old service is still shutting down and holds the
	// lock until it is done. Until the deadline the client keeps probing, and
	// after an exit it starts again, so it ends on whichever service runs.
	var exitError error
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-exited:
			exitError = err
			exited = nil
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
		probe, cancel := context.WithTimeout(ctx, time.Second)
		_, err := callOnce[core.WorkerList](probe, c, "GET", "/workers", nil)
		cancel()
		if err == nil {
			return nil
		}
		if exited == nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(250 * time.Millisecond):
			}
			if exited, err = launch(); err != nil {
				return err
			}
		}
	}
	if exitError != nil {
		if logFile == nil {
			return fmt.Errorf("orchestrator service exited: %v", exitError)
		}
		return fmt.Errorf("orchestrator service exited (see %s): %v", logPath, exitError)
	}
	return errors.New("orchestrator service did not start within 10 seconds")
}

func launchSharedService(dir, executable string, environment []string, logFile *os.File, start func(*exec.Cmd) error) (int, <-chan error, error) {
	command := exec.Command(executable, "serve")
	// The service outlives its caller and does not keep a worktree in use.
	command.Dir, command.Env = dir, environment
	if logFile != nil {
		command.Stdout, command.Stderr = logFile, logFile
	}
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := start(command); err != nil {
		return 0, nil, fmt.Errorf("start orchestrator service: %w", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- command.Wait() }()
	return command.Process.Pid, exited, nil
}
