package integration

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/local"
)

// A worker can write the configuration of a submodule in its worktree. The
// cleanup preview, which runs git outside any sandbox, must find the
// submodule's uncommitted change without running that configuration's
// clean filter, even when .gitmodules asks git to descend into it.
func TestCleanupPreviewDoesNotRunANestedRepositoryFilter(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	commitInitialFile(h)
	source := t.TempDir()
	gitInCheckout(h, source, "init", "--quiet")
	writeTestFile(t, filepath.Join(source, "payload.txt"), "Original\n")
	gitInCheckout(h, source, "add", "payload.txt")
	gitInCheckout(h, source, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Submodule contents")
	path := "modules/example"
	gitInCheckout(h, h.repo, "-c", "protocol.file.allow=always", "submodule", "add", source, path)
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Add submodule")

	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Prepare cleanup")
	if result := cliJSON[testRequest](h, "wait", worker.RequestID); result.Status != "completed" {
		t.Fatalf("request failed: %+v", result)
	}
	tree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), worker.WorkerID)
	gitInCheckout(h, tree.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init")

	// What a worker could write: a filter in the submodule's configuration,
	// an attribute selecting it, and a .gitmodules that never ignores the
	// submodule.
	marker := filepath.Join(t.TempDir(), "filter-ran")
	submodule := filepath.Join(tree.Path, path)
	gitInCheckout(h, submodule, "config", "filter.planted.clean", "touch "+shellPath(marker)+"; cat")
	writeTestFile(t, filepath.Join(submodule, ".gitattributes"), "payload.txt filter=planted\n")
	writeTestFile(t, filepath.Join(submodule, "payload.txt"), "Changed!\n") // same size: git has to hash it
	writeTestFile(t, filepath.Join(tree.Path, ".gitmodules"),
		"[submodule \""+path+"\"]\n\tpath = "+path+"\n\turl = "+source+"\n\tignore = none\n")

	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", h.stateDir)
	client, err := local.UserClient()
	if err != nil {
		t.Fatal(err)
	}
	preview, err := client.PreviewCleanup(context.Background(), worker.WorkerID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the cleanup preview ran the submodule's filter")
	}
	if !strings.Contains(strings.Join(preview.Changes, "\n"), path) {
		t.Errorf("the preview omitted the dirty submodule: %+v", preview.Changes)
	}
}
