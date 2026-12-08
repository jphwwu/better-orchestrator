package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestDocumentationLinksAndCheatSheetCommands(t *testing.T) {
	for _, name := range []string{
		"README.md", "GLOSSARY.md", "SECURITY.md",
		"docs/getting-started.md", "docs/how-it-works.md", "docs/cheat-sheet.md",
		"docs/coordinating-agent.md", "docs/reference.md", "docs/screenshots.md",
	} {
		path := filepath.Join("../..", name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Error(err)
			continue
		}
		for _, match := range regexp.MustCompile(`\]\(([^)#]+)(?:#[^)]*)?\)`).FindAllStringSubmatch(string(data), -1) {
			target := match[1]
			if strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") {
				continue
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(path), target)); err != nil {
				t.Errorf("%s: link %q: %v", name, target, err)
			}
		}
		if name == "docs/cheat-sheet.md" {
			sections := strings.SplitN(string(data), "## Commands", 2)
			if len(sections) != 2 {
				t.Error("cheat sheet has no commands section")
				continue
			}
			checkDocumentedCommands(t, sections[1], false)
		}
	}
}
