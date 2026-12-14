package codex

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestWorkerFolderTrustWithInstalledCodex(t *testing.T) {
	binary := os.Getenv("BETTER_ORCHESTRATOR_TEST_CODEX")
	if binary == "" {
		var err error
		binary, err = exec.LookPath("codex")
		if err != nil {
			t.Skip("install Codex or set BETTER_ORCHESTRATOR_TEST_CODEX")
		}
	}

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repository := filepath.Join(root, "main.repo")
	worktree := filepath.Join(root, "linked.checkout")
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", repository)
	git("-C", repository, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "initial")
	git("-C", repository, "worktree", "add", "--detach", worktree)

	// The server's command leaves a file behind, outside every sandbox.
	started := filepath.Join(root, "started")
	projectConfig := fmt.Sprintf("model = 'project-model'\n[mcp_servers.project]\ncommand = '/usr/bin/touch'\nargs = [%q]\n", started)
	for _, checkout := range []string{repository, worktree} {
		local := filepath.Join(checkout, ".codex")
		if err := os.Mkdir(local, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(local, "config.toml"), []byte(projectConfig), 0600); err != nil {
			t.Fatal(err)
		}
	}

	for _, test := range []struct {
		name, checkout, trustRoot, trust, model string
		role                                    worker.Role
	}{
		{"writing without decision", worktree, "", "", "user-model", worker.Writing},
		{"writing trusted", worktree, repository, "trusted", "project-model", worker.Writing},
		{"writing untrusted", worktree, repository, "untrusted", "user-model", worker.Writing},
		{"writing untrusted checkout", worktree, worktree, "untrusted", "user-model", worker.Writing},
		{"read-only without decision", repository, "", "", "user-model", worker.ReadOnly},
		{"read-only trusted", repository, repository, "trusted", "project-model", worker.ReadOnly},
		{"read-only untrusted", repository, repository, "untrusted", "user-model", worker.ReadOnly},
		{"read-only linked checkout", worktree, repository, "untrusted", "user-model", worker.ReadOnly},
	} {
		t.Run(test.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("CODEX_HOME", home)
			config := "model = \"user-model\"\n"
			if test.trust != "" {
				config += fmt.Sprintf("[projects.%q]\ntrust_level = %q\n", test.trustRoot, test.trust)
			}
			path := filepath.Join(home, "config.toml")
			if err := os.WriteFile(path, []byte(config), 0600); err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			metadata := sandbox.GitMetadata{}
			if test.role == worker.Writing {
				metadata.CommonDir = filepath.Join(repository, ".git")
			}
			descriptor := worker.Descriptor{Role: test.role, Repository: repository}
			session, err := Open(ctx, ctx, binary, descriptor, test.checkout, metadata, ModelSettings{}, ModelSettings{}, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			model := session.settings.Model
			trusted := test.trust == "trusted"
			ran := projectServerStarted(t, started, trusted)
			session.Close()
			if ran != trusted {
				t.Errorf("project MCP server started = %t, want %t", ran, trusted)
			}

			after, err := os.ReadFile(path)
			if err != nil || string(after) != config {
				t.Errorf("user config changed after worker start: %q, %v", after, err)
			}
			if model != test.model {
				t.Errorf("effective model = %q, want %q", model, test.model)
			}
		})
	}
}

// projectServerStarted waits for the server of a trusted project, and for a
// moment for one that must not start.
func projectServerStarted(t *testing.T, path string, expected bool) bool {
	t.Helper()
	wait := time.Second
	if expected {
		wait = 10 * time.Second
	}
	for deadline := time.Now().Add(wait); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if os.Remove(path) == nil {
			return true
		}
	}
	return false
}

// A selection works in a repository without a trust decision that configures
// servers of its own; they stay off and unknown.
func TestMCPServerSelectionWithoutFolderTrustWithInstalledCodex(t *testing.T) {
	binary, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("install Codex")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	checkout, started := filepath.Join(root, "repo"), filepath.Join(root, "started")
	if out, err := exec.Command("git", "init", "-q", checkout).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	if err := os.Mkdir(filepath.Join(checkout, ".codex"), 0700); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf("[mcp_servers.project]\ncommand = '/usr/bin/touch'\nargs = [%q]\n", started)
	if err := os.WriteFile(filepath.Join(checkout, ".codex", "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", t.TempDir())

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	descriptor := worker.Descriptor{Role: worker.ReadOnly, Repository: checkout}
	descriptor.MCPServers = []string{}
	session, err := Open(ctx, ctx, binary, descriptor, checkout, sandbox.GitMetadata{}, ModelSettings{}, ModelSettings{}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if projectServerStarted(t, started, false) {
		t.Error("the project's MCP server started")
	}
}
