package integration

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type workerCheckout struct {
	Path         string `json:"path"`
	Branch       string `json:"branch"`
	MergeBaseRef string `json:"merge_base_ref,omitempty"`
	BaseRef      string `json:"base_ref"`
	BaseCommit   string `json:"base_commit"`
	Restored     bool   `json:"restored,omitempty"`
	CommonDir    string `json:"common_dir"`
	GitDir       string `json:"git_dir"`
}

type listedWorktrees struct {
	Workers []struct {
		ID         string          `json:"id"`
		Repository string          `json:"repository"`
		Role       string          `json:"role"`
		Worktree   *workerCheckout `json:"worktree"`
	} `json:"workers"`
}

func TestWritingWorkersHaveIndependentWorktrees(t *testing.T) {
	release := make(chan struct{})
	commands := map[string]string{
		"Write the first value.":  "printf first > shared.txt",
		"Write the second value.": "printf second > shared.txt",
	}
	h := newHarness(t, writingModel(commands, release))
	initialCommit := commitInitialFile(h)
	sourceRef := gitInCheckout(h, h.repo, "symbolic-ref", "HEAD")
	commonDir := gitInCheckout(h, h.repo, "rev-parse", "--absolute-git-dir")
	session := connectMCP(h)
	first := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "role": "writing", "task": "Write the first value.",
	})
	second := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Write the second value.")

	firstTree := waitForWritingCheckout(h, first.WorkerID)
	secondTree := waitForWritingCheckout(h, second.WorkerID)
	if firstTree.Path == secondTree.Path || firstTree.Branch == secondTree.Branch || firstTree.GitDir == secondTree.GitDir {
		t.Fatalf("writing workers share a checkout or branch: %+v and %+v", firstTree, secondTree)
	}

	commands["Write the first value."] +=
		"; printf escaped > " + shellPath(filepath.Join(h.repo, "escaped.txt")) +
			"; printf escaped > " + shellPath(filepath.Join(secondTree.Path, "escaped.txt"))
	close(release)
	for _, receipt := range []testReceipt{first, second} {
		if result := cliJSON[testRequest](h, "wait", receipt.RequestID); result.Status != "completed" {
			t.Fatalf("writing request failed: %+v", result)
		}
	}

	for tree, value := range map[workerCheckout]string{firstTree: "first", secondTree: "second"} {
		if tree.BaseRef != sourceRef || tree.BaseCommit != initialCommit || tree.CommonDir != commonDir {
			t.Errorf("incorrect source registration for %s: %+v", tree.Path, tree)
		}
		if got := gitInCheckout(h, tree.Path, "rev-parse", "--absolute-git-dir"); tree.GitDir != got {
			t.Errorf("recorded Git registration for %s = %s, want %s", tree.Path, tree.GitDir, got)
		}
		if got := readFile(t, filepath.Join(tree.Path, "shared.txt")); got != value {
			t.Errorf("%s: got %q, want %q", tree.Path, got, value)
		}
		if head := gitInCheckout(h, tree.Path, "rev-parse", "HEAD"); head != initialCommit {
			t.Errorf("%s: HEAD = %s, want %s", tree.Path, head, initialCommit)
		}
		if branch := gitInCheckout(h, tree.Path, "branch", "--show-current"); branch != tree.Branch {
			t.Errorf("%s: branch = %s, want %s", tree.Path, branch, tree.Branch)
		}
	}

	if got := readFile(t, filepath.Join(h.repo, "shared.txt")); got != "main" {
		t.Errorf("main checkout changed to %q", got)
	}
	if status := gitInCheckout(h, h.repo, "status", "--porcelain"); status != "" {
		t.Errorf("main checkout has changes: %s", status)
	}
	if _, err := os.Stat(filepath.Join(secondTree.Path, "escaped.txt")); !os.IsNotExist(err) {
		t.Errorf("another worker accessed %s: %v", secondTree.Path, err)
	}
}

func TestReadOnlyReviewUsesOriginalCheckout(t *testing.T) {
	release := make(chan struct{})
	writeBlocked := make(chan bool, 1)
	h := newHarness(t, readOnlyModel(release, writeBlocked))
	commitInitialFile(h)
	close(release)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "read-only", "--task", "Review the original checkout.")
	if result := cliJSON[testRequest](h, "wait", receipt.RequestID); result.Status != "completed" {
		t.Fatalf("review failed: %+v", result)
	}
	listing := cliJSON[listedWorktrees](h, "list")
	repo, err := filepath.EvalSymlinks(h.repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(listing.Workers) != 1 || listing.Workers[0].Repository != repo ||
		listing.Workers[0].Role != "read-only" || listing.Workers[0].Worktree != nil {
		t.Fatalf("read-only worker should use the original checkout: %+v", listing)
	}
	if entries := gitInCheckout(h, h.repo, "worktree", "list", "--porcelain"); strings.Count(entries, "worktree ") != 1 {
		t.Errorf("expected one Git checkout, got:\n%s", entries)
	}

	select {
	case blocked := <-writeBlocked:
		if !blocked {
			t.Error("the review command could write to the repository")
		}
	default:
		t.Error("the review command did not attempt to write")
	}
	if status := gitInCheckout(h, h.repo, "status", "--porcelain"); status != "" {
		t.Errorf("read-only worker changed the checkout: %s", status)
	}
}

func TestCompletedWritingWorkerRetainsFilesAndCommits(t *testing.T) {
	release := make(chan struct{})
	h := newHarness(t, writingModel(map[string]string{"Leave review notes.": "printf notes > notes.txt"}, release))
	base := commitInitialFile(h)
	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Leave review notes.")
	tree := waitForWritingCheckout(h, receipt.WorkerID)

	gitInCheckout(h, tree.Path, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "Checkpoint for review")
	checkpoint := gitInCheckout(h, tree.Path, "rev-parse", "HEAD")
	close(release)
	if result := cliJSON[testRequest](h, "wait", receipt.RequestID); result.Status != "completed" {
		t.Fatalf("writing request failed: %+v", result)
	}

	retained := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), receipt.WorkerID)
	if retained != tree {
		t.Fatalf("completion changed worktree identity: %+v vs %+v", retained, tree)
	}
	if got := gitInCheckout(h, retained.Path, "rev-parse", "HEAD"); got != checkpoint || got == base {
		t.Errorf("retained head = %s, want checkpoint %s after base %s", got, checkpoint, base)
	}
	if got := readFile(t, filepath.Join(retained.Path, "notes.txt")); got != "notes" {
		t.Errorf("retained notes = %q, want notes", got)
	}
}

func waitForWritingCheckout(h *harness, workerID string) workerCheckout {
	h.t.Helper()
	for {
		for _, worker := range cliJSON[listedWorktrees](h, "list").Workers {
			if worker.ID == workerID && worker.Worktree != nil {
				return *worker.Worktree
			}
		}
		select {
		case <-h.context.Done():
			h.t.Fatalf("worker %s got no worktree", workerID)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func findWritingCheckout(t *testing.T, listing listedWorktrees, workerID string) workerCheckout {
	t.Helper()
	for _, worker := range listing.Workers {
		if worker.ID == workerID && worker.Role == "writing" && worker.Worktree != nil {
			return *worker.Worktree
		}
	}
	t.Fatalf("missing worktree for %s in %+v", workerID, listing)
	return workerCheckout{}
}

func commitInitialFile(h *harness) string {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.repo, "shared.txt"), []byte("main"), 0600); err != nil {
		h.t.Fatal(err)
	}
	gitInCheckout(h, h.repo, "add", "shared.txt")
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Initial contents")
	return gitInCheckout(h, h.repo, "rev-parse", "HEAD")
}

func gitInCheckout(h *harness, directory string, args ...string) string {
	h.t.Helper()
	command := exec.CommandContext(h.context, "git", append([]string{"-C", directory}, args...)...)
	output, err := command.CombinedOutput()
	if err != nil {
		h.t.Fatalf("git %v in %s: %v\n%s", args, directory, err, output)
	}
	return strings.TrimSpace(string(output))
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(contents)
}

func shellPath(path string) string {
	return "'" + strings.ReplaceAll(path, "'", "'\"'\"'") + "'"
}

func writingModel(commands map[string]string, release <-chan struct{}) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}

		var payload struct {
			Input []struct {
				Type    string `json:"type"`
				Role    string `json:"role"`
				CallID  string `json:"call_id"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		command := ""
		for _, item := range payload.Input {
			if item.Type == "function_call_output" && item.CallID == "write-shared-file" {
				scriptedReply(w, r)
				return
			}
			if item.Role == "user" && len(item.Content) == 1 {
				command = commands[taskWithoutRevision(item.Content[0].Text)]
			}
		}
		if command == "" {
			http.Error(w, "missing writing task", http.StatusBadRequest)
			return
		}

		arguments, err := json.Marshal(map[string]any{"cmd": command, "login": false})
		if err != nil {
			panic(err)
		}
		writeResponse(w, "response-writing", map[string]any{
			"id": "function-writing", "type": "function_call", "name": "exec_command",
			"call_id": "write-shared-file", "arguments": string(arguments),
		})
	}
}

func TestWritingFollowUpRequiresItsOriginalCheckout(t *testing.T) {
	for _, mode := range []string{"live", "reopened", "moved"} {
		t.Run(mode, func(t *testing.T) {
			var modelCalls atomic.Int32
			h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				modelCalls.Add(1)
				scriptedReply(w, r)
			}))
			commitInitialFile(h)
			first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Start the writing worker.")
			if result := cliJSON[testRequest](h, "wait", first.RequestID); result.Status != "completed" {
				t.Fatalf("original request: %+v", result)
			}

			retry := []string{"submit", "--worker", first.WorkerID, "--task", "Remember this follow-up.", "--submission-id", "prior-follow-up"}
			previous := cliJSON[testReceipt](h, retry...)
			if result := cliJSON[testRequest](h, "wait", previous.RequestID); result.Status != "completed" {
				t.Fatalf("previous follow-up: %+v", result)
			}

			tree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), first.WorkerID)
			wantError := "ownership record"
			if mode == "moved" {
				moved := tree.Path + "-moved"
				gitInCheckout(h, h.repo, "worktree", "move", tree.Path, moved)
				if err := os.Mkdir(tree.Path, 0700); err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{".git", "shared.txt"} {
					data := readFile(t, filepath.Join(moved, name))
					if err := os.WriteFile(filepath.Join(tree.Path, name), []byte(data), 0600); err != nil {
						t.Fatal(err)
					}
				}
				wantError = "registration path"
			} else {
				gitInCheckout(h, h.repo, "worktree", "remove", tree.Path)
				gitInCheckout(h, h.repo, "worktree", "add", "--detach", tree.Path, "HEAD")
			}
			if mode == "reopened" {
				h.crash()
				h.startService()
			}

			if got := cliJSON[testReceipt](h, retry...); got != previous {
				t.Fatalf("replayed receipt = %+v, want %+v", got, previous)
			}
			next := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", "Work in the replacement checkout.")
			if result := cliJSON[testRequest](h, "wait", next.RequestID); result.Status != "failed" || !strings.Contains(result.Error, wantError) {
				t.Fatalf("replacement checkout request: %+v", result)
			}
			if got := modelCalls.Load(); got != 2 {
				t.Fatalf("model was called %d times, want only the original two requests", got)
			}
			if contents := readFile(t, filepath.Join(tree.Path, "shared.txt")); contents != "main" {
				t.Fatalf("replacement checkout changed: %q", contents)
			}
		})
	}
}
