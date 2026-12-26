package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

type jointCheckBase struct {
	path, ref, common, head, format string
}

func readJointCheckBase(ctx context.Context, path string) (jointCheckBase, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	gitPath, err := jointGit(ctx, path, "rev-parse", "--show-toplevel")
	if err != nil {
		return jointCheckBase{}, fmt.Errorf("locate the target checkout: %w", err)
	}
	path, err = filepath.EvalSymlinks(gitPath)
	if err != nil {
		return jointCheckBase{}, err
	}
	ref, err := jointGit(ctx, path, "symbolic-ref", "--quiet", "HEAD")
	if err != nil || !strings.HasPrefix(ref, "refs/heads/") {
		return jointCheckBase{}, fmt.Errorf("target checkout %s must have a local branch checked out", path)
	}
	head, err := jointGit(ctx, path, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return jointCheckBase{}, err
	}
	if _, err := cleanJointRevision(ctx, path, head); err != nil {
		return jointCheckBase{}, fmt.Errorf("target %s at %s: %w", ref, path, err)
	}
	common, err := jointCommonDir(ctx, path)
	if err != nil {
		return jointCheckBase{}, err
	}
	format, err := jointGit(ctx, path, "rev-parse", "--show-object-format")
	if err != nil {
		return jointCheckBase{}, err
	}
	return jointCheckBase{path: path, ref: ref, common: common, head: head, format: format}, nil
}

func jointCommonDir(ctx context.Context, path string) (string, error) {
	dir, err := jointGit(ctx, path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(dir)
}

func jointGitCommand(ctx context.Context, path string, args ...string) *exec.Cmd {
	return reviewGitCommand(ctx, path, []string{
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_ATTR_NOSYSTEM=1",
		"GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=", "LC_ALL=C",
	}, args...)
}

func jointGit(ctx context.Context, path string, args ...string) (string, error) {
	return readGitOutput(jointGitCommand(ctx, path, args...), path, args)
}

func buildJointCheckout(ctx context.Context, checkout string, base jointCheckBase, writers []JointCheckWriter) (RequestRevision, error) {
	if err := os.Mkdir(checkout, 0700); err != nil {
		return RequestRevision{}, err
	}
	if _, err := jointGit(ctx, checkout, "init", "--quiet", "--template=", "--object-format="+base.format); err != nil {
		return RequestRevision{}, err
	}

	// Copy only objects reachable from the pinned commits. No source refs,
	// worktree registrations, hooks, remote or alternate remain in the copy.
	heads := []string{base.head}
	for i := range writers {
		writer := &writers[i]
		ref := "refs/heads/" + writer.Branch
		head, err := jointGit(ctx, base.path, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
		if err != nil || head != writer.Revision.Head {
			return RequestRevision{}, fmt.Errorf("writer %s, request %s: branch %s no longer identifies inspected HEAD %s", writer.WorkerID, writer.RequestID, ref, writer.Revision.Head)
		}
		tree, err := jointGit(ctx, base.path, "rev-parse", "--verify", head+"^{tree}")
		if err != nil || tree != writer.Revision.Tree {
			return RequestRevision{}, fmt.Errorf("writer %s, request %s: inspected checkout content differs from committed tree at %s", writer.WorkerID, writer.RequestID, head)
		}
		heads = append(heads, head)
	}
	args := []string{"pack-objects", "--quiet", "--revs", filepath.Join(checkout, ".git", "objects", "pack", "joint")}
	pack := jointGitCommand(ctx, base.path, args...)
	pack.Stdin = strings.NewReader(strings.Join(heads, "\n") + "\n")
	if _, err := readGitOutput(pack, base.path, args); err != nil {
		return RequestRevision{}, err
	}
	if _, err := jointGit(ctx, checkout, "checkout", "--quiet", "--detach", base.head); err != nil {
		return RequestRevision{}, err
	}
	if _, err := cleanJointRevision(ctx, checkout, base.head); err != nil {
		return RequestRevision{}, err
	}
	for i := range writers {
		if err := mergeJointWriter(ctx, checkout, base.head, &writers[i]); err != nil {
			return RequestRevision{}, fmt.Errorf("writer %s, request %s, branch %s: %w", writers[i].WorkerID, writers[i].RequestID, writers[i].Branch, err)
		}
	}
	return cleanJointRevision(ctx, checkout, "HEAD")
}

func mergeJointWriter(ctx context.Context, checkout, base string, writer *JointCheckWriter) error {
	head := writer.Revision.Head
	mergeBase, err := jointGit(ctx, checkout, "merge-base", "--all", "HEAD", head)
	if err != nil || mergeBase != base || head == base {
		return fmt.Errorf("HEAD %s has no independent changes from the shared base %s", head, base)
	}
	writer.Files, err = jointChangedFiles(ctx, checkout, base, head)
	if err != nil {
		return err
	}
	if len(writer.Files) == 0 {
		return fmt.Errorf("HEAD %s has no file changes from the shared base %s", head, base)
	}
	_, err = jointGit(ctx, checkout, "-c", "user.name=Better Orchestrator Joint Check", "-c", "user.email=joint-check@localhost",
		"-c", "maintenance.auto=false", "merge", "--no-ff", "--no-edit", "--no-gpg-sign", head)
	if err != nil {
		unmerged, _ := jointGit(ctx, checkout, "diff", "--name-only", "--diff-filter=U", "-z")
		if files := splitGitRecords(unmerged, "\x00"); len(files) > 0 {
			return fmt.Errorf("joint merge conflicts in %q", files)
		}
		return err
	}
	return nil
}

func jointChangedFiles(ctx context.Context, checkout, from, to string) ([]string, error) {
	output, err := jointGit(ctx, checkout, "diff", "--no-ext-diff", "--no-renames", "--name-only", "-z", from, to, "--")
	return splitGitRecords(output, "\x00"), err
}

func jointCheckOperation(ctx context.Context, path string) error {
	gitDir, err := jointGit(ctx, path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	operation, err := sandbox.OperationInProgress(sandbox.GitMetadata{GitDir: gitDir})
	if err != nil {
		return err
	}
	if operation != "" {
		return &sandbox.InProgressError{Operation: operation}
	}
	return nil
}

func cleanJointRevision(ctx context.Context, path, commit string) (RequestRevision, error) {
	if err := jointCheckOperation(ctx, path); err != nil {
		return RequestRevision{}, err
	}
	tree, err := jointGit(ctx, path, "rev-parse", "--verify", commit+"^{tree}")
	if err != nil {
		return RequestRevision{}, err
	}
	entries, err := jointGit(ctx, path, "ls-tree", "-r", "-z", tree)
	if err != nil {
		return RequestRevision{}, err
	}
	for _, entry := range splitGitRecords(entries, "\x00") {
		if strings.HasPrefix(entry, "160000 ") {
			return RequestRevision{}, errors.New("joint-check requires a tree without submodules")
		}
	}
	revision, err := readRequestRevision(ctx, path)
	if err != nil {
		return RequestRevision{}, err
	}
	if !revision.canMatch() || revision.Unborn || revision.Changes != "" || revision.Tree != tree ||
		(commit != "HEAD" && revision.Head != commit) {
		return RequestRevision{}, errors.New("checkout changed, is dirty, or cannot be verified against its committed tree")
	}
	return revision, nil
}
