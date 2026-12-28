package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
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

func (b *gitBroker) checkMerge() (*brokerMergeRecord, error) {
	ours, err := b.query([]string{"rev-parse", "--verify", "HEAD"}, 0)
	if err != nil {
		return nil, err
	}
	theirs, err := os.ReadFile(filepath.Join(b.metadata.GitDir, "MERGE_HEAD"))
	if err != nil {
		return nil, errors.New("no brokered merge in progress")
	}
	parents, err := os.ReadFile(filepath.Join(b.metadata.GitDir, mergeParentsFile))
	if err != nil || !objectID.MatchString(strings.TrimSpace(string(theirs))) || string(parents) != ours+string(theirs) {
		return nil, errors.New("the merge in progress does not match the broker's recorded parents")
	}
	return &brokerMergeRecord{Ours: strings.TrimSpace(ours), Theirs: strings.TrimSpace(string(theirs))}, nil
}

// merge performs the same three-way file merge without starting Git's
// stash or strategy helpers. The caller holds index.lock throughout.
func (b *gitBroker) merge(index, lockPath string) (int, error) {
	for _, name := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "MERGE_AUTOSTASH", "rebase-merge", "rebase-apply", "sequencer"} {
		if _, err := os.Lstat(filepath.Join(b.metadata.GitDir, name)); !errors.Is(err, os.ErrNotExist) {
			return 0, fmt.Errorf("cannot start a merge while %s exists or is inaccessible", name)
		}
	}
	drivers, err := b.query([]string{"config", "--no-includes", "--null", "--get-regexp", `^merge\..*\.driver$`}, 0, 1)
	if err != nil {
		return 0, err
	}
	if drivers != "" {
		return 0, errors.New("the broker cannot merge with configured external merge drivers")
	}

	base := b.metadata.MergeBase
	theirs, err := b.commitID(base)
	if err != nil {
		return 0, err
	}
	ours, err := b.commitID("HEAD")
	if err != nil {
		return 0, err
	}
	ancestors, err := b.query([]string{"merge-base", "--all", ours, theirs}, 0)
	if err != nil {
		return 0, err
	}
	bases := strings.Fields(ancestors)
	if slices.Contains(bases, theirs) {
		fmt.Fprintln(b.output, "Already up to date.")
		return 0, nil
	}

	recoveryPaths, err := b.mergeRecoveryPaths(ours, theirs)
	if err != nil {
		return 0, err
	}

	// Git locks the broker's private index while writing it. A lock already
	// present at this point belongs to an earlier operation.
	if _, err := os.Lstat(lockPath + ".lock"); !errors.Is(err, os.ErrNotExist) {
		return 0, errors.New("the private merge index is already locked or inaccessible")
	}

	writer := *b
	rules, err := b.metadata.checkoutWriteRules(b.checkout, mergeBase)
	if err != nil {
		return 0, err
	}
	writer.profile += rules

	args := append([]string{"merge-recursive"}, bases...)
	args = append(args, "--", ours, theirs)
	b.stepState.process.Merge = &brokerMergeRecord{Ours: ours, Theirs: theirs, Base: base, Paths: []byte(recoveryPaths)}
	code, err := writer.run(args, nil, b.output, b.output)
	interrupted := code > 128
	if err != nil || (code > 1 && !interrupted) {
		return code, err
	}
	if interrupted {
		// The child has exited. A signal can leave its private lock behind
		// before Git installs the index corresponding to the rewritten files.
		if err := os.Remove(lockPath + ".lock"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return code, err
		}
		b.output.appendNotice("The file merge was interrupted. The worktree may need git merge --abort.")
	}

	// Keep the outer index.lock until the merge records and the optional
	// commit are complete. Publishing a copy first means MERGE_HEAD always
	// describes an index that has already reached the worktree.
	if err := publishMergeIndex(index, lockPath); err != nil {
		return code, err
	}
	needsRecovery := interrupted
	if code == 1 {
		stages, err := b.query([]string{"ls-files", "--unmerged", "-z"}, 0)
		needsRecovery = err != nil || stages == ""
	}
	if err := b.recordMerge(ours, theirs, recoveryPaths, needsRecovery); err != nil {
		return code, err
	}
	if code != 0 {
		return code, nil
	}
	return b.commit(brokerStep{args: []string{"commit", "--no-edit"}})
}

func publishMergeIndex(index, lockPath string) error {
	staged, err := os.OpenFile(lockPath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer staged.Close()
	if err := replaceMergeFile(index, func(file *os.File) error {
		return CopyGitIndex(file, staged)
	}); err != nil {
		return fmt.Errorf("publish the merge index: %w", err)
	}
	return nil
}

func (b *gitBroker) recordMerge(ours, theirs, recoveryPaths string, needsRecovery bool) error {
	// Write MERGE_HEAD last. The worker cannot create or change these
	// files. From this point ordinary git status describes a real merge.
	dir := b.metadata.GitDir
	write := func(name, contents string) error {
		return replaceMergeFile(filepath.Join(dir, name), func(file *os.File) error {
			_, err := file.WriteString(contents)
			return err
		})
	}
	if needsRecovery {
		if err := write(mergeRecoveryFile, recoveryPaths); err != nil {
			return err
		}
	} else if err := os.Remove(filepath.Join(dir, mergeRecoveryFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, file := range []struct{ name, contents string }{
		{mergeParentsFile, ours + "\n" + theirs + "\n"},
		{"MERGE_MSG", "Merge " + b.metadata.MergeBase + " into " + b.metadata.Branch + "\n"},
		{"MERGE_MODE", "no-ff"},
		{"MERGE_HEAD", theirs + "\n"},
	} {
		if err := write(file.name, file.contents); err != nil {
			return err
		}
	}

	return nil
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
func replaceMergeFile(path string, write func(*os.File) error) error {
	file, err := os.CreateTemp(filepath.Dir(path), "better-orchestrator-merge-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = write(file)
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

const mergeRecoveryFile = "better-orchestrator-interrupted-merge-paths"

// A killed strategy may rewrite files before flushing their index entries.
// Remember pristine paths in the tree delta. Abort can then identify partial
// writes without staging unrelated work or files that predated the merge.
func (b *gitBroker) mergeRecoveryPaths(ours, theirs string) (string, error) {
	changed, err := b.query([]string{"diff-tree", "-r", "--raw", "--no-color", "--no-renames", "--ignore-submodules=none", "-z", ours, theirs}, 0)
	if err != nil {
		return "", err
	}
	delta := strings.Split(changed, "\x00")

	status, err := b.query([]string{"status", "--porcelain=v1", "--no-renames", "--untracked-files=no", "-z"}, 0)
	if err != nil {
		return "", err
	}
	dirty := make(map[string]bool)
	for entry := range strings.SplitSeq(status, "\x00") {
		if len(entry) > 3 {
			dirty[entry[3:]] = true
		}
	}

	root, err := os.OpenRoot(b.checkout)
	if err != nil {
		return "", err
	}
	defer root.Close()
	var paths strings.Builder
	for i := 0; i+1 < len(delta); i += 2 {
		modes := strings.Fields(delta[i])
		if len(modes) < 2 || modes[0] == ":160000" || modes[1] == "160000" {
			return "", errors.New("the broker cannot merge a change to gitlinks")
		}
		path := delta[i+1]
		if dirty[path] {
			continue
		}
		if modes[0] == ":000000" {
			_, err := root.Lstat(path)
			if err == nil {
				continue
			}
			if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
				return "", err
			}
		}
		paths.WriteString(path)
		paths.WriteByte(0)
	}
	return paths.String(), nil
}

func (b *gitBroker) prepareInterruptedAbort() error {
	paths, err := os.Open(filepath.Join(b.metadata.GitDir, mergeRecoveryFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer paths.Close()

	code, err := b.run([]string{"update-index", "--add", "--remove", "-z", "--stdin"}, paths, b.output, b.output)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("prepare the interrupted merge for abort: git update-index exited %d", code)
	}
	return nil
}

func (b *gitBroker) removeMergeParents() {
	for _, name := range []string{mergeParentsFile, mergeRecoveryFile} {
		if err := os.Remove(filepath.Join(b.metadata.GitDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(b.output, "Could not remove the completed merge record: %v\n", err)
		}
	}
}
