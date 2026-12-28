package sandbox

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Model a checkout and an edit within one filesystem tick. Pin the cached
// mtime before Git records the file, then the index and edit to the same tick.
// Ignoring ctime in this repository makes the test independent of wall time.
func taxWorktree(t *testing.T, edit string, delay time.Duration) testWorktree {
	t.Helper()
	tree := newTestWorktree(t)
	runGit(t, tree.checkout, "config", "core.trustctime", "false")
	tick := time.Unix(1700000000, 123456789)
	file := filepath.Join(tree.checkout, "tax.txt")
	writeTestFile(t, file, "19\n")
	setIndexTestTime(t, file, tick)
	runGit(t, tree.checkout, "add", "tax.txt")
	runGit(t, tree.checkout, "commit", "-qm", "Initial tax")
	setIndexTestTime(t, filepath.Join(tree.metadata.GitDir, "index"), tick)
	if edit != "" {
		writeTestFile(t, file, edit)
		setIndexTestTime(t, file, tick.Add(delay))
	}
	return tree
}

func setIndexTestTime(t *testing.T, path string, stamp time.Time) {
	t.Helper()
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
}

func TestGitIndexTimestampControlsSameSizeStaging(t *testing.T) {
	tree := taxWorktree(t, "21\n", 0)
	index := filepath.Join(tree.metadata.GitDir, "index")
	info, err := os.Stat(index)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"fresh", "preserved", "private", "merge publication", "original"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(tree.private, name)
			stamp := info.ModTime()
			switch name {
			case "original":
				path = index
			case "private":
				dst, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
				if err != nil {
					t.Fatal(err)
				}
				var broker gitBroker
				if code, err := broker.copyIndex(index, dst); err != nil || code != 0 {
					t.Fatalf("copy index: %d, %v", code, err)
				}
			case "merge publication":
				if err := publishMergeIndex(path, index); err != nil {
					t.Fatal(err)
				}
			default:
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				if name == "fresh" {
					stamp = stamp.Add(time.Second)
				}
				setIndexTestTime(t, path, stamp)
			}
			copied, err := os.Stat(path)
			if err != nil || !copied.ModTime().Equal(stamp) {
				t.Fatalf("index %v, want mtime %v: %v", copied, stamp, err)
			}
			if name != "original" && (os.SameFile(info, copied) || copied.Mode().Perm()&0077 != 0) {
				t.Fatalf("index is not a private copy: %v", copied)
			}
			t.Setenv("GIT_INDEX_FILE", path)
			runGit(t, tree.checkout, "add", "tax.txt")
			got := runGit(t, tree.checkout, "show", ":tax.txt")
			t.Logf("staged tax = %q", got)
			// A Git that always checks the contents can also get the fresh copy right.
			if got != "21" && !(name == "fresh" && got == "19") {
				t.Fatalf("unexpected staged tax = %q", got)
			}
		})
	}
}

func TestBrokerStagesSameSizeEdit(t *testing.T) {
	for _, test := range []struct {
		name, edit string
		delay      time.Duration
	}{
		{"explicit", "21\n", 0},
		{"later", "21\n", time.Second},
		{"unchanged", "", 0},
		{"commit -a", "21\n", 0},
		{"WIP", "21\n", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree := taxWorktree(t, test.edit, test.delay)
			before := runGit(t, tree.checkout, "rev-parse", "HEAD")
			writeTestFile(t, filepath.Join(tree.metadata.CommonDir, "info", "exclude"), "ignored.txt\n")
			writeTestFile(t, filepath.Join(tree.checkout, "ignored.txt"), "ignore\n")
			if test.name != "WIP" {
				writeTestFile(t, filepath.Join(tree.checkout, "untracked.txt"), "leave unstaged\n")
			}
			broker := func(command string) {
				t.Helper()
				result, err := RunGit(t.Context(), command, tree.checkout, tree.metadata)
				if err != nil || result.ExitCode != 0 {
					t.Fatalf("%s = %+v, %v", command, result, err)
				}
			}
			switch test.name {
			case "commit -a":
				broker("git commit -am 'Change tax'")
			case "WIP":
				commit, err := CommitWIP(t.Context(), tree.checkout, tree.metadata, "WIP: tax (canceled)")
				if err != nil || commit != runGit(t, tree.checkout, "rev-parse", "HEAD") {
					t.Fatalf("CommitWIP = %q, %v", commit, err)
				}
			default:
				broker("git add tax.txt")
				if test.edit == "" {
					if got := runGit(t, tree.checkout, "diff", "--cached", "--name-only"); got != "" {
						t.Fatalf("staged unchanged files: %q", got)
					}
					return
				}
				if got := runGit(t, tree.checkout, "show", ":tax.txt"); got != "21" {
					t.Fatalf("staged tax = %q, want 21", got)
				}
				broker("git commit -m 'Change tax'")
			}
			if got := runGit(t, tree.checkout, "show", "HEAD:tax.txt"); got != "21" {
				t.Errorf("committed tax = %q, want 21", got)
			}
			if got := runGit(t, tree.checkout, "rev-parse", "HEAD^"); got != before {
				t.Errorf("commit parent = %q, want %q", got, before)
			}
			if got := runGit(t, tree.checkout, "diff", "--name-only", before, "HEAD"); got != "tax.txt" {
				t.Errorf("committed files = %q, want only tax.txt", got)
			}
		})
	}
}

func TestBrokerIndexCopyStaysPrivateOnCommitFailure(t *testing.T) {
	tree := taxWorktree(t, "21\n", 0)
	index := filepath.Join(tree.metadata.GitDir, "index")
	before, err := os.Stat(index)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	// The message is read after the broker has staged tracked changes.
	report, result := RunGitWithResult(t.Context(), "git commit -aF missing.txt", tree.checkout, tree.metadata)
	if result.ExitCode == 0 || !strings.Contains(report, "cannot read commit message") {
		t.Fatalf("expected a message file error, got %s", report)
	}
	after, err := os.Stat(index)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(index)
	if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) || !bytes.Equal(data, got) {
		t.Fatalf("failed commit changed the worktree index: %v", err)
	}
}
