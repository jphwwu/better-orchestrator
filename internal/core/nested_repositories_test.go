package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

func TestWritingWorkerQuarantineNotesAreExcludedOnlyWhilePresent(t *testing.T) {
	f, tree := startChangesFixture(t)
	target := t.TempDir()
	link := filepath.Join(tree.Path, "data[1]*")
	note := link + sandbox.QuarantineSuffix
	lookalike := "data1-other" + sandbox.QuarantineSuffix
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree.Path, lookalike), nil, 0600); err != nil {
		t.Fatal(err)
	}

	f.testEvent("completed", "true", nil)
	if info, err := os.Lstat(note); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("quarantine note missing: %v", err)
	}
	status, err := gitOutput(t.Context(), tree.Path, "status", "--porcelain", "--untracked-files=all")
	if err != nil || status != "?? "+lookalike {
		t.Errorf("worker status = %q, want just the unrelated file %q: %v", status, lookalike, err)
	}

	mainCheckout := filepath.Dir(tree.CommonDir)
	if err := os.WriteFile(filepath.Join(mainCheckout, filepath.Base(note)), nil, 0600); err != nil {
		t.Fatal(err)
	}
	status, err = gitOutput(t.Context(), mainCheckout, "status", "--porcelain", "--untracked-files=all")
	if err != nil || !strings.Contains(status, filepath.Base(note)) {
		t.Errorf("main checkout status = %q, want the same name visible: %v", status, err)
	}

	exclude := filepath.Join(tree.GitDir, "info", "exclude")
	patterns, err := os.ReadFile(exclude)
	if err != nil || !strings.Contains(string(patterns), sandbox.QuarantineSuffix) {
		t.Errorf("worktree exclude = %q, want a note pattern: %v", patterns, err)
	}
	if err := os.Remove(note); err != nil {
		t.Fatal(err)
	}
	finishChangesFixture(t, f)
	patterns, err = os.ReadFile(exclude)
	if (err != nil && !os.IsNotExist(err)) || strings.Contains(string(patterns), sandbox.QuarantineSuffix) {
		t.Errorf("worktree exclude = %q, want the stale pattern removed: %v", patterns, err)
	}

	if err := os.WriteFile(note, nil, 0600); err != nil {
		t.Fatal(err)
	}
	status, err = gitOutput(t.Context(), tree.Path, "status", "--porcelain", "--untracked-files=all")
	if err != nil || !strings.Contains(status, filepath.Base(note)) {
		t.Errorf("worker status = %q, want the re-created path visible: %v", status, err)
	}
}

func TestWritingWorkerBareRepositoryIsQuarantinedAfterToolCallsAndAtTheEnd(t *testing.T) {
	f, tree := startChangesFixture(t)
	quarantined := func(dir string) {
		t.Helper()
		if _, err := os.Lstat(filepath.Join(dir, "HEAD")); err == nil {
			t.Errorf("%s still has its HEAD", dir)
		}
		if _, err := os.Lstat(filepath.Join(dir, "HEAD"+sandbox.QuarantineSuffix)); err != nil {
			t.Errorf("%s has no quarantined HEAD: %v", dir, err)
		}
	}

	afterTool := filepath.Join(tree.Path, "after-tool")
	plantBareRepository(t, afterTool)
	f.req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "write", Kind: "exec", Call: "true", Status: "completed"})
	quarantined(afterTool)

	atEnd := filepath.Join(tree.Path, "at-end")
	plantBareRepository(t, atEnd)
	finishChangesFixture(t, f)
	quarantined(atEnd)

	if found := sandbox.NestedRepository(tree.Path); found != "" {
		t.Errorf("nested repository left at %s", found)
	}
}
