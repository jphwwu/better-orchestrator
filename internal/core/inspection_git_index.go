package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// Even with GIT_OPTIONAL_LOCKS=0, Git diff can write refreshed stat data
// to the index. Disabling refresh instead can list unchanged files. Let Git
// refresh a private copy shared by the file list and its patch.
func reviewDiffEnvironment(ctx context.Context, checkout string) ([]string, func(), error) {
	env, err := reviewGitEnvironment(ctx, checkout)
	if err != nil {
		return nil, nil, err
	}
	path, err := reviewGit(ctx, checkout, env, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return nil, nil, err
	}
	dir, err := os.MkdirTemp("", "better-orchestrator-inspect-")
	if err != nil {
		return nil, nil, err
	}
	release := func() { _ = os.RemoveAll(dir) }
	index := filepath.Join(dir, "index")
	if err := copyReviewIndex(strings.TrimSuffix(path, "\n"), index); err != nil {
		release()
		return nil, nil, errors.New("cannot prepare the private Git index for inspection")
	}
	return append(env, "GIT_INDEX_FILE="+index), release, nil
}

func copyReviewIndex(path, index string) error {
	src, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil // Git treats a missing index as empty.
	}
	if err != nil {
		return err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("expected a regular Git index")
	}
	dst, err := os.OpenFile(index, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	return errors.Join(sandbox.CopyGitIndex(dst, src), dst.Close())
}
