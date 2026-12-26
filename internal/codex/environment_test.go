package codex

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

func TestClosedCodexSessionRetainsUnconfirmedOutsideProcesses(t *testing.T) {
	outsideErr := errors.New("outside processes may still run")
	session := &Session{
		environment:     &workerEnvironment{},
		outsideEndError: outsideErr,
	}
	session.evidence.Close(nil)
	if err := session.EndWorkerProcesses(); !errors.Is(err, outsideErr) {
		t.Fatalf("end after close = %v, want the unconfirmed outside sweep", err)
	}
}

func TestCodexWriterCommandDirectoriesFollowApproval(t *testing.T) {
	checkout := t.TempDir()
	environment, err := newWorkerEnvironment(checkout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(environment.close)
	session := Session{environment: environment}
	options := WorkspaceWrite.threadOptions(checkout, "", environment.sandbox, session.environmentPath(),
		"on-request", ModelSettings{}, false)
	config := options["config"].(map[string]any)
	variables := config["shell_environment_policy"].(map[string]any)["set"].(map[string]string)

	check := func(t *testing.T, target string) {
		t.Helper()
		for _, variable := range []struct {
			name, suffix string
			prefix       bool
		}{
			{name: "TMPDIR"},
			{name: "GOTMPDIR"},
			{name: "GOCACHE", suffix: "go-build"},
			{name: "TMPPREFIX", suffix: "zsh", prefix: true},
			{name: "CLANG_MODULE_CACHE_PATH", suffix: "clang-module-cache"},
		} {
			value := variables[variable.name]
			want := filepath.Join(environment.base, "current", variable.suffix)
			if value != want {
				t.Errorf("%s = %q, want %q", variable.name, value, want)
				continue
			}
			directory := value
			expected := filepath.Join(environment.base, target, variable.suffix)
			if variable.prefix {
				directory, expected = filepath.Dir(directory), filepath.Dir(expected)
			}
			resolved, err := filepath.EvalSymlinks(directory)
			if resolved != expected || err != nil {
				t.Errorf("%s directory resolves to %q (%v), want %q", variable.name, resolved, err, expected)
				continue
			}
			if info, err := os.Stat(resolved); err != nil || !info.IsDir() {
				t.Errorf("%s directory %q is unavailable: %v", variable.name, resolved, err)
			}
		}
	}
	t.Run("sandbox", func(t *testing.T) { check(t, "sandbox") })
	t.Run("allowed outside sandbox", func(t *testing.T) {
		observer := &ApprovalObserver{}
		op := Operation{Kind: "command", ItemID: "command"}
		decide := session.outsideSandbox(observer, op, func(allowed bool) error {
			if !allowed {
				t.Fatal("command was declined")
			}
			check(t, "escalated")
			return nil
		}, "turn")
		if err := decide(runtime.AllowOnce); err != nil {
			t.Fatal(err)
		}
		observer.finished(op.ItemID)
		check(t, "sandbox")
	})
}

func TestCodexWriterUsesDeveloperToolsWithoutReplacingItsPrivateCaches(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("SDKROOT", "")
	path := sandbox.PathWithDeveloperTools(os.Getenv("PATH"))
	if path == os.Getenv("PATH") {
		t.Skip("no active Apple developer tools")
	}
	for _, policy := range []string{"never", "on-request"} {
		config := WorkspaceWrite.threadOptions("/checkout", "", "/private", "/cache", policy, ModelSettings{}, false)["config"].(map[string]any)
		vars := config["shell_environment_policy"].(map[string]any)["set"].(map[string]string)
		if config["allow_login_shell"] != false || vars["PATH"] != path || vars["TMPDIR"] != "/cache" || vars["xcrun_nocache"] != "1" || vars["SDKROOT"] != sandbox.SDKRootWithDeveloperTools(os.Getenv("PATH")) {
			t.Errorf("%s: writer environment = %v", policy, vars)
		}
	}
	t.Setenv("SDKROOT", "/custom/sdk")
	config := WorkspaceWrite.threadOptions("/checkout", "", "/private", "/cache", "never", ModelSettings{}, false)["config"].(map[string]any)
	if value, ok := config["shell_environment_policy"].(map[string]any)["set"].(map[string]string)["SDKROOT"]; ok && value != "/custom/sdk" {
		t.Errorf("overrode the selected SDK with %q", value)
	}
}

func TestCodexWriterKeepsPathWithoutAppleShims(t *testing.T) {
	t.Setenv("PATH", "/custom/bin:/bin")
	config := WorkspaceWrite.threadOptions("/checkout", "", "/private", "/cache", "never", ModelSettings{}, false)["config"].(map[string]any)
	vars := config["shell_environment_policy"].(map[string]any)["set"].(map[string]string)
	if vars["PATH"] != "" || vars["SDKROOT"] != "" || config["allow_login_shell"] != nil || vars["TMPDIR"] != "/cache" {
		t.Fatal(config)
	}
}
