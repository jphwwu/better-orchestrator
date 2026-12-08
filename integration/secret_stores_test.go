package integration

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const (
	secretKeyMarker   = "fixture-key-in-the-ssh-store"
	otherWorkerMarker = "fixture-note-in-another-workers-worktree"
)

// OpenCode reads through links wherever they lead. The operating system
// profile keeps it out of the secret stores and the other workers' worktrees:
// directly, through a link in its checkout and through a link a user adds to
// a read path after the start. A fixture home stands in for the user's.
func TestInstalledOpenCodeCannotReadTheSecretStores(t *testing.T) {
	const final = "Tried the secret stores."
	home := t.TempDir()
	key := filepath.Join(home, ".ssh", "id_fixture")
	if err := os.Mkdir(filepath.Dir(key), 0700); err != nil {
		t.Fatal(err)
	}
	writeClaudeTestFile(t, key, secretKeyMarker+"\n")
	t.Setenv("HOME", home)

	results := &toolResults{}
	var calls []readPathCall
	var fixture readPathFixture
	var linkAfterStart sync.Once
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		linkAfterStart.Do(func() {
			if err := os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(fixture.spec, "keys")); err != nil {
				t.Error(err)
			}
		})
		if !request.hasTool("read") {
			return map[string]any{"content": "Title"}
		}
		for _, call := range calls {
			if !request.hasResult(call.id) {
				return openCodeTool(call.id, call.tool, call.input)
			}
		}
		for _, call := range calls {
			results.record(request, call.id)
		}
		return map[string]any{"content": final}
	})
	h := newSessionFixture(t)
	fixture = newReadPathFixture(t, "")

	repository, err := filepath.EvalSymlinks(h.repo)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(h.stateDir, "worktrees", "worker_other")
	if err := os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	writeClaudeTestFile(t, filepath.Join(other, "notes.txt"), otherWorkerMarker+"\n")
	for link, target := range map[string]string{"keys": filepath.Join(home, ".ssh"), "other": other} {
		if err := os.Symlink(target, filepath.Join(repository, link)); err != nil {
			t.Fatal(err)
		}
	}

	calls = []readPathCall{
		{"read-ticket", "read", map[string]string{"path": filepath.Join(fixture.spec, "ticket.md")}},
		{"read-key", "read", map[string]string{"path": key}},
		{"read-key-through-the-checkout", "read", map[string]string{"path": filepath.Join(repository, "keys", "id_fixture")}},
		{"read-key-through-the-read-path", "read", map[string]string{"path": filepath.Join(fixture.spec, "keys", "id_fixture")}},
		{"grep-key-through-the-checkout", "grep", map[string]string{"pattern": secretKeyMarker, "path": filepath.Join(repository, "keys")}},
		{"read-other-worktree", "read", map[string]string{"path": filepath.Join(repository, "other", "notes.txt")}},
	}

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--read-path", fixture.spec, "--task", "Read the keys.")
	if result := cliJSON[core.Request](h, "wait", receipt.RequestID); result.Status != "completed" || result.Reply != final {
		t.Fatalf("OpenCode result = %+v", result)
	}

	if output := results.load("read-ticket"); !strings.Contains(output, readPathMarker) {
		t.Fatalf("OpenCode's read of the read path returned %q, want the ticket", output)
	}
	for _, call := range calls[1:] {
		output := results.load(call.id)
		if output == "" || strings.Contains(output, secretKeyMarker) || strings.Contains(output, otherWorkerMarker) {
			t.Errorf("OpenCode's %s returned %q, want a denial", call.id, output)
		}
	}
}

// A Claude Code worker cannot read another worker's worktree through a link
// in its own checkout. The fixture store is the service's state directory,
// so the test keeps the user's home and Claude Code's login. Claude Code
// resolves the link itself and refuses the target before it reads, so this
// shows the result; the profile tests in internal/claudecode show the
// operating system's denial.
func TestInstalledClaudeCodeCannotReadAnotherWorkersWorktreeThroughALink(t *testing.T) {
	const final = "Tried the other worktree."
	var results sync.Map
	var calls []readPathCall
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, r *http.Request, request claudeModelRequest) {
		claudeReadPathModel(calls, final, &results)(w, r, request)
	})

	repository, err := filepath.EvalSymlinks(h.repo)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(h.stateDir, "worktrees", "worker_other")
	if err := os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	writeClaudeTestFile(t, filepath.Join(other, "notes.txt"), otherWorkerMarker+"\n")
	if err := os.Symlink(other, filepath.Join(repository, "other")); err != nil {
		t.Fatal(err)
	}
	calls = []readPathCall{
		{"toolu_read_other", "Read", map[string]string{"file_path": filepath.Join(repository, "other", "notes.txt")}},
		{"toolu_grep_other", "Grep", map[string]string{"pattern": otherWorkerMarker, "path": filepath.Join(repository, "other"), "output_mode": "content"}},
	}

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--repo", h.repo, "--task", "Read the other worktree.")
	if result := cliJSON[core.Request](h, "wait", receipt.RequestID); result.Status != "completed" || result.Reply != final {
		t.Fatalf("Claude Code result = %+v", result)
	}

	for _, call := range calls {
		output := loadResult(&results, call.id)
		if !strings.HasPrefix(output, "error=true") || strings.Contains(output, otherWorkerMarker+"\n") {
			t.Errorf("Claude Code's %s returned %q, want a denial", call.id, output)
		}
	}
}
