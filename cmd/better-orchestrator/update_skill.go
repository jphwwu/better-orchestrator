package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/jphwwu/better-orchestrator/skills"
)

// Keep every published SHA-256, including the current file, so a later build
// can recognize an untouched copy even after several skipped updates.
var publishedSkills = map[string]bool{
	"43bdfe1dbfaeb681c1706e5bf29650d0aebd17001e2b0baff558176866f517d8": true,
	"38f8f62809beb473b9f42239212efb0922527f151ec4eff52db6ca8977cdbe42": true,
	"f707bdd77394b765d371c65fdf3c03bada90b2223666a57cb81af6a3ea2b4a4e": true,
}

func syncSkill(out io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	codex, claude := os.Getenv("CODEX_HOME"), os.Getenv("CLAUDE_CONFIG_DIR")
	if codex == "" {
		codex = filepath.Join(home, ".codex")
	}
	if claude == "" {
		claude = filepath.Join(home, ".claude")
	}
	seen := map[string]bool{}
	var failures []error
	for _, root := range []string{filepath.Join(home, ".agents"), codex, claude} {
		path, err := filepath.Abs(filepath.Join(root, "skills", "use-better-orchestrator", "SKILL.md"))
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if seen[path] {
			continue
		}
		seen[path] = true
		message, err := syncSkillFile(path)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", path, err))
			continue
		}
		if message != "" {
			if _, err := fmt.Fprintf(out, "%s: %s\n", path, message); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}

func syncSkillFile(path string) (string, error) {
	// Check the directory first so even a dangling skill link is reported.
	dir := filepath.Dir(path)
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	const linked = "Skipped linked skill. Update its source or pull its checkout to refresh it."
	if info.Mode()&os.ModeSymlink != 0 {
		return linked, nil
	}
	info, err = os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || info.Sys().(*syscall.Stat_t).Nlink > 1 {
		return linked, nil
	}
	if !info.Mode().IsRegular() {
		return "Skipped non-regular skill file.", nil
	}
	for ; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		parent, err := os.Lstat(dir)
		if err != nil {
			return "", err
		}
		// macOS exposes its standard temporary directories through these aliases.
		systemAlias := runtime.GOOS == "darwin" && (dir == "/var" || dir == "/tmp")
		if parent.Mode()&os.ModeSymlink != 0 && !systemAlias {
			return linked, nil
		}
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return "Skipped Git checkout. Update the checkout to refresh the skill.", nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}

	const custom = "Skipped skill with unrecognized content. Review your copy before replacing it."
	if info.Size() > 1<<20 {
		return custom, nil
	}
	current, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if bytes.Equal(current, skills.Markdown) {
		return "Skill already current.", nil
	}
	if !publishedSkills[fmt.Sprintf("%x", sha256.Sum256(current))] {
		return custom, nil
	}
	if err := replaceSkill(path, info, current); err != nil {
		return "", err
	}
	return "Updated skill from the installed build.", nil
}

func replaceSkill(path string, original os.FileInfo, current []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".skill-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(skills.Markdown)
	if err := errors.Join(writeErr, file.Chmod(original.Mode().Perm()), file.Close()); err != nil {
		return err
	}

	// A user may have edited or replaced the file while we staged the update.
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(info, original) || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return errors.New("skill file changed during update")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(data, current) {
		return errors.New("skill content changed during update")
	}
	return os.Rename(file.Name(), path)
}
