package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// RequestRevision describes the checkout when a request starts.
type RequestRevision struct {
	Head              string `json:"head,omitempty"`
	Changes           string `json:"changes,omitempty"`
	Tree              string `json:"tree,omitempty"`
	MissingSubmodules bool   `json:"missing_submodules,omitempty"`
	TreeUnavailable   bool   `json:"tree_unavailable,omitempty"`
	TreeError         string `json:"tree_error,omitempty"`
	Unborn            bool   `json:"unborn,omitempty"`
	Unavailable       bool   `json:"unavailable,omitempty"`
}

// Git can miss an executable bit or trust a stale stat cache. A missing
// comparison is unknown, even when Git reported no changes.
func (r RequestRevision) uncommitted(ctx context.Context, checkout string) *bool {
	if r.Unavailable {
		return nil
	}
	dirty := r.Changes != ""
	if dirty {
		return &dirty
	}
	if !r.canMatch() || r.Tree == "" {
		return nil
	}
	tree := commitContentTree(ctx, checkout, r.Head)
	if tree == "" {
		return nil
	}
	dirty = tree != r.Tree
	return &dirty
}

func (r RequestRevision) task(task string, dirty *bool) string {
	state := "HEAD " + r.Head
	switch {
	case r.Unborn:
		state = "no commits yet"
	case r.Head == "":
		return "Request revision: unavailable.\n\n" + task
	}

	switch {
	case r.Unavailable || r.TreeUnavailable || r.Tree == "" || (!r.Unborn && r.Changes == "" && dirty == nil):
		state += ", uncommitted changes unavailable."
	case r.Changes != "":
		state += ", changes " + r.Changes + "."
	case dirty != nil && *dirty:
		state += ", local files or executable modes differ from HEAD. Preserve local changes."
	default:
		state += " (clean)."
	}

	return "Request revision: " + state + "\n\n" + task
}

func (s *Service) recordRequestRevision(run *workerRun, request *requestRun, checkout string) error {
	ctx, cancel := context.WithTimeout(s.context, 15*time.Second)
	defer cancel()
	stop := context.AfterFunc(request.cancelContext, cancel)
	defer stop()

	s.mu.Lock()
	w, review := run.worker, request.request.Review
	correction := w.Role == writing && request.request.CorrectionRootID != ""
	s.mu.Unlock()
	var revision RequestRevision
	if review != nil && w.ReviewOf != "" {
		revision = review.Revision
	} else if correction {
		revision = correctionRevision(ctx, w)
	} else {
		revision = checkoutRevision(ctx, checkout)
	}

	// A reviewer receives a snapshot directory, not the writer's Git checkout.
	var dirty *bool
	if w.ReviewOf == "" {
		dirty = revision.uncommitted(ctx, checkout)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	request.startDirty = dirty
	next := request.request
	next.Revision = revision
	if correction {
		if err := s.confirmCorrectionLocked(request, revision); err != nil {
			return err
		}
	}
	return s.saveRequest(&request.request, next)
}

func (s *Service) finishedRevision(run *workerRun) RequestRevision {
	s.mu.Lock()
	tree, id := run.worker.Worktree, run.worker.ID
	s.mu.Unlock()
	if tree == nil {
		return RequestRevision{}
	}

	return worktreeRevision(s.context, tree, id)
}

func checkoutRevision(ctx context.Context, checkout string) RequestRevision {
	revision, err := readRequestRevision(ctx, checkout)
	revision.Unavailable = err != nil
	return revision
}

func worktreeRevision(ctx context.Context, tree *Worktree, workerID string) RequestRevision {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := verifyWorktree(ctx, tree, workerID); err != nil {
		return RequestRevision{Unavailable: true}
	}
	return checkoutRevision(ctx, tree.Path)
}

// A matching commit and content digest can belong to a different branch.
func correctionRevision(ctx context.Context, w Worker) RequestRevision {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	revision := worktreeRevision(ctx, w.Worktree, w.ID)
	if revision.Unavailable {
		return revision
	}

	ref, err := symbolicHead(ctx, w.Worktree.Path)
	if err != nil || ref != "refs/heads/"+w.Worktree.Branch {
		revision.Unavailable = true
	}

	return revision
}

func readRequestRevision(ctx context.Context, checkout string) (RequestRevision, error) {
	env, err := reviewGitEnvironment(ctx, checkout)
	if err != nil {
		return RequestRevision{}, err
	}

	env = append(env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(checkout))
	// Keep Git out of submodule worktrees. Each gets its own filter overrides
	// before we inspect it below.
	status, err := reviewGit(ctx, checkout, env, "status", "--porcelain=v2", "--branch", "--no-ahead-behind",
		"-z", "--no-renames", "--ignore-submodules=dirty", "--untracked-files=all")
	if err != nil {
		return RequestRevision{}, err
	}

	revision := RequestRevision{}
	records := splitGitRecords(status, "\x00")
	for _, record := range records {
		if head, ok := strings.CutPrefix(record, "# branch.oid "); ok {
			if head == "(initial)" {
				revision.Unborn = true
			} else {
				revision.Head = head
			}
			break
		}
	}
	if revision.Head == "" && !revision.Unborn {
		return revision, errors.New("Git did not report HEAD")
	}
	// Git lists a directory with the layout of a repository as ordinary
	// files, but takes it for a repository with the worker's configuration
	// as soon as a git command runs inside it, as with a nested .git below.
	if embedded := sandbox.EmbeddedRepository(checkout); embedded != "" {
		return revision, fmt.Errorf("cannot read revision of embedded repository %q", embedded)
	}

	root, err := os.OpenRoot(checkout)
	if err != nil {
		return revision, err
	}
	defer root.Close()

	index, err := reviewGit(ctx, checkout, env, "ls-files", "-v", "--stage", "-z")
	if err != nil {
		return revision, err
	}
	entries := splitGitRecords(index, "\x00")

	digest := sha256.New()
	for _, record := range records {
		if strings.HasPrefix(record, "# ") {
			continue
		}

		if err := hashRevisionEntry(ctx, root, digest, record); err != nil {
			revision.MissingSubmodules = hasMissingSubmodule(root, entries)
			return revision, err
		}
	}
	gitlinks, err := revision.hashSubmoduleRevisions(ctx, root, entries, digest)
	if err != nil {
		revision.MissingSubmodules = revision.MissingSubmodules || hasMissingSubmodule(root, entries)
		return revision, err
	}

	changes := digest.Sum(nil)
	empty := sha256.Sum256(nil)
	if !bytes.Equal(changes, empty[:]) {
		revision.Changes = hex.EncodeToString(changes)
	}

	objectIDLength := len(revision.Head)
	if revision.Unborn {
		format, err := reviewGit(ctx, checkout, env, "rev-parse", "--show-object-format")
		if err != nil {
			return revision, err
		}
		if strings.TrimSpace(format) == "sha256" {
			objectIDLength = sha256.Size * 2
		}
	}

	revision.Tree, revision.TreeError = checkoutContentTree(ctx, root, objectIDLength, records, entries, gitlinks)
	// Keep HEAD and the legacy changes digest even when no tree can represent
	// the checkout. Its parent may still need them for a submodule digest.
	revision.TreeUnavailable = revision.TreeError != ""
	return revision, nil
}

// Porcelain v2 includes the index object IDs and modes. For entries changed
// outside the index, add a digest of the actual contents.
func hashRevisionEntry(ctx context.Context, root *os.Root, digest hash.Hash, record string) error {
	writeRevisionField(digest, record)
	if path, ok := strings.CutPrefix(record, "? "); ok {
		if strings.HasSuffix(path, "/") {
			// Only a nested repository is listed as a directory. The worker
			// controls its configuration, and Git would apply it here,
			// outside any sandbox.
			return fmt.Errorf("cannot read revision of untracked repository %q", path)
		}
		return hashRevisionFile(ctx, root, digest, path)
	}

	fieldCount := 9
	worktreeMode := 5
	if strings.HasPrefix(record, "u ") {
		fieldCount = 11
		worktreeMode = 6
	}
	fields := strings.SplitN(record, " ", fieldCount)
	if len(fields) != fieldCount || len(fields[1]) != 2 || len(fields[2]) != 4 {
		return errors.New("unexpected Git status entry")
	}

	if fields[1][1] == '.' || fields[worktreeMode] == "000000" || fields[2][0] == 'S' {
		return nil
	}
	return hashRevisionFile(ctx, root, digest, fields[fieldCount-1])
}

type checkoutGitlink struct {
	commit  string
	problem string
}

func indexGitlink(entry string) (commit, path string, ok bool) {
	_, metadataAndPath, _ := strings.Cut(entry, " ")
	metadata, path, found := strings.Cut(metadataAndPath, "\t")
	if !found || !strings.HasPrefix(metadata, "160000 ") || !strings.HasSuffix(metadata, " 0") {
		return "", "", false
	}
	return strings.TrimSuffix(strings.TrimPrefix(metadata, "160000 "), " 0"), path, true
}

// When hashing fails, still check for missing modules without running Git inside them.
func hasMissingSubmodule(root *os.Root, entries []string) bool {
	for _, entry := range entries {
		if _, path, ok := indexGitlink(entry); ok {
			initialized, err := initializedReviewSubmodule(filepath.Join(root.Name(), path))
			if err == nil && !initialized {
				return true
			}
		}
	}
	return false
}

func (r *RequestRevision) hashSubmoduleRevisions(ctx context.Context, root *os.Root, entries []string, digest hash.Hash) (map[string]checkoutGitlink, error) {
	gitlinks := make(map[string]checkoutGitlink)
	for _, entry := range entries {
		commit, path, ok := indexGitlink(entry)
		if !ok {
			continue
		}

		submodule := filepath.Join(root.Name(), path)
		initialized, err := initializedReviewSubmodule(submodule)
		if err != nil {
			return nil, err
		}
		if !initialized {
			r.MissingSubmodules = true
			// A deinitialized module leaves an empty directory for its index gitlink.
			dir, err := root.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
			if err == nil {
				_, err = dir.Readdirnames(1)
				dir.Close()
			}
			switch err {
			case io.EOF:
				gitlinks[path] = checkoutGitlink{commit: commit}
			case nil:
				gitlinks[path] = checkoutGitlink{problem: "cannot verify a nonempty uninitialized submodule"}
			default:
				gitlinks[path] = checkoutGitlink{problem: treeReadProblem("cannot inspect uninitialized submodule", err)}
			}
			continue
		}

		revision, err := readRequestRevision(ctx, submodule)
		if err != nil {
			return nil, err
		}
		gitlinks[path] = revision.checkedGitlink(ctx, submodule)
		if revision.Changes == "" && commit == revision.Head {
			continue
		}

		writeRevisionField(digest, "submodule")
		writeRevisionField(digest, path)
		writeRevisionField(digest, revision.Head)
		writeRevisionField(digest, revision.Changes)
	}
	return gitlinks, nil
}

// A gitlink describes checked-out files only when their raw tree matches
// the commit, including nested modules. TreeError is already sanitized.
func (r RequestRevision) checkedGitlink(ctx context.Context, submodule string) checkoutGitlink {
	if r.TreeError != "" {
		return checkoutGitlink{problem: "submodule: " + r.TreeError}
	}
	if !r.canMatch() {
		return checkoutGitlink{problem: "no verifiable submodule commit"}
	}
	tree, err := reviewGit(ctx, submodule, []string{"GIT_NO_LAZY_FETCH=1"}, "rev-parse", "--verify", r.Head+"^{tree}")
	if err != nil {
		return checkoutGitlink{problem: treeReadProblem("cannot resolve the submodule commit tree", err)}
	}
	if strings.TrimSpace(tree) != r.Tree {
		return checkoutGitlink{problem: "submodule checkout differs from its commit"}
	}
	return checkoutGitlink{commit: r.Head}
}

func hashRevisionFile(ctx context.Context, root *os.Root, digest hash.Hash, path string) error {
	info, err := root.Lstat(path)
	if err != nil {
		return err
	}

	if info.Mode()&os.ModeSymlink != 0 {
		target, err := root.Readlink(path)
		if err != nil {
			return err
		}
		writeRevisionField(digest, "symlink")
		writeRevisionField(digest, target)
		return nil
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("cannot read revision of non-regular file %q", path)
	}

	file, err := openRevisionFile(root, path, info)
	if err != nil {
		return err
	}
	defer file.Close()

	content := sha256.New()
	if _, err := io.Copy(content, revisionReader{ctx, file}); err != nil {
		return err
	}
	writeRevisionField(digest, fmt.Sprint(info.Mode()&0111 != 0))
	writeRevisionField(digest, hex.EncodeToString(content.Sum(nil)))
	return nil
}

func openRevisionFile(root *os.Root, path string, info os.FileInfo) (*os.File, error) {
	file, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}

	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() {
		file.Close()
		return nil, fmt.Errorf("file changed while reading revision: %q", path)
	}

	return file, nil
}

func writeRevisionField(digest hash.Hash, value string) {
	_, _ = io.WriteString(digest, value)
	_, _ = digest.Write([]byte{0})
}

type revisionReader struct {
	context.Context
	io.Reader
}

func (r revisionReader) Read(buffer []byte) (int, error) {
	if err := r.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(buffer)
}
