package tui

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestCheatSheetKeysExist(t *testing.T) {
	data, err := os.ReadFile("../../docs/cheat-sheet.md")
	if err != nil {
		t.Fatal(err)
	}
	keys := strings.SplitN(string(data), "## Commands", 2)[0]
	valid := map[string]bool{}
	for _, group := range helpGroups() {
		for _, entry := range group.entries {
			for _, key := range entry.keys {
				valid[key] = true
			}
		}
	}
	for _, match := range regexp.MustCompile("(?m)^\\| `([^`]+)` \\|").FindAllStringSubmatch(keys, -1) {
		key := strings.ToLower(match[1])
		if !valid[key] {
			t.Errorf("unknown TUI key %q", key)
		}
	}
}
