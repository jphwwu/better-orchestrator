package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// TrustedCommandsPath is where a repository lists the commands it trusts
// its writing workers to run without asking.
const TrustedCommandsPath = ".better-orchestrator/trusted-commands"

// maxTrustedCommands bounds the list file.
const maxTrustedCommands = 16 << 10

// TrustedCommands is a repository's list of trusted commands as committed in
// a writing worker's base commit. The user confirms it once per repository;
// a list with different content asks again.
type TrustedCommands struct {
	// Digest is the SHA-256 of the file's exact content, empty without a
	// list.
	Digest   string
	Patterns []sandbox.Pattern
	// Ignored names each line that is not a valid pattern, with the reason.
	Ignored []string
}

// CommittedTrustedCommands reads the trusted commands from the commit a
// writing worker's worktree was created from. The worker's own edits to the
// file never count, so it cannot widen what runs without asking.
func CommittedTrustedCommands(ctx context.Context, checkout, commit string) (TrustedCommands, error) {
	data, err := committedFile(ctx, checkout, commit, TrustedCommandsPath, maxTrustedCommands)
	if err != nil || data == "" {
		return TrustedCommands{}, err
	}

	sum := sha256.Sum256([]byte(data))
	list := TrustedCommands{Digest: hex.EncodeToString(sum[:])}
	for number, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pattern, err := sandbox.ParsePattern(line)
		if err != nil {
			list.Ignored = append(list.Ignored, fmt.Sprintf("line %d: %v", number+1, err))
			continue
		}
		list.Patterns = append(list.Patterns, pattern)
	}
	return list, nil
}
