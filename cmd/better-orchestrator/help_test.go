package main

import (
	"bytes"
	"errors"
	"flag"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const cliTestProcess = "BETTER_ORCHESTRATOR_CLI_TEST_PROCESS"

func TestHelpCLIProcess(t *testing.T) {
	if os.Getenv(cliTestProcess) != "1" {
		return
	}

	os.Args = append(os.Args[:1], os.Args[3:]...)
	main()
	os.Exit(0)
}

func TestCommandHelpRoutesPrintTheSamePage(t *testing.T) {
	for _, command := range slices.Sorted(maps.Keys(commandPages)) {
		t.Run(command, func(t *testing.T) {
			page := callCLIHelp(t, "help", command)
			if got := callCLIHelp(t, command, "--help"); got != page {
				t.Errorf("%s --help and help %s returned different pages", command, command)
			}
			if got := callHelp(t, command, "-h"); got != page {
				t.Errorf("%s -h and help %s returned different pages", command, command)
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

func TestHelpUnknownCommandExitsWithAnError(t *testing.T) {
	stdout, stderr, status := runTestCLI(t, "help", "nonsense")
	if status == 0 || stdout != "" || !strings.HasPrefix(stderr, "unknown command \"nonsense\"\n") {
		t.Errorf("help nonsense exited %d, stdout = %q, stderr = %q", status, stdout, stderr)
	}
}

func TestStartHelpShowsReviewExamplesInFirstFifteenLines(t *testing.T) {
	page := callCLIHelp(t, "help", "start")
	lines := strings.SplitN(page, "\n", 16)
	examples := []struct {
		name  string
		flags []string
	}{
		{"read-only review", []string{"--role read-only", "--diff-base origin/main"}},
		{"writer with reviewer and base", []string{"--role writing", "--reviewer-runtime", "--base origin/main"}},
		{"writer with corrections", []string{"--role writing", "--reviewer-runtime", "--correction-rounds 3"}},
	}

	var nextLine int
	for _, example := range examples {
		index := slices.IndexFunc(lines[nextLine:min(len(lines), 15)], func(line string) bool {
			return strings.HasPrefix(strings.TrimSpace(line), "better-orchestrator start ") &&
				!slices.ContainsFunc(example.flags, func(flag string) bool { return !strings.Contains(line, flag) })
		})
		if index == -1 {
			t.Errorf("first 15 lines lack a one-line example for %s", example.name)
			continue
		}
		nextLine += index + 1
	}
}

func TestRestartHelpExplainsCodexModelFamilies(t *testing.T) {
	page := callHelp(t, "help", "restart")
	for _, want := range []string{"restart REQUEST_ID --model NAME", "Codex family (preferred) or exact ID", "restart REQUEST_ID --model astra"} {
		if !strings.Contains(page, want) {
			t.Errorf("restart help lacks %q", want)
		}
	}
}

func TestReviewHelpAndReferenceExplainVerifierModel(t *testing.T) {
	reference, err := os.ReadFile("../../docs/reference.md")
	if err != nil {
		t.Fatal(err)
	}

	for _, source := range []struct{ name, content string }{
		{"help start", callHelp(t, "help", "start")},
		{"help submit", callHelp(t, "help", "submit")},
		{"help review", callHelp(t, "help", "review")},
		{"reference", string(reference)},
	} {
		content := strings.Join(strings.Fields(source.content), " ")
		for _, required := range []string{
			"first reviewer's runtime with that runtime's default model",
			"--verifier RUNTIME[,model=NAME][,effort=LEVEL]",
		} {
			if !strings.Contains(content, required) {
				t.Errorf("%s lacks %q", source.name, required)
			}
		}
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
			var documented []string
			for _, match := range option.FindAllStringSubmatch(page, -1) {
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
	const reference = "https://github.com/jphwwu/better-orchestrator/blob/main/docs/reference.md#bounded-correction-rounds"
	for _, command := range []string{"start", "submit", "review"} {
		t.Run(command, func(t *testing.T) {
			page := callHelp(t, "help", command)
			_, rounds, found := strings.Cut(page, "\nReview and correction rounds\n")
			if !found {
				t.Error("page lacks a correction-rounds section")
			}
			section, _, _ := strings.Cut(rounds, "\nExamples\n")
			section, _, _ = strings.Cut(section, "\nRead more in ")
			if !strings.HasSuffix(strings.TrimSpace(section), reference) {
				t.Error("correction-rounds section does not end with the reference link")
			}
			if !strings.Contains(page, "--reviewer-runtime codex --correction-rounds 3") ||
				!strings.Contains(section, "100 permits up to 100 corrections") {
				t.Error("page lacks an example of a correction limit or an explanation of a large limit")
			}
		})
	}
}

func callCLIHelp(t *testing.T, args ...string) string {
	t.Helper()
	stdout, stderr, status := runTestCLI(t, args...)
	if status != 0 || stderr != "" || strings.Contains(stdout, "flag: help requested") {
		t.Fatalf("%v exited %d, stdout = %q, stderr = %q", args, status, stdout, stderr)
	}
	return stdout
}

func runTestCLI(t *testing.T, args ...string) (stdout string, stderr string, status int) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	command := exec.CommandContext(t.Context(), executable, append([]string{"-test.run=^TestHelpCLIProcess$", "--"}, args...)...)
	command.Env = append(os.Environ(), cliTestProcess+"=1",
		"BETTER_ORCHESTRATOR_NO_AUTOSTART=1", "BETTER_ORCHESTRATOR_STATE_DIR="+t.TempDir())
	var output, diagnostic bytes.Buffer
	command.Stdout, command.Stderr = &output, &diagnostic
	err = command.Run()
	if err != nil {
		var exitError *exec.ExitError
		if !errors.As(err, &exitError) {
			t.Fatal(err)
		}
		status = exitError.ExitCode()
	}

	return output.String(), diagnostic.String(), status
}

func TestWorkerIDHelpPointsToList(t *testing.T) {
	for _, command := range []string{"ps", "wait-worktree"} {
		help := callHelp(t, "help", command)
		if !strings.Contains(help, "better-orchestrator list") || !strings.Contains(help, "workers[].id") {
			t.Errorf("help %s does not explain where to find full IDs: %s", command, help)
		}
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
		{"reply", "REQUEST_ID", "--help"},
		{"submit", "WORKER_ID", "--no-review", "--help"},
		{"ps", "--mine", "--run", "Release audit", "--help"},
		{"close", "WORKER_ID", "--wait", "--help"},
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

func TestCloseHelpPointsToLocalWriterOutput(t *testing.T) {
	if page := callHelp(t, "help", "close"); !strings.Contains(page, ".bo-out") {
		t.Errorf("close help omits the location that survives removal of temporary files:\n%s", page)
	}
}
