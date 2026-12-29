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
)

// originMain is the only ref that proves a writer's commits were taken over. A
// local branch does not: it may never leave this machine.
const originMain = "refs/remotes/origin/main"

// proofGit runs a Git command of the inclusion proof in the common Git
// directory. Replace refs, grafts, a stale commit graph and lazy fetches must
// not decide what the history holds. The attributes of the user and the system
// are not read.
func proofGit(ctx context.Context, commonDir string, args ...string) (string, error) {
	command := gitCommand(ctx, commonDir, append([]string{
		"--git-dir=.", "--no-replace-objects",
		"-c", "core.commitGraph=false", "-c", "core.attributesFile=" + os.DevNull,
	}, args...)...)
	command.Env = append(command.Env, "GIT_GRAFT_FILE="+os.DevNull, "GIT_ATTR_NOSYSTEM=1", "GIT_NO_LAZY_FETCH=1")

	start := time.Now()
	output, err := readGitOutput(command, commonDir, args)
	if stopped := cleanupContextError(ctx); stopped != nil {
		return "", fmt.Errorf("git %s interrupted after %s: %w", strings.Join(args, " "), time.Since(start).Round(time.Millisecond), stopped)
	}
	return output, err
}

// exitedWith reports whether err is a command that ran and exited with code.
func exitedWith(err error, code int) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == code
}

// isAncestor reports whether commit is reachable from descendant.
func isAncestor(ctx context.Context, commonDir, commit, descendant string) (bool, error) {
	_, err := proofGit(ctx, commonDir, "merge-base", "--is-ancestor", commit, descendant)
	if exitedWith(err, 1) {
		return false, nil
	}

	return err == nil, err
}

// proveInOriginMain returns the commit of origin/main, as last fetched, that
// holds the work of the branch at head, which started at base. The error says
// why there is no such proof. The local remote-tracking ref is the only
// evidence available here. The caller must refresh it before closing.
//
// The work is held when head is an ancestor of origin/main. A squash has no
// such ancestry; it counts when a commit of origin/main names head in the
// message Git writes for a squash, the branch has a net change and merging head
// into origin/main changes nothing.
func proveInOriginMain(ctx context.Context, commonDir, base, head string) (string, error) {
	_, err := proofGit(ctx, commonDir, "symbolic-ref", "--quiet", originMain)
	switch {
	case err == nil:
		return "", errors.New(originMain + " is a symbolic ref")
	case !exitedWith(err, 1):
		return "", err
	}
	origin, err := proofGit(ctx, commonDir, "rev-parse", "--verify", "--quiet", originMain+"^{commit}")
	if exitedWith(err, 1) {
		return "", errors.New(originMain + " does not exist")
	}
	if err != nil {
		return "", err
	}

	// A branch that was reset below its base is not the worker's work.
	if holds, err := isAncestor(ctx, commonDir, base, head); err != nil {
		return "", err
	} else if !holds {
		return "", errors.New("the branch no longer holds its base commit")
	}
	if holds, err := isAncestor(ctx, commonDir, head, origin); err != nil || holds {
		return origin, err
	}

	return origin, proveSquash(ctx, commonDir, base, head, origin)
}

func proveSquash(ctx context.Context, commonDir, base, head, origin string) error {
	bases, err := proofGit(ctx, commonDir, "merge-base", "--all", head, origin)
	if err != nil && !exitedWith(err, 1) {
		return err
	}
	if bases == "" || strings.Contains(bases, "\n") {
		return errors.New("there is no single merge base with " + originMain)
	}

	trees := make(map[string]string)
	for _, commit := range []string{base, head, origin, bases} {
		tree, err := proofGit(ctx, commonDir, "rev-parse", "--verify", commit+"^{tree}")
		if err != nil {
			return err
		}
		trees[commit] = tree
	}
	// Merging a branch without a net change never changes anything, so it
	// would prove nothing.
	if trees[head] == trees[base] || trees[head] == trees[bases] {
		return errors.New("the branch has commits but no net change, so a squash cannot be told apart")
	}
	// Equal files alone prove nothing: the same change can be made twice, and
	// commits added after a squash can cancel each other out.
	if named, err := namesSquashedTip(ctx, commonDir, head, origin); err != nil {
		return err
	} else if !named {
		return fmt.Errorf("no commit among the newest %d of %s that the branch does not hold "+
			"names the branch tip %s in Git's squash message", squashSearchLimit, originMain, head)
	}

	// info/attributes cannot be switched off, and a merge attribute can drop
	// one side of a change.
	info, err := os.ReadFile(filepath.Join(commonDir, "info", "attributes"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, line := range strings.Split(string(info), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			return errors.New("the repository has info/attributes, which could change a merge")
		}
	}

	// A configured driver replaces even a built-in one of the same name, such
	// as "text", so no merge runs while there is any.
	drivers, err := proofGit(ctx, commonDir, "config", "--null", "--name-only", "--get-regexp", `^merge\..*\.driver$`)
	if err != nil && !exitedWith(err, 1) {
		return err
	}
	if drivers != "" {
		return errors.New("a custom merge driver is configured, so the squash cannot be checked")
	}

	emptyTree, err := proofGit(ctx, commonDir, "hash-object", "-t", "tree", os.DevNull)
	if err != nil {
		return err
	}
	// Attributes come from an empty tree and the default driver is the built-in
	// text merge.
	merged, err := proofGit(ctx, commonDir, "--attr-source="+emptyTree,
		"-c", "merge.default=text", "-c", "merge.renormalize=false",
		"-c", "merge.renames=false", "-c", "merge.directoryRenames=false",
		"merge-tree", "--write-tree", head, origin)
	if err != nil && !exitedWith(err, 1) {
		return err
	}
	if err != nil || merged != trees[origin] {
		return fmt.Errorf("%s does not hold all changes of the branch", originMain)
	}

	return nil
}

// squashSearchLimit bounds how many commits of origin/main are searched for
// the message of a squash. An older squash stays unproven.
const squashSearchLimit = 1000

// namesSquashedTip reports whether a commit of origin that head does not reach
// has the message "git merge --squash" prepares, unchanged at its start, with
// head as the newest squashed commit. Git indents the messages it quotes, so
// only the list itself can match.
func namesSquashedTip(ctx context.Context, commonDir, head, origin string) (bool, error) {
	messages, err := proofGit(ctx, commonDir, "log", "-z", "--no-show-signature", "--format=%B",
		fmt.Sprintf("--max-count=%d", squashSearchLimit), head+".."+origin, "--")
	if err != nil {
		return false, err
	}
	want := "Squashed commit of the following:\n\ncommit " + head + "\n"
	for _, message := range splitGitRecords(messages, "\x00") {
		if strings.HasPrefix(message, want) {
			return true, nil
		}
	}

	return false, nil
}

// reflogHoldsLostCommits reports whether the reflog of ref, read in dir, lists
// a commit that head does not reach, such as one that an amend or a reset
// discarded.
func reflogHoldsLostCommits(ctx context.Context, commonDir, dir, ref, head string) (bool, error) {
	commits, err := gitOutput(ctx, dir, "rev-list", "-g", ref)
	if err != nil {
		return false, err
	}
	for _, commit := range splitGitRecords(commits, "\n") {
		holds, err := isAncestor(ctx, commonDir, commit, head)
		if err != nil || !holds {
			return true, err
		}
	}

	return false, nil
}
