package local

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSharedServiceDoesNotStartWhenCoordinatorSocketConnectionIsDenied(t *testing.T) {
	for _, connectionError := range []error{syscall.EACCES, syscall.EPERM} {
		t.Run(connectionError.Error(), func(t *testing.T) {
			client, dir := autostartClient(t)
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			client.http.Transport = autostartProbe(func(*http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("%w: %w", errUnreachable, connectionError)
			})
			start := func(*exec.Cmd) error {
				t.Error("attempted to start the shared service")
				return errors.New("unexpected launch")
			}

			err := client.ensureSharedService(t.Context(), &strings.Builder{}, start)

			const message = "Better Orchestrator is not reachable from here. A worker's final reply goes back to the coordinating agent."
			if err == nil || !strings.Contains(err.Error(), message) {
				t.Fatalf("startup error = %v, want %q", err, message)
			}
		})
	}
}

func TestSharedServiceDoesNotStartWhenStateDirectoryCannotBeRead(t *testing.T) {
	client, dir := autostartClient(t)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Dir(dir)
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0700) })
	start := func(*exec.Cmd) error {
		t.Error("attempted to start the shared service")
		return errors.New("unexpected launch")
	}

	err := client.ensureSharedService(t.Context(), &strings.Builder{}, start)

	const message = "Better Orchestrator is not reachable from here."
	if err == nil || !strings.Contains(err.Error(), message) {
		t.Fatalf("startup error = %v, want %q", err, message)
	}
}

func TestSharedServiceLaunchesWhenCoordinatorSocketIsStale(t *testing.T) {
	assertLaunch := func(t *testing.T, client *Client) {
		t.Helper()
		launch := errors.New("reached service launch")
		start := func(*exec.Cmd) error { return launch }

		if err := client.ensureSharedService(t.Context(), &strings.Builder{}, start); !errors.Is(err, launch) {
			t.Fatalf("startup error = %v, want the launch result", err)
		}
	}

	t.Run("refused connection", func(t *testing.T) {
		client, _ := autostartClient(t)
		client.http.Transport = autostartProbe(func(*http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("%w: %w", errUnreachable, syscall.ECONNREFUSED)
		})

		assertLaunch(t, client)
	})

	t.Run("stale socket file", func(t *testing.T) {
		_, dir := autostartClient(t)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		// Use a relative socket path so the test works with long temporary paths.
		t.Chdir(dir)
		listener, err := listen(".", coordinator)
		if errors.Is(err, os.ErrPermission) {
			t.Skipf("cannot open a Unix socket: %v", err)
		}
		if err != nil {
			t.Fatal(err)
		}
		listener.SetUnlinkOnClose(false)
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
		if err := checkPrivate(socketPath(".", coordinator), os.ModeSocket, 0600); err != nil {
			t.Fatal(err)
		}

		assertLaunch(t, clientForDirectory(".", coordinator))
	})
}

func TestSharedServiceLaunchesWhenCoordinatorSocketIsMissing(t *testing.T) {
	for _, name := range []string{"existing state directory", "missing state directory"} {
		t.Run(name, func(t *testing.T) {
			client, dir := autostartClient(t)
			if name == "existing state directory" {
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			var stderr strings.Builder
			launch := errors.New("reached service launch")
			start := func(command *exec.Cmd) error {
				if len(command.Args) != 2 || command.Args[1] != "serve" {
					t.Errorf("launch arguments = %q, want the serve command", command.Args)
				}
				log, ok := command.Stdout.(*os.File)
				if !ok || log.Name() != filepath.Join(dir, "service.log") || command.Stderr != log {
					t.Error("service output was not redirected to service.log")
				}

				return launch
			}

			err := client.ensureSharedService(t.Context(), &stderr, start)

			if !errors.Is(err, launch) || stderr.Len() != 0 {
				t.Fatalf("startup error = %v, stderr = %q, want the launch result without a warning", err, stderr.String())
			}
		})
	}
}

// A service outlives the command that starts it, so it must not keep that
// command's directory, such as a temporary worktree, in use.
func TestSharedServiceLaunchesInTheStateDirectory(t *testing.T) {
	client, _ := autostartClient(t)
	t.Chdir(t.TempDir())
	caller, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(caller, "state")
	t.Setenv(stateDirectoryEnv, "state")
	t.Setenv("CODEX_HOME", "codex-home")
	t.Setenv("GH_CONFIG_DIR", "/absolute/gh")
	t.Setenv("BETTER_ORCHESTRATOR_CODEX", "./bin/codex")
	t.Setenv("BETTER_ORCHESTRATOR_CLAUDE", "claude")
	t.Setenv("BETTER_ORCHESTRATOR_GH", "./bin/gh")
	t.Setenv("XDG_CONFIG_HOME", "")
	launch := errors.New("reached service launch")
	var launched *exec.Cmd
	start := func(command *exec.Cmd) error {
		launched = command
		return launch
	}

	if err := client.ensureSharedService(t.Context(), &strings.Builder{}, start); !errors.Is(err, launch) {
		t.Fatalf("startup error = %v, want the launch result", err)
	}

	if launched.Dir != dir {
		t.Errorf("service directory = %q, want the state directory %q", launched.Dir, dir)
	}
	environment := map[string]string{}
	for _, entry := range launched.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		environment[name] = value
	}
	for name, want := range map[string]string{
		"PWD":                        dir,
		"CODEX_HOME":                 filepath.Join(caller, "codex-home"),
		"GH_CONFIG_DIR":              "/absolute/gh",
		"BETTER_ORCHESTRATOR_CODEX":  filepath.Join(caller, "bin", "codex"),
		"BETTER_ORCHESTRATOR_CLAUDE": "claude",
		"BETTER_ORCHESTRATOR_GH":     "./bin/gh",
		stateDirectoryEnv:            dir,
		"XDG_CONFIG_HOME":            "",
	} {
		if environment[name] != want {
			t.Errorf("%s = %q, want %q", name, environment[name], want)
		}
	}
}

func TestSharedServiceLaunchesWithoutLoggingWhenServiceLogCannotBeOpened(t *testing.T) {
	client, dir := autostartClient(t)
	logPath := filepath.Join(dir, "service.log")
	if err := os.MkdirAll(logPath, 0700); err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	launch := errors.New("reached service launch")
	start := func(command *exec.Cmd) error {
		if command.Stdout != nil || command.Stderr != nil {
			t.Error("service output was redirected despite the unavailable log")
		}

		return launch
	}

	err := client.ensureSharedService(t.Context(), &stderr, start)

	if !errors.Is(err, launch) {
		t.Fatalf("startup error = %v, want the launch result", err)
	}
	if warning := stderr.String(); !strings.Contains(warning, "Warning:") || !strings.Contains(warning, logPath) {
		t.Fatalf("stderr = %q, want a warning naming %s", warning, logPath)
	}
}

func autostartClient(t *testing.T) (*Client, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	t.Setenv(stateDirectoryEnv, dir)
	t.Setenv(autostartEnv, "")
	client, err := CoordinatorClient()
	if err != nil {
		t.Fatal(err)
	}
	return client, dir
}

type autostartProbe func(*http.Request) (*http.Response, error)

func (probe autostartProbe) RoundTrip(request *http.Request) (*http.Response, error) {
	return probe(request)
}
