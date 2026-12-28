package core

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// A review uses the same three comparisons as request_changes. Capture the
// untracked source bytes before the writer starts another request.
type reviewSnapshot struct {
	sourceText    map[string]string
	support       map[string]string
	instructions  string
	documents     []reviewFile
	sourceProblem string
	codeDigest    string
	tooLarge      bool
	Changes       WorktreeChanges    `json:"changes"`
	Untracked     []reviewFile       `json:"untracked_files,omitempty"`
	BinaryFiles   []ReviewBinaryFile `json:"binary_files,omitempty"`
	Incomplete    string             `json:"incomplete,omitempty"`
	// Diff and CommitLog belong to a snapshot of a read-only worker started
	// with diff_base. The log goes to commits.txt, not the manifest.
	Diff      *DiffBase `json:"diff_base,omitempty"`
	CommitLog string    `json:"-"`
}

type reviewFile struct {
	Path         string `json:"path"`
	SnapshotFile string `json:"snapshot_file"`
	Content      string `json:"-"`
	Symlink      bool   `json:"symlink,omitempty"`
	Executable   bool   `json:"executable,omitempty"`
}

type finishEvidence struct {
	worktreeOutcome RequestWorktreeOutcome
	reviewCheckout  RequestRevision
	revision        RequestRevision
	snapshot        *reviewSnapshot
	// interrupted: the service stopped during the request's check, so the
	// request must stay unfinished for recovery.
	interrupted bool
}

func (s *Service) captureFinish(run *workerRun, request *requestRun, runError error) finishEvidence {
	s.mu.Lock()
	blocked := request.wipBlocked != ""
	s.mu.Unlock()
	if blocked {
		return finishEvidence{}
	}

	// The check comes first. A check that left the worktree as it was gives
	// the revision from before it, so what changed meanwhile still shows.
	checked := s.runChecks(run, request, runError)
	if checked.interrupted {
		return finishEvidence{interrupted: true}
	}
	result := finishEvidence{revision: s.finishedRevision(run)}
	if checked.revision != nil {
		result.revision = *checked.revision
	}
	s.mu.Lock()
	w, start, options := run.worker, s.changesStartLocked(request), request.request.Reviewer
	correction := request.request.CorrectionRootID != ""
	s.mu.Unlock()
	if w.ReviewOf != "" {
		result.reviewCheckout = s.reviewCheckout(request)
	}
	if !options.requested() || w.Role != writing || runError != nil || request.isCanceled() || start.sameCapture(result.revision) {
		return result
	}

	ctx, cancel := context.WithTimeout(s.context, 30*time.Second)
	defer cancel()
	stop := context.AfterFunc(request.cancelContext, cancel)
	defer stop()

	s.mu.Lock()
	task, _ := s.reviewTaskLocked(w, request.request)
	s.mu.Unlock()
	snapshot := captureReviewSnapshot(ctx, w, result.revision, options, task)
	if snapshot.Incomplete != "" || snapshot.hasChanges() || correction {
		result.snapshot = snapshot
	}
	return result
}

// changesStartLocked is the revision the changes of a request are measured
// from. For a request that interrupted others it is the start of the first
// request it stopped in a row: the stopped requests left their partial
// changes in the worktree, and nothing else reviews them. The same holds for
// a request that restarted another: the predecessor's work stands in the
// worktree, as a WIP commit when the restart made one, and the new worker may
// have nothing left to change. Without it a new request that changes nothing
// would skip the review as unchanged. A stopped request whose start was not
// recorded gives an empty revision, which never matches, so the review runs.
func (s *Service) changesStartLocked(request *requestRun) RequestRevision {
	start := request.request.Revision
	for id := predecessorID(request.request); id != ""; {
		stopped, ok := s.requests[id]
		if !ok {
			break
		}
		start = stopped.request.Revision
		id = predecessorID(stopped.request)
	}

	return start
}

// predecessorID names the request whose partial work a request carries on:
// the one its message interrupted or its restart replaced.
func predecessorID(r Request) string {
	if r.InterruptedRequestID != "" {
		return r.InterruptedRequestID
	}
	return r.RestartOf
}

// Inspect outside the service mutex, including when the last reviewer failed at startup.
func (s *Service) reviewCheckout(reviewer *requestRun) RequestRevision {
	s.mu.Lock()
	var writer Worker
	if s.activeCorrectionLocked(reviewer.request) != nil {
		parent := s.requests[reviewer.request.Review.WriterRequestID]
		if original, err := s.workerLocked(parent.request.WorkerID); err == nil {
			writer = original.worker
		}
	}
	s.mu.Unlock()
	if writer.Worktree == nil {
		return RequestRevision{}
	}
	return correctionRevision(s.context, writer)
}

func newReviewCapture() *reviewCapture {
	return &reviewCapture{binaries: make(map[string]ReviewBinaryFile), untrackedSizes: make(map[string]int64)}
}

func captureReviewSnapshot(ctx context.Context, w Worker, revision RequestRevision, options ReviewerOptions, task string) *reviewSnapshot {
	capture := newReviewCapture()
	changes := inspectWorktree(ctx, w, inspectionOptions{review: capture})
	// The snapshot has no live checkout paths or Git registrations.
	changes.Path = ""
	changes.Revision = revision

	source := snapshotSource{worker: w}
	if w.Worktree != nil {
		source.checkout = w.Worktree.Path
		source.current = func() RequestRevision { return worktreeRevision(ctx, w.Worktree, w.ID) }
	}
	snapshot := finishSnapshot(ctx, capture, changes, revision, source, options)
	if snapshot.Incomplete == "" && !snapshot.hasChanges() {
		// An empty patch cannot support a review of a hidden local edit.
		dirty := revision.uncommitted(ctx, source.checkout)
		switch {
		case dirty == nil:
			snapshot.Incomplete = "Empty patch. Cannot verify local files against HEAD. Inspect the worktree before review."
		case *dirty:
			snapshot.Incomplete = "Empty patch. Local files or executable modes differ from HEAD. Preserve the worktree and commit intended changes before review."
		}
		snapshot.sourceProblem = snapshot.Incomplete
	}
	if snapshot.Incomplete == "" {
		snapshot.captureStandards(ctx, source.checkout, task)
	}
	return snapshot
}

// snapshotSource is the checkout a snapshot is taken from and how to read its
// revision again after the capture. worker is only used for the code digest
// of a correction loop.
type snapshotSource struct {
	worker   Worker
	checkout string
	current  func() RequestRevision
}

// finishSnapshot reads the untracked files and applies the size budget to the
// changes an inspection collected.
func finishSnapshot(ctx context.Context, capture *reviewCapture, changes WorktreeChanges, revision RequestRevision, source snapshotSource, options ReviewerOptions) *reviewSnapshot {
	snapshot := &reviewSnapshot{Changes: changes}
	switch {
	case changes.Unavailable != "":
		snapshot.Changes.Revision.Unavailable = true
		snapshot.Incomplete = changes.Unavailable
	case !revision.canMatch():
		snapshot.Incomplete = "Cannot match the captured changes to a recorded checkout revision."
	default:
		if err := snapshot.captureFiles(ctx, capture, source, options); err != nil {
			snapshot.Incomplete = err.Error()
		}
	}

	for _, binary := range capture.binaries {
		snapshot.BinaryFiles = append(snapshot.BinaryFiles, binary)
	}
	slices.SortFunc(snapshot.BinaryFiles, func(a, b ReviewBinaryFile) int {
		return strings.Compare(a.Path, b.Path)
	})

	if capture.bytes > reviewBudgetBytes {
		snapshot.tooLarge = true
		snapshot.Incomplete = fmt.Sprintf("change too large to review: %.1f MiB of %d MiB (%d bytes)",
			float64(capture.bytes)/(1<<20), reviewBudgetBytes>>20, capture.bytes)
	}

	return snapshot
}

func (s *reviewSnapshot) hasChanges() bool {
	c := s.Changes
	return len(c.Committed.Files)+len(c.Staged.Files)+len(c.Unstaged.Files)+len(c.Untracked) != 0
}

func (s *reviewSnapshot) captureFiles(ctx context.Context, capture *reviewCapture, source snapshotSource, options ReviewerOptions) error {
	if capture.submodules {
		capture.incomplete(errors.New("The captured patch omits submodule content."))
	}

	root, err := os.OpenRoot(source.checkout)
	if err != nil {
		return err
	}
	defer root.Close()

	for _, name := range s.Changes.Untracked {
		if err := ctx.Err(); err != nil {
			return err
		}

		file, err := capture.untrackedFile(ctx, root, name)
		if err != nil {
			capture.incomplete(fmt.Errorf("incomplete capture of %q: %w", name, err))
		} else if file != nil {
			s.Untracked = append(s.Untracked, *file)
		}
	}

	if capture.partial == nil && capture.bytes <= reviewBudgetBytes && options.CorrectionRounds > 0 {
		s.codeDigest, capture.partial = correctionCodeDigest(ctx, root, source.worker, s.Changes.Untracked)
	}

	if !source.current().sameCapture(s.Changes.Revision) {
		s.Changes.Revision.Unavailable = true
		return errors.New("The writer's checkout changed during snapshot capture.")
	}

	return capture.partial
}

func (capture *reviewCapture) untrackedFile(ctx context.Context, root *os.Root, name string) (*reviewFile, error) {
	file := reviewFile{Path: name}
	if !utf8.ValidString(name) {
		return nil, errors.New("file name cannot be represented in the review")
	}

	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}

	content := capture.patch()
	if info.Mode()&os.ModeSymlink != 0 {
		file.Symlink = true
		target, err := root.Readlink(name)
		if err != nil {
			return nil, err
		}

		content.Write([]byte(target))
	} else {
		if !info.Mode().IsRegular() {
			return nil, errors.New("not a regular source file")
		}

		file.Executable = info.Mode()&0111 != 0
		src, err := openRevisionFile(root, name, info)
		if err != nil {
			return nil, err
		}
		defer src.Close()

		reader := bufio.NewReaderSize(revisionReader{ctx, src}, binaryProbeBytes)
		prefix, err := reader.Peek(int(min(info.Size(), binaryProbeBytes)))
		if err != nil {
			return nil, err
		}
		kind, err := reviewBinaryType(prefix)
		if err != nil {
			return nil, err
		}
		if kind != "" {
			capture.binaries[name] = binaryFileMetadata(name, kind, info.Size())
			return nil, nil
		}

		if _, err := io.Copy(content, reader); err != nil {
			return nil, err
		}
	}

	capture.bytes += content.size
	capture.untrackedSizes[name] = content.size
	if content.truncated() {
		return nil, nil
	}

	file.Content = content.text.String()
	if !utf8.ValidString(file.Content) || strings.ContainsRune(file.Content, 0) {
		return nil, errors.New("file cannot be represented as source text")
	}

	return &file, nil
}
