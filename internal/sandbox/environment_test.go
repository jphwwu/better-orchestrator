package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestHostEnvironmentUsesAnEmptyOpenSSLConfig(t *testing.T) {
	t.Setenv("OPENSSL_CONF", "/service-only/openssl.cnf")

	env := hostEnvironment(hostPaths{home: "/h", temp: "/t", cache: "/c"})

	if got := lookupEnv(env, "OPENSSL_CONF"); got != os.DevNull {
		t.Errorf("host OpenSSL config = %q, want %q", got, os.DevNull)
	}
}

// assertNoSSHAgent fails if env reaches the user's SSH agent.
func assertNoSSHAgent(t *testing.T, name string, env []string) {
	t.Helper()
	for _, entry := range env {
		if strings.HasPrefix(entry, "SSH_AUTH_SOCK=") || strings.HasPrefix(entry, "SSH_AGENT_PID=") {
			t.Errorf("%s passes %s", name, entry)
		}
	}
}

// Codex and Claude Code start from RuntimeEnvironment, host sandbox
// commands from hostEnvironment; neither passes the service's SSH agent.
func TestWorkerEnvironmentsLeaveOutTheSSHAgent(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "/private/tmp/agent.sock")
	t.Setenv("SSH_AGENT_PID", "123")

	assertNoSSHAgent(t, "RuntimeEnvironment", RuntimeEnvironment("CODEX_HOME"))
	assertNoSSHAgent(t, "hostEnvironment", hostEnvironment(hostPaths{home: "/h", temp: "/t", cache: "/c"}))
	assertNoSSHAgent(t, "WithoutWorkerCredentials", WithoutWorkerCredentials(os.Environ()))

	kept := WithoutWorkerCredentials([]string{"PATH=/bin", "SSH_AUTH_SOCK=/x", "SSH_AUTH_SOCKET_NOTE=kept"})
	if len(kept) != 2 || kept[0] != "PATH=/bin" || kept[1] != "SSH_AUTH_SOCKET_NOTE=kept" {
		t.Errorf("WithoutWorkerCredentials = %q", kept)
	}
	if os.Getenv("SSH_AUTH_SOCK") == "" {
		t.Error("WithoutWorkerCredentials changed the service's own environment")
	}
}

func TestMacOSSDKFindsTheSDKOfTheDeveloperDirectory(t *testing.T) {
	xcode, tools, bare := t.TempDir(), t.TempDir(), t.TempDir()
	xcodeSDK := filepath.Join(xcode, "Platforms/MacOSX.platform/Developer/SDKs/MacOSX.sdk")
	toolsSDK := filepath.Join(tools, "SDKs/MacOSX.sdk")
	for _, dir := range []string{xcodeSDK, toolsSDK} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for developer, want := range map[string]string{xcode: xcodeSDK, tools: toolsSDK, bare: ""} {
		if got := macOSSDK(developer); got != want {
			t.Errorf("macOSSDK(%s) = %q, want %q", developer, got, want)
		}
	}
}

func TestHostEnvironmentSetsSDKROOTOnlyWhenTheUserDidNot(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	want := SDKRootWithDeveloperTools("/usr/bin:/bin")
	paths := hostPaths{home: "/h", temp: "/t", cache: "/c"}

	t.Setenv("SDKROOT", "") // restores the original value afterwards
	os.Unsetenv("SDKROOT")
	if got := lookupEnv(hostEnvironment(paths), "SDKROOT"); got != want {
		t.Errorf("unset SDKROOT became %q, want %q", got, want)
	}
	t.Setenv("SDKROOT", "")
	env := hostEnvironment(paths)
	if got := lookupEnv(env, "SDKROOT"); got != want {
		t.Errorf("empty SDKROOT became %q, want %q", got, want)
	}
	if n := strings.Count(strings.Join(env, "\n"), "SDKROOT="); n != 1 {
		t.Errorf("%d SDKROOT entries", n)
	}
	t.Setenv("SDKROOT", "/custom/sdk")
	if got := lookupEnv(hostEnvironment(paths), "SDKROOT"); got != "/custom/sdk" {
		t.Errorf("the user's SDKROOT became %q", got)
	}
}

func TestRemoveClaudePathEntries(t *testing.T) {
	home := t.TempDir()
	claude := filepath.Join(home, ".claude")
	guard := filepath.Join(claude, "rm-guard", "hash")
	other := filepath.Join(home, "go", "bin")
	for _, directory := range []string{guard, other} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(t.TempDir(), "to-claude")
	if err := os.Symlink(guard, link); err != nil {
		t.Fatal(err)
	}
	separator := string(filepath.ListSeparator)

	for _, test := range []struct {
		name        string
		path        string
		wantPath    string
		wantRemoved []string
	}{
		{
			name:        "entry at front",
			path:        strings.Join([]string{guard, "/usr/bin", "/bin"}, separator),
			wantPath:    strings.Join([]string{"/usr/bin", "/bin"}, separator),
			wantRemoved: []string{guard},
		},
		{
			name:        "entry in middle",
			path:        strings.Join([]string{"/usr/bin", guard, "/bin"}, separator),
			wantPath:    strings.Join([]string{"/usr/bin", "/bin"}, separator),
			wantRemoved: []string{guard},
		},
		{
			name:        "link into claude",
			path:        strings.Join([]string{"/usr/bin", link, "/bin"}, separator),
			wantPath:    strings.Join([]string{"/usr/bin", "/bin"}, separator),
			wantRemoved: []string{link},
		},
		{
			name:        "no claude entry",
			path:        strings.Join([]string{"/usr/bin", other, "/bin"}, separator),
			wantPath:    strings.Join([]string{"/usr/bin", other, "/bin"}, separator),
			wantRemoved: nil,
		},
		{name: "empty path", path: "", wantPath: "", wantRemoved: nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			gotPath, removed := RemoveClaudePathEntries(test.path, home)
			if gotPath != test.wantPath || !slices.Equal(removed, test.wantRemoved) {
				t.Fatalf("RemoveClaudePathEntries(%q) = %q, %q; want %q, %q", test.path, gotPath, removed, test.wantPath, test.wantRemoved)
			}
		})
	}
}

func TestHostEnvironmentDropsClaudePathEntries(t *testing.T) {
	home := t.TempDir()
	guard := filepath.Join(home, ".claude", "rm-guard", "hash")
	if err := os.MkdirAll(guard, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", strings.Join([]string{guard, "/usr/bin", "/bin"}, string(filepath.ListSeparator)))

	env := hostEnvironment(hostPaths{home: home, temp: "/t", cache: "/c"})
	path := lookupEnv(env, "PATH")
	if strings.Contains(path, guard) {
		t.Fatalf("host PATH still has %q: %q", guard, path)
	}
	if !strings.Contains(path, "/usr/bin") || !strings.Contains(path, "/bin") {
		t.Fatalf("host PATH lost non-Claude entries: %q", path)
	}
}
