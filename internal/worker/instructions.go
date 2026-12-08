package worker

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// MaxRepositoryInstructions is the maximum size of the repository AGENTS.md.
const MaxRepositoryInstructions = 64 << 10

// CommittedInstructions reads a bounded, regular AGENTS.md blob from the
// top level of a worktree's base commit.
func CommittedInstructions(ctx context.Context, checkout, commit string) (string, error) {
	data, err := committedFile(ctx, checkout, commit, "AGENTS.md", MaxRepositoryInstructions)
	return strings.TrimSpace(data), err
}

// committedFile reads the regular file at path in commit, at most limit
// bytes, or "" when the commit has none. A symbolic link is rejected, and
// git does not descend through a linked parent folder.
func committedFile(ctx context.Context, checkout, commit, path string, limit int64) (string, error) {
	entry, err := gitText(ctx, checkout, "ls-tree", "-z", commit, "--", path)
	if err != nil {
		return "", fmt.Errorf("could not read the checkout's base commit: %w", err)
	}
	if entry == "" {
		return "", nil
	}

	// "<mode> <type> <object>\t<path>\x00"
	fields := strings.Fields(strings.SplitN(entry, "\t", 2)[0])
	if len(fields) != 3 || fields[1] != "blob" || (fields[0] != "100644" && fields[0] != "100755") {
		return "", errors.New("it is not a regular file")
	}
	object := fields[2]

	tooLarge := fmt.Errorf("it is larger than %d KiB", limit>>10)
	size, err := gitText(ctx, checkout, "cat-file", "-s", object)
	if err != nil {
		return "", fmt.Errorf("could not inspect it: %w", err)
	}
	if bytes, err := strconv.ParseInt(strings.TrimSpace(size), 10, 64); err != nil || bytes > limit {
		return "", tooLarge
	}

	data, err := gitText(ctx, checkout, "cat-file", "blob", object)
	if err != nil {
		return "", fmt.Errorf("could not read it: %w", err)
	}
	if int64(len(data)) > limit {
		return "", tooLarge
	}

	return data, nil
}

// gitText runs a read-only git command in the checkout without inheriting
// GIT_ variables that could point it at another repository, and without
// replace refs, which a writing worker could add to the shared repository.
func gitText(ctx context.Context, checkout string, args ...string) (string, error) {
	command := exec.CommandContext(ctx, "git", append([]string{"--no-replace-objects", "-C", checkout}, args...)...)
	for _, entry := range command.Environ() {
		if !strings.HasPrefix(entry, "GIT_") {
			command.Env = append(command.Env, entry)
		}
	}

	output, err := command.Output()
	return string(output), err
}
