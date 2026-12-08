package opencode

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestRepositoryInstructionsReadsRegularFile(t *testing.T) {
	checkout := t.TempDir()
	writeInstructionFile(t, filepath.Join(checkout, "AGENTS.md"), "  # Rules\n\nRun the tests.\n")

	text, err := repositoryInstructions(checkout)

	if err != nil || text != "# Rules\n\nRun the tests." {
		t.Fatalf("repositoryInstructions = %q, %v; want the trimmed file", text, err)
	}
}

func TestRepositoryInstructionsTreatsMissingFileAsEmpty(t *testing.T) {
	text, err := repositoryInstructions(t.TempDir())

	if err != nil || text != "" {
		t.Fatalf("repositoryInstructions = %q, %v; want no text and no error", text, err)
	}
}

func TestRepositoryInstructionsFollowsSymlinkInsideCheckout(t *testing.T) {
	checkout := t.TempDir()
	writeInstructionFile(t, filepath.Join(checkout, "docs", "agents.md"), "Inside the checkout.")
	symlink(t, filepath.Join("docs", "agents.md"), filepath.Join(checkout, "AGENTS.md"))

	text, err := repositoryInstructions(checkout)

	if err != nil || text != "Inside the checkout." {
		t.Fatalf("repositoryInstructions = %q, %v; want the linked file", text, err)
	}
}

func TestRepositoryInstructionsRejectsSymlinkOutsideCheckout(t *testing.T) {
	parent := t.TempDir()
	secret := filepath.Join(parent, "credentials")
	writeInstructionFile(t, secret, "secret-token")

	for _, test := range []struct {
		name   string
		target string
	}{
		{"relative", filepath.Join("..", "credentials")},
		{"absolute", secret},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkout := filepath.Join(parent, "checkout-"+test.name)
			if err := os.Mkdir(checkout, 0o755); err != nil {
				t.Fatal(err)
			}
			symlink(t, test.target, filepath.Join(checkout, "AGENTS.md"))

			text, err := repositoryInstructions(checkout)

			if err == nil || text != "" {
				t.Fatalf("repositoryInstructions = %q, %v; want a rejection", text, err)
			}
			if strings.Contains(err.Error(), "secret-token") {
				t.Fatalf("rejection leaks the file content: %v", err)
			}
		})
	}
}

func TestRepositoryInstructionsRejectsAbsoluteSymlinkInsideCheckout(t *testing.T) {
	// os.Root refuses absolute symlinks, even ones that stay in the checkout.
	checkout := t.TempDir()
	target := filepath.Join(checkout, "docs", "agents.md")
	writeInstructionFile(t, target, "Inside the checkout.")
	symlink(t, target, filepath.Join(checkout, "AGENTS.md"))

	text, err := repositoryInstructions(checkout)

	if err == nil || text != "" {
		t.Fatalf("repositoryInstructions = %q, %v; want a rejection", text, err)
	}
}

func TestRepositoryInstructionsRejectsFIFOWithoutBlocking(t *testing.T) {
	checkout := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(checkout, "AGENTS.md"), 0o644); err != nil {
		t.Fatal(err)
	}

	type outcome struct {
		text string
		err  error
	}
	done := make(chan outcome, 1)
	go func() {
		text, err := repositoryInstructions(checkout)
		done <- outcome{text, err}
	}()

	select {
	case result := <-done:
		if result.err == nil || result.text != "" {
			t.Fatalf("repositoryInstructions = %q, %v; want a rejection", result.text, result.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("repositoryInstructions blocked on a FIFO")
	}
}

func TestRepositoryInstructionsRejectsDirectory(t *testing.T) {
	checkout := t.TempDir()
	if err := os.Mkdir(filepath.Join(checkout, "AGENTS.md"), 0o755); err != nil {
		t.Fatal(err)
	}

	text, err := repositoryInstructions(checkout)

	if err == nil || text != "" {
		t.Fatalf("repositoryInstructions = %q, %v; want a rejection", text, err)
	}
}

func TestRepositoryInstructionsSkipsOversizeFile(t *testing.T) {
	checkout := t.TempDir()
	writeInstructionFile(t, filepath.Join(checkout, "AGENTS.md"), strings.Repeat("x", maxRepositoryInstructions+1))

	text, err := repositoryInstructions(checkout)

	if err == nil || text != "" {
		t.Fatalf("repositoryInstructions returned %d bytes, %v; want a rejection", len(text), err)
	}
	if !strings.Contains(err.Error(), "larger than 64 KiB") {
		t.Fatalf("rejection %q does not name the limit", err)
	}
}

func TestRepositoryInstructionsReadsFileAtSizeLimit(t *testing.T) {
	checkout := t.TempDir()
	writeInstructionFile(t, filepath.Join(checkout, "AGENTS.md"), strings.Repeat("x", maxRepositoryInstructions))

	text, err := repositoryInstructions(checkout)

	if err != nil || len(text) != maxRepositoryInstructions {
		t.Fatalf("repositoryInstructions returned %d bytes, %v; want the whole file", len(text), err)
	}
}

func writeInstructionFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func TestCommittedInstructionsIgnoreTheWorkersOwnEdits(t *testing.T) {
	checkout := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		command := exec.Command("git", append([]string{"-C", checkout, "-c", "user.name=Test", "-c", "user.email=test@example.com"}, args...)...)
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	git("init", "--quiet")
	writeInstructionFile(t, filepath.Join(checkout, "AGENTS.md"), "  Repository rules.\n")
	git("add", "AGENTS.md")
	git("commit", "--quiet", "-m", "Base")
	base := git("rev-parse", "HEAD")

	// The worker edits and even commits its own instructions.
	writeInstructionFile(t, filepath.Join(checkout, "AGENTS.md"), "Worker rules.")
	git("commit", "--quiet", "-am", "Worker edit")

	text, err := worker.CommittedInstructions(t.Context(), checkout, base)
	if err != nil || text != "Repository rules." {
		t.Fatalf("committedInstructions = %q, %v; want the base commit's file", text, err)
	}

	git("rm", "--quiet", "AGENTS.md")
	symlink(t, "README.md", filepath.Join(checkout, "AGENTS.md"))
	writeInstructionFile(t, filepath.Join(checkout, "README.md"), "Linked.")
	git("add", "AGENTS.md", "README.md")
	git("commit", "--quiet", "-m", "Symlink")
	if text, err := worker.CommittedInstructions(t.Context(), checkout, git("rev-parse", "HEAD")); err == nil || text != "" {
		t.Fatalf("committedInstructions = %q, %v; want a symbolic link rejected", text, err)
	}

	git("rm", "--quiet", "AGENTS.md")
	writeInstructionFile(t, filepath.Join(checkout, "AGENTS.md"), strings.Repeat("x", maxRepositoryInstructions+1))
	git("add", "AGENTS.md")
	git("commit", "--quiet", "-m", "Large")
	if text, err := worker.CommittedInstructions(t.Context(), checkout, git("rev-parse", "HEAD")); err == nil || text != "" {
		t.Fatalf("committedInstructions = %q, %v; want a large file rejected", text, err)
	}

	git("rm", "--quiet", "AGENTS.md")
	git("commit", "--quiet", "-m", "Without instructions")
	if text, err := worker.CommittedInstructions(t.Context(), checkout, git("rev-parse", "HEAD")); err != nil || text != "" {
		t.Fatalf("committedInstructions = %q, %v; want no text and no error", text, err)
	}
}
