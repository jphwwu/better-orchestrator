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

	for _, checkout := range []string{repository, worktree} {
		local := filepath.Join(checkout, ".codex")
		if err := os.Mkdir(local, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(local, "config.toml"), []byte("model = 'project-model'\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	for _, test := range []struct {
		name, checkout, trustRoot, trust, model string
		role                                    worker.Role
	}{
		{"writing without decision", worktree, "", "", "project-model", worker.Writing},
		{"writing trusted", worktree, repository, "trusted", "project-model", worker.Writing},
		{"writing untrusted", worktree, repository, "untrusted", "user-model", worker.Writing},
		{"writing untrusted checkout", worktree, worktree, "untrusted", "user-model", worker.Writing},
		{"read-only without decision", repository, "", "", "project-model", worker.ReadOnly},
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
			session.Close()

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
