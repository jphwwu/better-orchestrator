package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// Git resolves info/exclude against the common Git directory even in a linked
// worktree. Select the private file through config.worktree instead.
const quarantineExcludeHeader = "# Better Orchestrator quarantine notes\n"
const quarantineNotePrefix = "# Note "

var excludePatternEscapes = strings.NewReplacer("\\", "\\\\", "*", "\\*", "?", "\\?", "[", "\\[")

func updateQuarantineExcludes(tree *Worktree, added []string) error {
	exclude := filepath.Join(tree.GitDir, "info", "exclude")
	info, err := os.Lstat(exclude)
	if errors.Is(err, os.ErrNotExist) && len(added) == 0 {
		return nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	metadata, err := sandbox.WorktreeMetadata(tree.Path, tree.CommonDir, tree.GitDir, tree.Branch)
	if err != nil {
		return err
	}
	privateInfo := filepath.Join(metadata.GitDir, "info")
	if dir, err := os.Lstat(privateInfo); err == nil && !dir.IsDir() {
		return fmt.Errorf("worktree Git info path %s must be a directory", privateInfo)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var current []byte
	if info != nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("worktree exclude path %s must be a regular file", exclude)
		}
		current, err = os.ReadFile(exclude)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(string(current), quarantineExcludeHeader) {
			return fmt.Errorf("worktree exclude file %s is already in use", exclude)
		}
	}

	root, err := os.OpenRoot(tree.Path)
	if err != nil {
		return err
	}
	defer root.Close()

	notes := slices.Clone(added)
	for line := range strings.SplitSeq(string(current), "\n") {
		if quoted, ok := strings.CutPrefix(line, quarantineNotePrefix); ok {
			note, err := strconv.Unquote(quoted)
			if err != nil {
				return fmt.Errorf("read quarantine note in %s: %w", exclude, err)
			}
			notes = append(notes, note)
		}
	}
	slices.Sort(notes)
	notes = slices.Compact(notes)

	var patterns strings.Builder
	patterns.WriteString(quarantineExcludeHeader)
	var patternErr error
	for _, note := range notes {
		info, err := root.Lstat(note)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || (err == nil && !info.Mode().IsRegular()) {
			continue
		}
		if err != nil {
			return err
		}
		if strings.Contains(note, "\n") {
			patternErr = errors.Join(patternErr, fmt.Errorf("cannot exclude quarantine note %q: Git ignore patterns cannot contain newlines", note))
			continue
		}
		patterns.WriteString(quarantineNotePrefix + strconv.Quote(note) + "\n")
		patterns.WriteString("/" + excludePatternEscapes.Replace(note) + "\n")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if patterns.Len() == len(quarantineExcludeHeader) {
		if len(current) == 0 {
			return patternErr
		}
		_, err := gitOutput(ctx, tree.Path, "config", "--file", filepath.Join(tree.GitDir, "config.worktree"), "--fixed-value", "--unset-all", "core.excludesFile", exclude)
		if err != nil && !gitConfigExit(err, 5) {
			return errors.Join(patternErr, err)
		}
		return errors.Join(patternErr, os.Remove(exclude))
	}

	if string(current) != patterns.String() {
		if err := writeQuarantineExcludes(exclude, patterns.String()); err != nil {
			return errors.Join(patternErr, err)
		}
	}
	return errors.Join(patternErr, selectQuarantineExcludes(ctx, tree, exclude))
}

func selectQuarantineExcludes(ctx context.Context, tree *Worktree, exclude string) error {
	config := func(args ...string) (string, error) {
		return gitOutput(ctx, tree.Path, append([]string{"config"}, args...)...)
	}
	enabled, err := config("--local", "--type=bool", "--get", "extensions.worktreeConfig")
	if err != nil && !gitConfigExit(err, 1) {
		return err
	}
	if enabled != "true" {
		worktree, err := config("--local", "--get", "core.worktree")
		if err != nil && !gitConfigExit(err, 1) {
			return err
		}
		bare, err := config("--local", "--type=bool", "--get", "core.bare")
		if err != nil && !gitConfigExit(err, 1) {
			return err
		}
		if worktree != "" || bare == "true" {
			return errors.New("quarantine notes require Git worktree configuration when the shared repository sets core.worktree or core.bare")
		}
		if _, err := config("--local", "extensions.worktreeConfig", "true"); err != nil {
			return err
		}
	}

	selected, err := config("--worktree", "--get", "core.excludesFile")
	if err != nil && !gitConfigExit(err, 1) {
		return err
	}
	if selected == exclude {
		return nil
	}
	_, err = config("--worktree", "--add", "core.excludesFile", exclude)
	return err
}

func gitConfigExit(err error, code int) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == code
}

func writeQuarantineExcludes(path, patterns string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, "exclude-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())

	_, err = file.WriteString(patterns)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
