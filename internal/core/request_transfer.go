package core

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

// TransferEvidence compares the raw checkout with what another reader can
// reproduce from the inspected commit and the two pending patches, in order.
// Untracked names carry no file contents.
type TransferEvidence struct {
	HeadTree string `json:"head_tree,omitempty"`
	Tree     string `json:"tree,omitempty"`
	Match    string `json:"match"`
}

func commitContentTree(ctx context.Context, checkout, head string) string {
	if head == "" {
		return ""
	}
	env := []string{"GIT_NO_LAZY_FETCH=1"}
	tree, err := reviewGit(ctx, checkout, env, "rev-parse", "--verify", head+"^{tree}")
	if err != nil {
		return ""
	}
	// The root tree can exist even if a blob it names is absent. Walk
	// only this snapshot, never the history or a submodule's repository.
	tree = strings.TrimSpace(tree)
	verify := reviewGitCommand(ctx, checkout, env, "rev-list", "--objects", "--missing=error", "--quiet", tree, "--")
	if verify.Run() != nil {
		return ""
	}
	return tree
}

func (c WorktreeChanges) inspectTransfer(ctx context.Context, revision RequestRevision) TransferEvidence {
	if !revision.canMatch() || revision.Tree == "" {
		return TransferEvidence{}
	}
	headTree := commitContentTree(ctx, c.Path, revision.Head)
	tree := headTree
	if headTree != "" && len(c.Staged.Files)+len(c.Unstaged.Files) != 0 {
		tree = c.replayPatches(ctx, headTree)
	}
	return TransferEvidence{HeadTree: headTree, Tree: tree}
}

// Use an empty disposable repository so applying a patch cannot write the
// writer's index, objects or refs. Borrow only its object database for reads.
func (c WorktreeChanges) replayPatches(ctx context.Context, headTree string) string {
	for _, part := range []ChangeSet{c.Staged, c.Unstaged} {
		if part.Truncated || !utf8.ValidString(part.Patch) || len(part.Files) != 0 && part.Patch == "" {
			return ""
		}
	}
	common, err := jointCommonDir(ctx, c.Path)
	if err != nil {
		return ""
	}
	tmp, err := os.MkdirTemp("", "better-orchestrator-transfer-")
	if err != nil {
		return ""
	}
	defer os.RemoveAll(tmp)
	format := "sha1"
	if len(headTree) == 64 {
		format = "sha256"
	}
	if _, err := jointGit(ctx, tmp, "init", "--quiet", "--template=", "--object-format="+format); err != nil {
		return ""
	}
	run := func(input string, args ...string) (string, error) {
		cmd := jointGitCommand(ctx, tmp, args...)
		cmd.Env = append(cmd.Env, "GIT_ALTERNATE_OBJECT_DIRECTORIES="+strconv.Quote(filepath.Join(common, "objects")))
		cmd.Stdin = strings.NewReader(input)
		return readGitOutput(cmd, tmp, args)
	}
	if _, err := run("", "read-tree", headTree); err != nil {
		return ""
	}
	for _, patch := range []string{c.Staged.Patch, c.Unstaged.Patch} {
		if patch != "" {
			if _, err := run(patch, "apply", "--cached", "--whitespace=nowarn", "-"); err != nil {
				return ""
			}
		}
	}
	tree, err := run("", "write-tree")
	if err != nil {
		return ""
	}
	return tree
}
