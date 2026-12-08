package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// A review uses the same three comparisons as request_changes. Capture the
// untracked source bytes before the writer starts another request.
type reviewSnapshot struct {
	codeDigest string
	Changes    WorktreeChanges `json:"changes"`
	Untracked  []reviewFile    `json:"untracked_files,omitempty"`
	Incomplete string          `json:"incomplete,omitempty"`
}

type reviewFile struct {
	Path         string `json:"path"`
	SnapshotFile string `json:"snapshot_file"`
	Content      string `json:"-"`
	Symlink      bool   `json:"symlink,omitempty"`
	Executable   bool   `json:"executable,omitempty"`
}

type finishEvidence struct {
	reviewCheckout RequestRevision
	revision       RequestRevision
	snapshot       *reviewSnapshot
}

func (s *Service) captureFinish(run *workerRun, request *requestRun, runError error) finishEvidence {
	result := finishEvidence{revision: s.finishedRevision(run)}
	s.mu.Lock()
	w, start, options := run.worker, request.request.Revision, request.request.Reviewer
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

	snapshot := captureReviewSnapshot(ctx, w, result.revision, options)
	if snapshot.Incomplete != "" || snapshot.hasChanges() || correction {
		result.snapshot = snapshot
	}
	return result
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

func captureReviewSnapshot(ctx context.Context, w Worker, revision RequestRevision, options ReviewerOptions) *reviewSnapshot {
	changes := inspectWorktree(ctx, w, inspectionOptions{patch: true})
	// The snapshot has no live checkout paths or Git registrations.
	changes.Path = ""
	changes.Revision = revision
	snapshot := &reviewSnapshot{Changes: changes}
	switch {
	case changes.Unavailable != "":
		snapshot.Changes.Revision.Unavailable = true
		snapshot.Incomplete = changes.Unavailable
	case !revision.canMatch():
		snapshot.Incomplete = "Cannot match the captured changes to a recorded checkout revision."
	default:
		if err := snapshot.captureFiles(ctx, w, options); err != nil {
			snapshot.Incomplete = err.Error()
		}
	}
	return snapshot
}

func (s *reviewSnapshot) hasChanges() bool {
	c := s.Changes
	return len(c.Committed.Files)+len(c.Staged.Files)+len(c.Unstaged.Files)+len(c.Untracked) != 0
}

func (s *reviewSnapshot) captureFiles(ctx context.Context, w Worker, options ReviewerOptions) error {
	// Binary and submodule summaries omit contents, and the preview limits
	// each patch. A reviewer can report observations but cannot clear them.
	var partial error
	for _, diff := range []ChangeSet{s.Changes.Committed, s.Changes.Staged, s.Changes.Unstaged} {
		if diff.Truncated || !utf8.ValidString(diff.Patch) || strings.Contains(diff.Patch, "\nBinary files ") ||
			strings.Contains(diff.Patch, "\n+Subproject commit ") || strings.Contains(diff.Patch, "\n-Subproject commit ") ||
			strings.HasPrefix(diff.Patch, "Submodule ") || strings.Contains(diff.Patch, "\nSubmodule ") {
			partial = errors.New("The captured patch is truncated or omits binary or submodule content.")
		}
	}

	root, err := os.OpenRoot(w.Worktree.Path)
	if err != nil {
		return err
	}
	defer root.Close()

	const maxUntrackedBytes = 8 << 20
	remaining := int64(maxUntrackedBytes)
	for _, name := range s.Changes.Untracked {
		if err := ctx.Err(); err != nil {
			return err
		}

		file, err := captureReviewFile(ctx, root, name, remaining)
		if err != nil {
			if partial == nil {
				partial = fmt.Errorf("incomplete capture of %q: %w", name, err)
			}
			continue
		}

		s.Untracked = append(s.Untracked, file)
		remaining -= int64(len(file.Content))
	}

	if partial == nil && options.CorrectionRounds > 0 {
		s.codeDigest, partial = correctionCodeDigest(ctx, root, w, s.Changes.Untracked)
	}

	if !worktreeRevision(ctx, w.Worktree, w.ID).sameCapture(s.Changes.Revision) {
		s.Changes.Revision.Unavailable = true
		return errors.New("The writer's checkout changed during snapshot capture.")
	}
	return partial
}

func captureReviewFile(ctx context.Context, root *os.Root, name string, remaining int64) (reviewFile, error) {
	file := reviewFile{Path: name}
	if !utf8.ValidString(name) {
		return file, errors.New("file name cannot be represented in the review")
	}

	info, err := root.Lstat(name)
	if err != nil {
		return file, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		file.Symlink = true
		file.Content, err = root.Readlink(name)
		if err != nil {
			return file, err
		}
	} else {
		if !info.Mode().IsRegular() {
			return file, errors.New("not a regular source file")
		}
		file.Executable = info.Mode()&0111 != 0
		if info.Size() > remaining {
			return file, errors.New("untracked content exceeds the snapshot size limit")
		}

		src, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return file, err
		}
		defer src.Close()
		opened, err := src.Stat()
		if err != nil || !os.SameFile(info, opened) {
			return file, errors.New("file changed while opening it")
		}

		data, err := io.ReadAll(io.LimitReader(revisionReader{ctx, src}, remaining+1))
		if err != nil {
			return file, err
		}
		file.Content = string(data)
	}

	if int64(len(file.Content)) > remaining {
		return file, errors.New("untracked content exceeds the snapshot size limit")
	}
	if !utf8.ValidString(file.Content) || strings.ContainsRune(file.Content, 0) {
		return file, errors.New("binary content cannot be represented as source text")
	}
	return file, nil
}
