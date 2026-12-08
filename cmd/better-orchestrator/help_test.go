package main

import (
	"bytes"
	"flag"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestCommandHelpRoutesPrintTheSamePage(t *testing.T) {
	for _, command := range slices.Sorted(maps.Keys(commandPages)) {
		t.Run(command, func(t *testing.T) {
			page := callHelp(t, "help", command)
			for _, option := range []string{"--help", "-h"} {
				if got := callHelp(t, command, option); got != page {
					t.Errorf("%s %s and help %s returned different pages", command, option, command)
				}
			}
			if !strings.HasPrefix(page, "Usage: better-orchestrator "+command) {
				t.Error("page lacks command usage")
			}
			if _, examples, ok := strings.Cut(page, "\nExamples\n"); ok {
				if count := strings.Count(examples, "\n  better-orchestrator ") + 1; count < 2 || count > 3 {
					t.Errorf("page has %d examples, want 2 or 3", count)
				}
			} else {
				t.Error("page lacks examples")
			}
			if !strings.Contains(page, docsURL+gettingStarted) && !strings.Contains(page, docsURL+coordinatingHelp) {
				t.Error("page lacks a guide link")
			}
		})
	}
}

func TestOverviewGroupsEveryCommand(t *testing.T) {
	overview := callHelp(t, "help")
	if got := callHelp(t, "--help"); got != overview {
		t.Error("--help and help returned different overviews")
	}

	listed := make(map[string]bool)
	for _, group := range helpGroups {
		if !strings.Contains(overview, "\n"+group.title+"\n") {
			t.Errorf("overview lacks group %q", group.title)
		}
		for _, command := range group.commands {
			if listed[command] || commandPages[command].summary == "" {
				t.Errorf("duplicate command or missing summary for %q", command)
			}
			listed[command] = true
		}
	}
	for command := range commandPages {
		if command != "help" && !listed[command] {
			t.Errorf("overview lacks command %q", command)
		}
	}
	if !strings.Contains(overview, "better-orchestrator help COMMAND") {
		t.Error("overview lacks instructions for command help")
	}
}

func TestCommandHelpDescribesExactlyTheCommandFlags(t *testing.T) {
	option := regexp.MustCompile(`(?m)^  --([a-z][a-z0-9-]*)(?: |$)`)
	for _, command := range slices.Sorted(maps.Keys(commandPages)) {
		t.Run(command, func(t *testing.T) {
			page := callHelp(t, "help", command)
			beforeExamples, _, _ := strings.Cut(page, "\nExamples\n")
			var documented []string
			for _, match := range option.FindAllStringSubmatch(beforeExamples, -1) {
				documented = append(documented, match[1])
			}
			slices.Sort(documented)

			var defined []string
			if flags := commandFlagSet(command); flags != nil {
				flags.VisitAll(func(option *flag.Flag) {
					defined = append(defined, option.Name)
				})
			}
			slices.Sort(defined)
			if !slices.Equal(documented, defined) {
				t.Errorf("documented options = %v, parser options = %v", documented, defined)
			}
		})
	}
}

func TestWritingCommandHelpExplainsCorrectionRounds(t *testing.T) {
	for _, command := range []string{"start", "submit", "review"} {
		t.Run(command, func(t *testing.T) {
			page := callHelp(t, "help", command)
			if !strings.Contains(page, "\nReview and correction rounds\n") {
				t.Error("page lacks a correction-rounds section")
			}
			_, examples, _ := strings.Cut(page, "\nExamples\n")
			for _, example := range []string{"--reviewer-runtime codex --correction-rounds 3", "--correction-rounds 100"} {
				if !strings.Contains(examples, example) {
					t.Errorf("page lacks a correction example with %q", example)
				}
			}
		})
	}
}

func TestHelpCanFollowOptionsAndPositionalArguments(t *testing.T) {
	for _, args := range [][]string{
		{"start", "--repo", ".", "--help"},
		{"review", "REQUEST_ID", "--reviewer-runtime", "codex", "--help"},
		{"profile", "edit", "demo", "--effort", "high", "--help"},
		{"changes", "REQUEST_ID", "--help"},
		{"changes", "REQUEST_ID", "--patch", "--help"},
		{"wait", "REQUEST_ID", "--reply", "--help"},
		{"wait", "--any", "--help"},
	} {
		if got, want := callHelp(t, args...), callHelp(t, "help", args[0]); got != want {
			t.Errorf("%v returned different output from help %s", args, args[0])
		}
	}

	for _, args := range [][]string{
		{"start", "--task", "--help"},
		{"github-feedback", "WORKER_ID", "--finding", "--help"},
		{"status", "REQUEST_ID"},
	} {
		var output bytes.Buffer
		if handled, err := runHelp(&output, args); handled || err != nil || output.Len() > 0 {
			t.Errorf("%v was treated as a help request", args)
		}
	}
}

func callHelp(t *testing.T, args ...string) string {
	t.Helper()
	var output bytes.Buffer
	handled, err := runHelp(&output, args)
	if !handled || err != nil {
		t.Fatalf("%v: help handled = %v, err = %v", args, handled, err)
	}
	if strings.Contains(output.String(), "flag: help requested") {
		t.Errorf("%v printed the flag package error", args)
	}
	return output.String()
}
