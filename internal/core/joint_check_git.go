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
	revision                        RequestRevision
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
	revision, err := cleanJointRevision(ctx, path, head)
	if err != nil {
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
	return jointCheckBase{path: path, ref: ref, common: common, head: head, format: format, revision: revision}, nil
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
	if err := initCheckCheckout(ctx, checkout, base.path, base.format); err != nil {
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
		heads = append(heads, head)
	}
	args := []string{"pack-objects", "--quiet", "--revs", filepath.Join(checkout, ".git", "objects", "pack", "joint")}
	pack := jointGitCommand(ctx, base.path, args...)
	pack.Stdin = strings.NewReader(strings.Join(heads, "\n") + "\n")
	if _, err := readGitOutput(pack, base.path, args); err != nil {
		return RequestRevision{}, err
	}
	for _, writer := range writers {
		if err := materializeJointRevision(ctx, checkout, writer.Revision); err != nil {
			return RequestRevision{}, fmt.Errorf("writer %s, request %s: %w", writer.WorkerID, writer.RequestID, err)
		}
	}
	if err := materializeJointRevision(ctx, checkout, base.revision); err != nil {
		return RequestRevision{}, fmt.Errorf("target %s: %w", base.ref, err)
	}
	for i := range writers {
		if err := mergeJointWriter(ctx, checkout, base.head, &writers[i]); err != nil {
			return RequestRevision{}, fmt.Errorf("writer %s, request %s, branch %s: %w", writers[i].WorkerID, writers[i].RequestID, writers[i].Branch, err)
		}
	}
	if _, err := jointGit(ctx, checkout, "checkout-index", "--force", "-u", "--all"); err != nil {
		return RequestRevision{}, err
	}
	return cleanJointRevision(ctx, checkout, "HEAD")
}

func materializeJointRevision(ctx context.Context, checkout string, expected RequestRevision) error {
	if _, err := jointGit(ctx, checkout, "checkout", "--quiet", "--detach", expected.Head); err != nil {
		return err
	}
	// Files whose blobs did not change may still have different attributes.
	if _, err := jointGit(ctx, checkout, "checkout-index", "--force", "-u", "--all"); err != nil {
		return err
	}
	revision, err := cleanJointRevision(ctx, checkout, expected.Head)
	if err != nil {
		return err
	}
	if revision.exactMatch(expected) != "verified" {
		return fmt.Errorf("cannot reproduce checkout bytes at %s with the available Git attributes and built-in line-ending settings", expected.Head)
	}
	return nil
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
	if revision.Changes != "" {
		if err := jointCheckGitFilter(ctx, path); err != nil {
			return RequestRevision{}, err
		}
	}
	if !revision.canMatch() || revision.Unborn || revision.Changes != "" ||
		(commit != "HEAD" && revision.Head != commit) {
		return RequestRevision{}, errors.New("checkout changed, is dirty, or cannot be verified against its committed tree")
	}
	return revision, nil
}

// Inspect attributes without running a configured filter to decide whether
// Git's filter-free status can distinguish checkout conversion from dirt.
func jointCheckGitFilter(ctx context.Context, path string) error {
	files, err := jointGit(ctx, path, "ls-files", "-z")
	if err != nil {
		return err
	}
	args := []string{"check-attr", "--cached", "-z", "--stdin", "filter"}
	cmd := jointGitCommand(ctx, path, args...)
	cmd.Stdin = strings.NewReader(files)
	attributes, err := readGitOutput(cmd, path, args)
	if err != nil {
		return err
	}
	records := splitGitRecords(attributes, "\x00")
	for i := 2; i < len(records); i += 3 {
		switch records[i] {
		case "unspecified", "unset", "set":
		default:
			return fmt.Errorf("cannot verify cleanliness without running Git filter %q for %q", records[i], records[i-2])
		}
	}
	return nil
}

func initCheckCheckout(ctx context.Context, checkout, source, format string) error {
	if err := os.Mkdir(checkout, 0700); err != nil {
		return err
	}
	if _, err := jointGit(ctx, checkout, "init", "--quiet", "--template=", "--object-format="+format); err != nil {
		return err
	}
	// Copy only Git's built-in line-ending settings. External filters and
	// repository-local attributes are not brought into the disposable checkout.
	for _, setting := range []struct{ key, fallback string }{
		{key: "core.autocrlf", fallback: "false"}, {key: "core.eol", fallback: "native"},
	} {
		value, err := reviewGit(ctx, source, nil, "config", "--default", setting.fallback, "--get", setting.key)
		if err != nil {
			return err
		}
		if _, err := jointGit(ctx, checkout, "config", "--local", setting.key, strings.TrimSuffix(value, "\n")); err != nil {
			return err
		}
	}

	return nil
}

// Copy just the commit and its tree. No mutable test outputs, local filters,
// hooks, alternates or registrations are shared with the source checkout.
func materializeCase(ctx context.Context, checkout, source string, revision RequestRevision) error {
	if revision.Changes != "" || !revision.canMatch() {
		return errors.New("required cases need a verifiable committed revision")
	}
	format, err := jointGit(ctx, source, "rev-parse", "--show-object-format")
	if err != nil {
		return err
	}
	if err := initCheckCheckout(ctx, checkout, source, format); err != nil {
		return err
	}
	objects, err := jointGit(ctx, source, "rev-list", "--objects", "--no-object-names", "--no-walk", revision.Head)
	if err != nil {
		return err
	}
	args := []string{"pack-objects", "--quiet", filepath.Join(checkout, ".git", "objects", "pack", "case")}
	pack := jointGitCommand(ctx, source, args...)
	pack.Stdin = strings.NewReader(objects + "\n")
	if _, err := readGitOutput(pack, source, args); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(checkout, ".git", "shallow"), []byte(revision.Head+"\n"), 0600); err != nil {
		return err
	}
	return materializeJointRevision(ctx, checkout, revision)
}
