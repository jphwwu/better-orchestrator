package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestCLIReadPathOptionRepeatsAndBecomesAbsolute(t *testing.T) {
	starter := &profileTestStarter{}
	working, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	tickets := t.TempDir()
	args := []string{"--repo", t.TempDir(), "--task", "Read", "--read-path", tickets, "--read-path", "specs"}
	want := []string{tickets, filepath.Join(working, "specs")}

	if err := runStart(t.Context(), starter, args); err != nil || !reflect.DeepEqual(starter.start.ReadPaths, want) {
		t.Fatalf("start read paths = %q, %v; want %q", starter.start.ReadPaths, err, want)
	}
	if err := runStart(t.Context(), starter, append(args, "--preview")); err != nil || !reflect.DeepEqual(starter.preview.ReadPaths, want) {
		t.Fatalf("preview read paths = %q, %v; want %q", starter.preview.ReadPaths, err, want)
	}
}

func TestCLIEmptyReadPathStartsWithoutTheProfilesReadPaths(t *testing.T) {
	starter := &profileTestStarter{}
	args := []string{"--profile", "spec-reader", "--repo", t.TempDir(), "--task", "Read", "--read-path", ""}

	if err := runStart(t.Context(), starter, args); err != nil || starter.start.ReadPaths == nil || len(starter.start.ReadPaths) != 0 {
		t.Fatalf("start read paths = %#v, %v; want an explicit empty list", starter.start.ReadPaths, err)
	}
	encoded, err := json.Marshal(starter.start)
	if err != nil || !strings.Contains(string(encoded), `"read_paths":[]`) {
		t.Fatalf("encoded start = %s, %v; want the empty list kept for the service", encoded, err)
	}
	var plain core.StartInput
	if encoded, _ := json.Marshal(plain); strings.Contains(string(encoded), "read_paths") {
		t.Fatalf("encoded start without --read-path = %s, want no read_paths", encoded)
	}
}

func TestCLIProfileReadPaths(t *testing.T) {
	var input core.WorkerProfileInput
	flags := profileFlags("save", &input)
	if err := flags.Parse([]string{"--read-path", "/tickets", "--read-path", "specs"}); err != nil {
		t.Fatal(err)
	}
	working, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"/tickets", filepath.Join(working, "specs")}; input.ReadPaths == nil || !reflect.DeepEqual(*input.ReadPaths, want) {
		t.Fatalf("profile read paths = %v, want %q", input.ReadPaths, want)
	}
}

func TestCLIChosenMCPServersInStartPreviewAndProfiles(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		want []string
	}{
		{"omitted", nil, nil},
		{"chosen", []string{"--mcp-server", "alpha", "--mcp-server", "beta"}, []string{"alpha", "beta"}},
		{"empty", []string{"--mcp-server", ""}, []string{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			starter := &profileTestStarter{}
			args := append([]string{"--repo", t.TempDir(), "--task", "Read"}, tt.args...)
			if err := runStart(t.Context(), starter, args); err != nil || !reflect.DeepEqual(starter.start.MCPServers, tt.want) {
				t.Fatalf("start MCP servers = %#v, %v; want %#v", starter.start.MCPServers, err, tt.want)
			}
			if err := runStart(t.Context(), starter, append(args, "--preview")); err != nil || !reflect.DeepEqual(starter.preview.MCPServers, tt.want) {
				t.Fatalf("preview MCP servers = %#v, %v; want %#v", starter.preview.MCPServers, err, tt.want)
			}
			for _, command := range []string{"save", "edit"} {
				var profile core.WorkerProfileInput
				if err := profileFlags(command, &profile).Parse(tt.args); err != nil {
					t.Fatal(err)
				}
				var servers []string
				if profile.MCPServers != nil {
					servers = *profile.MCPServers
				}
				if !reflect.DeepEqual(servers, tt.want) {
					t.Fatalf("profile %s MCP servers = %#v, want %#v", command, servers, tt.want)
				}
			}
		})
	}
}

func TestCLIWorkerProfileStartAndPreview(t *testing.T) {
	starter := &profileTestStarter{}
	args := []string{"--profile", "implementer", "--model", "gpt-6.2-sol", "--effort", "medium", "--ask-approvals"}
	if err := runStart(t.Context(), starter, append([]string{"--preview"}, args...)); err != nil {
		t.Fatal(err)
	}
	preview := starter.preview
	if preview.Profile != "implementer" || preview.Role != "" || preview.Runtime != "" ||
		preview.Model != "gpt-6.2-sol" || preview.Effort == nil || *preview.Effort != "medium" || !preview.AskApprovals {
		t.Fatalf("preview options = %+v", preview)
	}
	if starter.start.Profile != "" {
		t.Fatal("preview called start")
	}

	args = append(args, "--repo", t.TempDir(), "--task", "Review the change.", "--role", "read-only")
	if err := runStart(t.Context(), starter, args); err != nil {
		t.Fatal(err)
	}
	start := starter.start
	if start.Profile != preview.Profile || start.Model != preview.Model || start.Effort == nil ||
		*start.Effort != *preview.Effort || start.Role != "read-only" || !start.AskApprovals {
		t.Fatalf("start options = %+v", start)
	}
}

func TestCLIStartParsesRunLabel(t *testing.T) {
	starter := &profileTestStarter{}
	args := []string{"--repo", t.TempDir(), "--task", "Review the checkout.", "--run", "Release audit"}
	if err := runStart(t.Context(), starter, args); err != nil {
		t.Fatal(err)
	}

	if got := starter.start.RunLabel; got != "Release audit" {
		t.Fatalf("start run label = %q, want Release audit", got)
	}
}

type profileTestStarter struct {
	start   core.StartInput
	preview core.WorkerStartOptions
}

func TestCLIReviewerStartOptions(t *testing.T) {
	starter := &profileTestStarter{}
	args := []string{"--repo", t.TempDir(), "--task", "Implement", "--role", "writing",
		"--reviewer-runtime", "opencode", "--reviewer-model", "local/test", "--reviewer-effort", "high", "--correction-rounds", "2"}
	want := core.ReviewerOptions{CorrectionRounds: 2, Runtime: core.RuntimeOpenCode, Model: "local/test", Effort: "high"}
	if err := runStart(t.Context(), starter, args); err != nil || !reflect.DeepEqual(starter.start.Reviewer, want) {
		t.Fatalf("reviewer options = %+v, %v", starter.start.Reviewer, err)
	}
	if err := runStart(t.Context(), starter, append(args, "--preview")); err != nil || !reflect.DeepEqual(starter.preview.Reviewer, want) {
		t.Fatalf("reviewer preview = %+v, %v", starter.preview.Reviewer, err)
	}
}

func TestCLIBaseOption(t *testing.T) {
	starter := &profileTestStarter{}
	args := []string{"--repo", t.TempDir(), "--task", "Implement", "--role", "writing", "--base", "origin/main"}
	if err := runStart(t.Context(), starter, args); err != nil || starter.start.Base != "origin/main" {
		t.Fatalf("start base = %q, %v", starter.start.Base, err)
	}
	if err := runStart(t.Context(), starter, append(args, "--preview")); err != nil || starter.preview.Base != "origin/main" || starter.preview.Repository != args[1] {
		t.Fatalf("preview options = %+v, %v", starter.preview, err)
	}
}

func TestCLIDiffBaseOption(t *testing.T) {
	starter := &profileTestStarter{}
	args := []string{"--repo", t.TempDir(), "--task", "Review", "--diff-base", "origin/main"}
	if err := runStart(t.Context(), starter, args); err != nil || starter.start.DiffBase != "origin/main" || starter.start.Base != "" {
		t.Fatalf("start diff base = %q, base = %q, %v", starter.start.DiffBase, starter.start.Base, err)
	}
	if err := runStart(t.Context(), starter, append(args, "--preview")); err != nil || starter.preview.DiffBase != "origin/main" || starter.preview.Repository != args[1] {
		t.Fatalf("preview options = %+v, %v", starter.preview, err)
	}
}

func TestCLICommitOption(t *testing.T) {
	starter := &profileTestStarter{}
	args := []string{"--repo", t.TempDir(), "--task", "Implement", "--role", "writing", "--commit", "never"}
	if err := runStart(t.Context(), starter, args); err != nil || starter.start.Commit != "never" {
		t.Fatalf("start commit = %q, %v", starter.start.Commit, err)
	}
	if err := runStart(t.Context(), starter, append(args, "--preview")); err != nil || starter.preview.Commit != "never" {
		t.Fatalf("preview options = %+v, %v", starter.preview, err)
	}

	starter = &profileTestStarter{}
	if err := runStart(t.Context(), starter, args[:6]); err != nil || starter.start.Commit != "" {
		t.Fatalf("a start without --commit sets %q, %v", starter.start.Commit, err)
	}
}

func TestCLIProfileCarriesCommitAndCommitConvention(t *testing.T) {
	var save core.WorkerProfileInput
	err := profileFlags("save", &save).Parse([]string{"--role", "writing", "--commit", "never", "--commit-convention", "Conventional Commits, ticket key in the footer"})
	if err != nil || save.Commit == nil || *save.Commit != "never" || save.CommitConvention == nil ||
		*save.CommitConvention != "Conventional Commits, ticket key in the footer" {
		t.Fatalf("profile save options = %+v, %v", save, err)
	}

	// An empty value clears the setting on edit.
	var edit core.WorkerProfileInput
	if err := profileFlags("edit", &edit).Parse([]string{"--commit", "", "--commit-convention", ""}); err != nil ||
		edit.Commit == nil || *edit.Commit != "" || edit.CommitConvention == nil || *edit.CommitConvention != "" {
		t.Fatalf("profile edit options = %+v, %v", edit, err)
	}

	// The convention belongs to profiles; a start has no such flag.
	if err := runStart(t.Context(), &profileTestStarter{}, []string{"--commit-convention", "x"}); err == nil {
		t.Error("start accepted --commit-convention")
	}
}

func TestCLICorrectionRoundsRequirePositiveInteger(t *testing.T) {
	for _, limit := range []string{"0", "-1", "1.5", "unlimited"} {
		if err := runStart(t.Context(), &profileTestStarter{}, []string{"--correction-rounds", limit}); err == nil {
			t.Errorf("accepted limit %s", limit)
		}
	}
}

func (s *profileTestStarter) Start(_ context.Context, input core.StartInput) (core.StartReceipt, error) {
	s.start = input
	return core.StartReceipt{}, nil
}

func (s *profileTestStarter) PreviewWorkerStart(_ context.Context, input core.WorkerStartOptions) (core.WorkerStartPreview, error) {
	s.preview = input
	return core.WorkerStartPreview{}, nil
}

func TestCLIStartAcceptsReviewPanel(t *testing.T) {
	starter := &profileTestStarter{}
	if err := runStart(t.Context(), starter, []string{"--role", "writing", "--reviewer", "codex,model=first,effort=high,focus=tests", "--reviewer", "claude-code", "--correction-rounds", "2"}); err != nil {
		t.Fatal(err)
	}
	want := core.ReviewerOptions{CorrectionRounds: 2, Reviewers: []core.ReviewerSpec{
		{Runtime: core.RuntimeCodex, Model: "first", Effort: "high", Focus: "tests"}, {Runtime: core.RuntimeClaudeCode},
	}}
	if !reflect.DeepEqual(starter.start.Reviewer, want) {
		t.Fatalf("panel options = %+v, want %+v", starter.start.Reviewer, want)
	}
}

func TestCLIVerifierOptions(t *testing.T) {
	starter := &profileTestStarter{}
	if err := runStart(t.Context(), starter, []string{"--role", "writing", "--reviewer", "claude-code", "--verify-findings", "--verifier", "codex,model=judge,effort=high"}); err != nil {
		t.Fatal(err)
	}
	options := starter.start.Reviewer
	if options.VerifyFindings == nil || !*options.VerifyFindings || options.Verifier == nil || *options.Verifier != (core.VerifierSpec{Runtime: core.RuntimeCodex, Model: "judge", Effort: "high"}) {
		t.Fatalf("unexpected verifier settings: %+v", options)
	}
	for _, invalid := range [][]string{{"--verifier", ""}, {"--verifier", "codex,focus=tests"}, {"--verifier", "codex", "--verifier", "codex"}} {
		if err := runStart(t.Context(), starter, invalid); err == nil {
			t.Errorf("accepted %v", invalid)
		}
	}
}

func TestCLIParsesSavedReviewOptions(t *testing.T) {
	const profile = "implementer-reviewed"
	var save core.WorkerProfileInput
	err := profileFlags("save", &save).Parse([]string{"--runtime", "codex", "--role", "writing",
		"--reviewer-runtime", "codex", "--reviewer-effort", "high", "--correction-rounds", "100"})
	if err != nil || save.Reviewer.Runtime != core.RuntimeCodex || save.Reviewer.Effort != "high" || save.Reviewer.CorrectionRounds != 100 {
		t.Fatalf("profile save options = %+v, %v", save, err)
	}

	var edit core.WorkerProfileInput
	if err := profileFlags("edit", &edit).Parse([]string{"--no-review"}); err != nil || !edit.NoReview {
		t.Fatalf("profile edit options = %+v, %v", edit, err)
	}
	starter := &profileTestStarter{}
	if err := runStart(t.Context(), starter, []string{"--preview", "--profile", profile, "--no-review"}); err != nil ||
		starter.preview.Profile != profile || !starter.preview.NoReview {
		t.Fatalf("start preview options = %+v, %v", starter.preview, err)
	}

	var submit core.SubmitInput
	if err := submitFlags(&submit).Parse([]string{"--profile", profile, "--verify-findings=false"}); err != nil ||
		submit.Profile != profile || submit.Reviewer.VerifyFindings == nil || *submit.Reviewer.VerifyFindings {
		t.Fatalf("submit options = %+v, %v", submit, err)
	}
	var review core.ReviewRequestInput
	if err := reviewFlags(&review).Parse([]string{"--profile", profile}); err != nil || review.Profile != profile {
		t.Fatalf("review options = %+v, %v", review, err)
	}
}

func TestCLICopilotConfigurationOptionsInStartPreviewAndProfiles(t *testing.T) {
	for _, command := range []string{"start", "profile"} {
		page := callHelp(t, "help", command)
		if !strings.Contains(page, "--copilot-config") || !strings.Contains(page, "--skill ") {
			t.Fatalf("help %s omits Copilot configuration options", command)
		}
	}
	starter := &profileTestStarter{}
	args := []string{"--repo", t.TempDir(), "--task", "Read", "--skill", "one", "--skill", "two", "--mcp-server", "alpha"}
	if err := runStart(t.Context(), starter, args); err != nil {
		t.Fatal(err)
	}
	for _, call := range []any{starter.start, func() core.WorkerStartOptions {
		if err := runStart(t.Context(), starter, append(args, "--preview")); err != nil {
			t.Fatal(err)
		}
		return starter.preview
	}()} {
		data, err := json.Marshal(call)
		if err != nil || !strings.Contains(string(data), `"skills":["one","two"]`) || !strings.Contains(string(data), `"mcp_servers":["alpha"]`) {
			t.Fatalf("start options = %s, %v", data, err)
		}
	}
	var profile core.WorkerProfileInput
	if err := profileFlags("save", &profile).Parse([]string{"--copilot-config", "user"}); err != nil {
		t.Fatal(err)
	}
	if data, err := json.Marshal(profile); err != nil || !strings.Contains(string(data), `"copilot_config":"user"`) {
		t.Fatalf("profile options = %s, %v", data, err)
	}
}

func TestCLIDiffCommitFilesOption(t *testing.T) {
	starter := &profileTestStarter{}
	args := []string{"--repo", t.TempDir(), "--task", "Review", "--diff-base", "origin/main", "--diff-commit-files"}
	if err := runStart(t.Context(), starter, args); err != nil || !starter.start.DiffCommitFiles {
		t.Fatalf("start commit files = %t, %v", starter.start.DiffCommitFiles, err)
	}
	if err := runStart(t.Context(), starter, append(args, "--preview")); err != nil || !starter.preview.DiffCommitFiles {
		t.Fatalf("preview commit files = %t, %v", starter.preview.DiffCommitFiles, err)
	}
}
