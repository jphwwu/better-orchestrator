package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/skills"
)

func TestPublishedSkillHashesIncludeTheBundledVersion(t *testing.T) {
	hash := fmt.Sprintf("%x", sha256.Sum256(skills.Markdown))
	if !publishedSkillHashes[hash] {
		t.Fatalf("add the new public skill's SHA-256 to publishedSkillHashes in update_skill.go: %s", hash)
	}
}

func skillFixture(t *testing.T, root string) string {
	t.Helper()
	path := filepath.Join(root, skillPath)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile("testdata/previous-skill.md")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, old, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUpdateSkillUsesClientHomesAndKeepsCurrentFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	roots := []string{".agents", ".codex", ".claude"}
	var paths []string
	for _, root := range roots {
		paths = append(paths, skillFixture(t, filepath.Join(home, root)))
	}
	var out strings.Builder
	if err := syncSkill(&out); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(data, skills.Markdown) || !strings.Contains(out.String(), path+": Updated") {
			t.Fatalf("updated %s: %v, output %q", path, err, &out)
		}
	}
	before, err := os.Stat(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := syncSkill(&out); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(paths[0])
	if err != nil || !os.SameFile(before, after) || !strings.Contains(out.String(), "already current") {
		t.Fatalf("repeated update replaced a current file: %v, output %q", err, &out)
	}

	codex, claude := t.TempDir(), t.TempDir()
	t.Setenv("CODEX_HOME", codex)
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	custom := []string{skillFixture(t, codex), skillFixture(t, claude)}
	for _, path := range paths[1:] {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	out.Reset()
	if err := syncSkill(&out); err != nil {
		t.Fatal(err)
	}
	for _, path := range custom {
		if !strings.Contains(out.String(), path+": Updated") {
			t.Errorf("missing configured home %s in %q", path, &out)
		}
	}
	for _, path := range paths[1:] {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("created missing skill %s: %v", path, err)
		}
	}
}

func TestUpdateSkillPreservesCustomFilesLinksAndCheckouts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	private := skillFixture(t, filepath.Join(home, "ai-stuff"))
	custom := skillFixture(t, filepath.Join(home, ".agents"))
	if err := os.WriteFile(custom, []byte("my own version"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "ai-stuff"), filepath.Join(home, ".codex")); err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(home, "clone")
	linked := skillFixture(t, clone)
	if err := os.Mkdir(filepath.Join(clone, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, ".claude"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(clone, "skills"), filepath.Join(home, ".claude", "skills")); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := syncSkill(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "unrecognized content") || strings.Count(out.String(), "Skipped linked skill") != 2 {
		t.Fatalf("skipped files: %q", &out)
	}
	if data, err := os.ReadFile(custom); err != nil || string(data) != "my own version" {
		t.Fatalf("custom skill: %q, %v", data, err)
	}
	for _, path := range []string{private, linked} {
		data, err := os.ReadFile(path)
		if err != nil || bytes.Equal(data, skills.Markdown) {
			t.Errorf("modified linked file %s: %v", path, err)
		}
	}
	t.Setenv("CODEX_HOME", clone)
	out.Reset()
	if err := syncSkill(&out); err != nil || !strings.Contains(out.String(), "Skipped Git checkout") {
		t.Fatalf("checkout: %v, output %q", err, &out)
	}
}

func TestUpdateSkillKeepsConcurrentEdits(t *testing.T) {
	path := skillFixture(t, t.TempDir())
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("edited"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := replaceSkill(path, info, original, exchangeSkillFiles); err == nil {
		t.Fatal("updated a file edited after the first read")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "edited" {
		t.Fatalf("edited skill: %q, %v", data, err)
	}
	if files, err := os.ReadDir(filepath.Dir(path)); err != nil || len(files) != 1 {
		t.Fatalf("temporary files after failure: %v, %v", files, err)
	}
}

func TestUpdateSkillPreservesAnEditorSaveAtExchange(t *testing.T) {
	path := skillFixture(t, t.TempDir())
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var backup string
	err = replaceSkill(path, info, original, func(staged, target string) error {
		backup = staged
		// An editor saves by renaming a new file over the original after the
		// last check. A second save must survive the conflict report too.
		edit := filepath.Join(filepath.Dir(target), "editor-save")
		if err := os.WriteFile(edit, []byte("first edit"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(edit, target); err != nil {
			t.Fatal(err)
		}
		if err := exchangeSkillFiles(staged, target); err != nil {
			return err
		}
		return os.WriteFile(target, []byte("second edit"), 0600)
	})
	if err == nil || backup == "" || !strings.Contains(err.Error(), backup) {
		t.Fatalf("exchange reported %v, want the backup path %q", err, backup)
	}
	for name, want := range map[string]string{backup: "first edit", path: "second edit"} {
		if data, err := os.ReadFile(name); err != nil || string(data) != want {
			t.Fatalf("%s = %q, %v, want %q", name, data, err, want)
		}
	}
}
