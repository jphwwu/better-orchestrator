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

func TestCoordinatingDocumentExplainsReviewOutcomeAndCommonOptions(t *testing.T) {
	doc, err := os.ReadFile("../../docs/coordinating-agent.md")
	if err != nil {
		t.Fatal(err)
	}

	for _, required := range []string{
		"\x60wait REQUEST_ID --timeout SECONDS\x60",
		"\x60list\x60 and \x60list_workers\x60 show the calling conversation's workers by default",
		"\x60--correction-rounds N\x60",
		"review_outcome",
		"findings, no correction requested",
		"corrected in N rounds",
		"stopped: <reason>",
	} {
		if !strings.Contains(string(doc), required) {
			t.Errorf("coordinating guide lacks %q", required)
		}
	}
}

func TestCancelWIPDocumentationExplainsHowToKeepOrUncommitPartialWork(t *testing.T) {
	for _, path := range []string{"../../docs/coordinating-agent.md", "../../docs/reference.md"} {
		doc, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, required := range []string{"--no-wip", "no_wip", "wip_commit", "git reset --soft HEAD~1"} {
			if !strings.Contains(string(doc), required) {
				t.Errorf("%s lacks %q", path, required)
			}
		}
	}
}

func TestReviewOutcomeDocumentationIncludesSingularAndIncompleteReview(t *testing.T) {
	for _, path := range []string{"../../docs/coordinating-agent.md", "../../docs/reference.md"} {
		doc, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		for _, required := range []string{"corrected in 1 round", "stopped: incomplete review"} {
			if !strings.Contains(string(doc), required) {
				t.Errorf("%s lacks %q", path, required)
			}
		}
	}
}

func checkDocumentedCommands(t *testing.T, table string, requireAll bool) {
	t.Helper()
	documented := map[string]bool{}
	for _, match := range regexp.MustCompile("(?m)^\\| `([a-z][a-z-]*)` \\|").FindAllStringSubmatch(table, -1) {
		documented[match[1]] = true
	}
	var differences []string
	for name := range commandPages {
		if requireAll && !documented[name] {
			differences = append(differences, "undocumented: "+name)
		}
	}
	for name := range documented {
		if _, ok := commandPages[name]; !ok {
			differences = append(differences, "unknown: "+name)
		}
	}
	sort.Strings(differences)
	if len(differences) > 0 {
		t.Fatal(strings.Join(differences, ", "))
	}
}
