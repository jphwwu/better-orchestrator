package sandbox

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var objectID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// Resolve only the recorded full name. A short spelling is a convenience
// for the caller and must never take part in Git's ambiguous ref lookup.
func acceptsMergeBase(recorded, requested string) bool {
	if requested == "" || strings.HasPrefix(requested, "-") {
		return false
	}
	if objectID.MatchString(recorded) {
		return requested == recorded
	}
	if !strings.HasPrefix(recorded, "refs/") {
		return false
	}
	if requested == recorded {
		return true
	}
	for _, prefix := range []string{"refs/heads/", "refs/remotes/", "refs/tags/"} {
		if short, ok := strings.CutPrefix(recorded, prefix); ok && requested == short {
			return true
		}
	}
	return false
}

// The broker owns this file in the protected per-worktree Git directory.
// It binds a conflict to its original parents even if the base advances.
const mergeParentsFile = "better-orchestrator-merge-parents"

func (b *gitBroker) checkMerge() error {
	ours, err := b.query([]string{"rev-parse", "--verify", "HEAD"}, 0)
	if err != nil {
		return err
	}
	theirs, err := os.ReadFile(filepath.Join(b.metadata.GitDir, "MERGE_HEAD"))
	if err != nil {
		return errors.New("no brokered merge in progress")
	}
	parents, err := os.ReadFile(filepath.Join(b.metadata.GitDir, mergeParentsFile))
	if err != nil || !objectID.MatchString(strings.TrimSpace(string(theirs))) || string(parents) != ours+string(theirs) {
		return errors.New("the merge in progress does not match the broker's recorded parents")
	}
	return nil
}

// merge performs the same three-way file merge without starting Git's
// stash or strategy helpers. The bool says the index must be published,
// including after a conflict or a failure to commit the merged files.
func (b *gitBroker) merge() (int, bool, error) {
	for _, name := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "MERGE_AUTOSTASH", "rebase-merge", "rebase-apply", "sequencer"} {
		if _, err := os.Lstat(filepath.Join(b.metadata.GitDir, name)); !errors.Is(err, os.ErrNotExist) {
			return 0, false, fmt.Errorf("cannot start a merge while %s exists or is inaccessible", name)
		}
	}
	drivers, err := b.query([]string{"config", "--no-includes", "--null", "--get-regexp", `^merge\..*\.driver$`}, 0, 1)
	if err != nil {
		return 0, false, err
	}
	if drivers != "" {
		return 0, false, errors.New("the broker cannot merge with configured external merge drivers")
	}

	base := b.metadata.MergeBase
	theirs, err := b.commitID(base)
	if err != nil {
		return 0, false, err
	}
	ours, err := b.commitID("HEAD")
	if err != nil {
		return 0, false, err
	}
	ancestors, err := b.query([]string{"merge-base", "--all", ours, theirs}, 0)
	if err != nil {
		return 0, false, err
	}
	bases := strings.Fields(ancestors)
	if slices.Contains(bases, theirs) {
		fmt.Fprintln(b.output, "Already up to date.")
		return 0, false, nil
	}

	// Do not introduce, move or remove gitlinks when merging. Check the
	// parents before allowing Git to edit any files in the worktree.
	changed, err := b.query([]string{"diff-tree", "-r", "--raw", "--no-color", "--no-renames", "--ignore-submodules=none", "-z", ours, theirs}, 0)
	if err != nil {
		return 0, false, err
	}
	records := strings.Split(changed, "\x00")
	for i := 0; i+1 < len(records); i += 2 {
		modes := strings.Fields(records[i])
		if len(modes) < 2 || modes[0] == ":160000" || modes[1] == "160000" {
			return 0, false, errors.New("the broker cannot merge a change to gitlinks")
		}
	}

	writer := *b
	rules, err := b.metadata.checkoutWriteRules(b.checkout, mergeBase)
	if err != nil {
		return 0, false, err
	}
	writer.profile += rules

	args := append([]string{"merge-recursive"}, bases...)
	args = append(args, "--", ours, theirs)
	code, err := writer.run(args, nil, b.output, b.output)
	if err != nil || code > 1 {
		return code, false, err
	}
	if code == 1 {
		unmerged, err := b.query([]string{"ls-files", "-u", "-z"}, 0)
		if err != nil || unmerged == "" {
			return code, false, err
		}
	}

	// Write MERGE_HEAD last. The worker cannot create or change these
	// files. From this point ordinary git status describes a real merge.
	dir := b.metadata.GitDir
	for _, file := range []struct{ name, contents string }{
		{mergeParentsFile, ours + "\n" + theirs + "\n"},
		{"MERGE_MSG", "Merge " + base + " into " + b.metadata.Branch + "\n"},
		{"MERGE_MODE", "no-ff"},
		{"MERGE_HEAD", theirs + "\n"},
	} {
		if err := writeMergeFile(dir, file.name, file.contents); err != nil {
			return code, true, err
		}
	}

	if code == 1 {
		return code, true, nil
	}
	code, err = b.commit(brokerStep{args: []string{"commit", "--no-edit"}})
	return code, true, err
}

func (b *gitBroker) commitID(ref string) (string, error) {
	// rev-parse tries namespace prefixes even for a missing full name.
	// Resolve the exact reference first, then peel its object (possibly a tag).
	if strings.HasPrefix(ref, "refs/") {
		out, err := b.query([]string{"show-ref", "--verify", "--hash", ref}, 0)
		if err != nil {
			return "", err
		}
		ref = strings.TrimSpace(out)
		if !objectID.MatchString(ref) {
			return "", errors.New("Git did not resolve the recorded ref to one object")
		}
	}
	out, err := b.query([]string{"rev-parse", "--verify", "--end-of-options", ref + "^{commit}"}, 0)
	if err != nil {
		return "", err
	}
	oid := strings.TrimSpace(out)
	if !objectID.MatchString(oid) {
		return "", errors.New("Git did not resolve the ref to one commit")
	}
	return oid, nil
}

// Replace an existing stale file atomically without following links.
func writeMergeFile(dir, name, contents string) error {
	file, err := os.CreateTemp(dir, "better-orchestrator-merge-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = io.WriteString(file, contents)
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(dir, name))
}

func (b *gitBroker) removeMergeParents() {
	if err := os.Remove(filepath.Join(b.metadata.GitDir, mergeParentsFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(b.output, "Could not remove the completed merge record: %v\n", err)
	}
}
