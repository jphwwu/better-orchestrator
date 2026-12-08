package main

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

func TestCoordinatingDocumentNamesEveryCLICommand(t *testing.T) {
	doc, err := os.ReadFile("../../docs/coordinating-agent.md")
	if err != nil {
		t.Fatal(err)
	}
	checkDocumentedCommands(t, string(doc), true)
}

func checkDocumentedCommands(t *testing.T, table string, requireAll bool) {
	t.Helper()
	documented := map[string]bool{}
	for _, match := range regexp.MustCompile("(?m)^\\| `([a-z][a-z-]*)` \\|").FindAllStringSubmatch(table, -1) {
		documented[match[1]] = true
	}
	commands := map[string]bool{"help": true}
	for _, match := range regexp.MustCompile(`(?m)^  ([a-z][a-z-]*)(?:[ \[]|$)`).FindAllStringSubmatch(usage, -1) {
		commands[match[1]] = true
	}

	var differences []string
	for name := range commands {
		if requireAll && !documented[name] {
			differences = append(differences, "undocumented: "+name)
		}
	}
	for name := range documented {
		if !commands[name] {
			differences = append(differences, "unknown: "+name)
		}
	}
	sort.Strings(differences)
	if len(differences) > 0 {
		t.Fatal(strings.Join(differences, ", "))
	}
}
