package core

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// DiffBase records what a read-only worker started with diff_base reviews:
// the checkout's changes since BaseCommit. Ref is the caller's spelling of the
// base. MergeBase is the common ancestor of BaseCommit and HeadCommit, the
// point the committed patch starts from, like a pull request's diff. Snapshot
// is the directory holding the patches, the commit log and the manifest, and
// Incomplete says why the capture does not show the whole change.
type DiffBase struct {
	Ref        string `json:"ref"`
	BaseCommit string `json:"base_commit"`
	MergeBase  string `json:"merge_base"`
	HeadCommit string `json:"head_commit"`
	Snapshot   string `json:"snapshot,omitempty"`
	Incomplete string `json:"incomplete,omitempty"`
	// Paths are the Git pathspecs that narrow the capture; empty means the whole change.
	Paths       []string `json:"paths,omitempty"`
	CommitFiles bool     `json:"commit_files,omitempty"`
}

func (d *DiffBase) clone() *DiffBase {
	if d == nil {
		return nil
	}
	clone := *d
	clone.Paths = slices.Clone(d.Paths)
	return &clone
}

// resolveDiffBase resolves the ref and the checkout's HEAD to commits once, so
// the snapshot, the task and the recorded result name the same two. It does
// not fetch, so a remote-tracking ref is as current as the last fetch.
func resolveDiffBase(ctx context.Context, repository, ref string) (*DiffBase, error) {
	if strings.HasPrefix(ref, "-") {
		return nil, fmt.Errorf("diff_base %q is not a Git ref", ref)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	commit, err := gitOutput(ctx, repository, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return nil, fmt.Errorf("diff_base %q does not resolve to a commit in %s; fetch first if it is a remote ref", ref, repository)
	}
	head, err := gitOutput(ctx, repository, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return nil, fmt.Errorf("diff_base needs a committed HEAD in %s", repository)
	}
	mergeBase, err := gitOutput(ctx, repository, "merge-base", commit, head)
	if err != nil {
		return nil, fmt.Errorf("diff_base %q and HEAD of %s have no common ancestor", ref, repository)
	}

	return &DiffBase{Ref: ref, BaseCommit: commit, MergeBase: mergeBase, HeadCommit: head}, nil
}

// diffCaptureStepLimit bounds each step of a diff capture, so a slow step on a
// busy machine does not use up the time of the ones after it. A test lowers it.
var diffCaptureStepLimit = 30 * time.Second

func captureStep(ctx context.Context, step func(context.Context)) {
	ctx, cancel := context.WithTimeout(ctx, diffCaptureStepLimit)
	defer cancel()
	step(ctx)
}

// captureDiff captures the snapshot a worker is started with. It tries once
// more when it lacks the changes or one steady revision of the checkout. Without
// the changes it returns an error: a reviewer that starts without a diff can
// report a change clean that it never saw. A snapshot that has the changes but
// misses parts of them is returned and names those in Incomplete.
func captureDiff(ctx context.Context, checkout string, diff DiffBase) (*reviewSnapshot, error) {
	snapshot := captureDiffSnapshot(ctx, checkout, diff)
	if snapshot.Changes.Revision.Unavailable && ctx.Err() == nil {
		snapshot = captureDiffSnapshot(ctx, checkout, diff)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if reason := snapshot.Changes.Unavailable; reason != "" {
		return nil, fmt.Errorf("the changes since %q could not be captured, so the worker did not start; start a new worker to try again: %s", diff.Ref, reason)
	}

	return snapshot, nil
}

// captureDiffSnapshot captures the same snapshot as a built-in review of the
// checkout, against the merge base: committed, staged and unstaged patches,
// untracked source files and the changed binary files listed by path, size and
// type, within the review's size budget. It adds the log of the commits from
// the base to HEAD. A capture that cannot show the whole change says so in
// Incomplete.
func captureDiffSnapshot(ctx context.Context, checkout string, diff DiffBase) *reviewSnapshot {
	capture := newReviewCapture()
	var revision RequestRevision
	captureStep(ctx, func(ctx context.Context) { revision = checkoutRevision(ctx, checkout) })
	changes := WorktreeChanges{BaseCommit: diff.MergeBase}
	var commitLog string
	var logTruncated bool
	switch {
	case revision.Head != "" && revision.Head != diff.HeadCommit:
		changes.Unavailable = "HEAD of the checkout moved from " + diff.HeadCommit + " to " + revision.Head + " after the start resolved it."
	default:
		capture.pathspecs = diff.Paths
		tree := &Worktree{Path: checkout, BaseCommit: diff.MergeBase}
		// The log comes first so that a change over the budget still has it.
		var err error
		captureStep(ctx, func(ctx context.Context) { commitLog, logTruncated, err = capture.commitLog(ctx, checkout, diff) })
		if err == nil {
			captureStep(ctx, func(ctx context.Context) {
				err = changes.inspect(ctx, tree, inspectionOptions{review: capture, head: diff.HeadCommit})
			})
		}
		if err != nil {
			changes.Unavailable = fmt.Sprintf("Worktree changes unavailable: %s", err)
		}
	}
	// The snapshot has no live checkout paths.
	changes.Path = ""
	changes.Revision = revision

	var snapshot *reviewSnapshot
	captureStep(ctx, func(ctx context.Context) {
		source := snapshotSource{checkout: checkout, current: func() RequestRevision { return checkoutRevision(ctx, checkout) }}
		snapshot = finishSnapshot(ctx, capture, changes, revision, source, ReviewerOptions{})
	})
	snapshot.Diff, snapshot.CommitLog = diff.clone(), commitLog
	if snapshot.tooLarge {
		captureStep(ctx, func(ctx context.Context) {
			snapshot.Incomplete += largestPathsNote(ctx, checkout, diff, capture.untrackedSizes)
		})
	}

	// A size or revision warning from finishSnapshot can supersede the
	// capture's first error. Always tell the worker about missing paths.
	if diff.CommitFiles && logTruncated {
		snapshot.Incomplete = strings.TrimSpace(snapshot.Incomplete + " The commit log is truncated at 1 MiB and the commit file lists are incomplete.")
	}

	return snapshot
}

// commitLogBudgetBytes is the most of the review budget the commit log takes,
// so a long history leaves room for the patches.
const commitLogBudgetBytes = 1 << 20

// commitLog reads the log of the commits after the base up to HEAD into the
// review budget. A log the budget cuts short leaves the capture incomplete.
func (capture *reviewCapture) commitLog(ctx context.Context, checkout string, diff DiffBase) (string, bool, error) {
	env, err := reviewGitEnvironment(ctx, checkout)
	if err != nil {
		return "", false, err
	}

	out := capture.patch()
	out.limit = min(out.limit, commitLogBudgetBytes)
	args := []string{"log", "--no-color", "--no-decorate", "--no-show-signature", "--format=medium"}
	if diff.CommitFiles {
		// Keep every commit even when no path matches. Compare merges with
		// their first parent and list both paths of a rename like the patches.
		args = append(args, "--full-history", "--sparse", "--diff-merges=first-parent", "--name-status",
			"--no-ext-diff", "--no-textconv", "--no-renames", "--ignore-submodules=dirty")
	}
	args = append(args, diff.BaseCommit+".."+diff.HeadCommit, "--")
	if diff.CommitFiles {
		args = append(args, diff.Paths...)
	}
	command := reviewGitCommand(ctx, checkout, env, args...)
	var stderr strings.Builder
	command.Stdout, command.Stderr = out, &stderr
	if err := command.Run(); err != nil {
		return "", false, fmt.Errorf("read Git log: %w: %s", err, strings.TrimSpace(stderr.String()))
	}

	capture.bytes += out.size
	text := out.text.String()
	if out.truncated() && diff.CommitFiles {
		// Never report a prefix of a path as a changed file.
		text = text[:strings.LastIndexByte(text, '\n')+1]
	} else if out.truncated() {
		capture.incomplete(fmt.Errorf("The commit log is truncated at %d bytes.", out.limit))
	}

	return text, out.truncated(), nil
}

// diffPreamble tells a worker where its snapshot is and what it compares. The
// task follows it.
func (d *DiffBase) preamble() string {
	if d == nil || d.Snapshot == "" {
		return ""
	}

	var text strings.Builder
	fmt.Fprintf(&text, "This checkout is read-only and you cannot run Git. Better Orchestrator captured what changed in it as files in %s. "+
		"They compare %s (%s) with HEAD (%s) of the checkout, from their merge base %s:\n",
		d.Snapshot, d.Ref, d.BaseCommit, d.HeadCommit, d.MergeBase)
	text.WriteString("- committed.patch: the commits since the merge base.\n")
	text.WriteString("- staged.patch and unstaged.patch: the checkout's uncommitted changes.\n")
	text.WriteString("- commits.txt: the log of the commits after " + d.BaseCommit + " up to HEAD.\n")
	if d.CommitFiles {
		text.WriteString("  Each commit lists matching paths with Git status letters. Merges compare with their first parent. Renames appear as deletions and additions.\n")
	}
	text.WriteString("- changes.json: the changed files and the copies of untracked files (snapshot_file). " +
		"Changed binary files appear there by path, size and type; their contents are unavailable.\n")
	text.WriteString(snapshotNavigation + "\n")
	text.WriteString("Start with any path focus in the task. The index covers captured text across all paths. Check the remaining changed paths for findings relevant to the task and state any paths or areas you left unreviewed.\n")
	if len(d.Paths) > 0 {
		fmt.Fprintf(&text, "The capture is narrowed to the Git pathspecs %q. Changes elsewhere are outside this snapshot. State the filter when reporting the review scope.\n", d.Paths)
	}
	if d.Incomplete != "" {
		text.WriteString("The capture is incomplete: " + d.Incomplete + " Say so wherever it limits your answer.\n")
	}

	return text.String() + "\n"
}

// writeDiffSnapshot captures the diff of a read-only worker's checkout and
// writes it into the worker's snapshot directory. It returns the worker's
// DiffBase with the directory, resolved as the runtimes see it, and what the
// capture left incomplete.
func (s *Service) writeDiffSnapshot(ctx context.Context, w Worker, checkout string) (*DiffBase, error) {
	snapshot, err := captureDiff(ctx, checkout, *w.DiffBase)
	if err != nil {
		return nil, err
	}
	if err := s.writeReviewSnapshot(ctx, w, snapshot); err != nil {
		return nil, err
	}
	// State paths may use a symlink such as /tmp on macOS. Runtimes check the
	// directories they may read against the canonical path.
	resolved, err := filepath.EvalSymlinks(s.reviewDirectory(w.ID))
	if err != nil {
		return nil, fmt.Errorf("resolve diff snapshot: %w", err)
	}

	diff := w.DiffBase.clone()
	diff.Snapshot, diff.Incomplete = resolved, snapshot.Incomplete
	return diff, nil
}

// removeDiffSnapshot removes the snapshot directory of a worker started with
// diff_base, once the worker is closed or its start failed. A service restart
// keeps it: the restored worker still reads it.
func (s *Service) removeDiffSnapshot(w Worker) {
	if w.DiffBase == nil {
		return
	}
	// A failed Mkdir can mean an unrelated directory already existed.
	// Never remove a path taken from a record without its marker.
	path := s.reviewDirectory(w.ID)
	marker, err := os.Lstat(filepath.Join(path, ".owned-by-"+w.ID))
	if err != nil || !marker.Mode().IsRegular() {
		return
	}
	if err := os.RemoveAll(path); err != nil {
		log.Printf("remove diff snapshot for %s: %v", w.ID, err)
	}
}

// removeStaleDiffSnapshots removes the snapshot directories of diff_base
// workers that no longer need them: the worker is closed or unknown, as after
// a crash between closing a worker and removing its directory. It runs once at
// startup, before any worker runs. A directory counts only with the marker of
// its own worker and the commits file that only a diff_base snapshot has, so
// the snapshots of the built-in review and unrelated entries stay.
func (s *Service) removeStaleDiffSnapshots() {
	entries, err := os.ReadDir(s.stateDir)
	if err != nil {
		return
	}

	for _, entry := range entries {
		id, found := strings.CutPrefix(entry.Name(), ".review-")
		if !found || !entry.IsDir() {
			continue
		}

		path := filepath.Join(s.stateDir, entry.Name())
		if marker, err := os.Lstat(filepath.Join(path, ".owned-by-"+id)); err != nil || !marker.Mode().IsRegular() {
			continue
		}
		if commits, err := os.Lstat(filepath.Join(path, "commits.txt")); err != nil || !commits.Mode().IsRegular() {
			continue
		}
		// A worker set aside keeps its snapshot like an open one.
		if s.setAside[id] || slices.ContainsFunc(s.workers, func(run *workerRun) bool { return run.worker.ID == id && !run.worker.Closed }) {
			continue
		}

		if err := os.RemoveAll(path); err != nil {
			log.Printf("remove stale diff snapshot %s: %v", path, err)
		}
	}
}
