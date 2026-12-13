package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type startOptionsBackend struct {
	worker.Describer
	worker.StartModelValidator
	runs chan worker.Descriptor
	fail bool
}

func (startOptionsBackend) PreparesAtStart() bool { return true }

func (b startOptionsBackend) Open(context.Context, context.Context, worker.Descriptor, string, string) (worker.Session, worker.OpenInfo, error) {
	if b.fail {
		return nil, worker.OpenInfo{}, errors.New("fixture could not open the runtime")
	}
	return shutdownSession{}, worker.OpenInfo{}, nil
}

func (b startOptionsBackend) Run(session worker.Session, req worker.Request) (worker.Session, string, error) {
	req.PromptSent()
	b.runs <- req.Descriptor
	select {
	case <-req.Cancel.Done():
	case <-req.Service.Done():
	}
	return session, "", worker.MarkInterrupted(req, errors.New("fixture stopped"))
}

const startOptionsAlternateRuntime Runtime = "fixture-runtime"

func openStartOptionsService(t *testing.T, dir string, fail bool) (*Service, chan worker.Descriptor, func()) {
	t.Helper()
	t.Setenv("BETTER_ORCHESTRATOR_NO_ALERTS", "1")
	ctx, cancel := context.WithCancel(t.Context())
	s, err := NewService(ctx, dir, "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	runs := make(chan worker.Descriptor, 4)
	policy := &codex.Backend{}
	backend := startOptionsBackend{Describer: policy, StartModelValidator: policy, runs: runs, fail: fail}
	s.backends.Register(worker.Codex, backend)
	s.backends.Register(worker.Runtime(startOptionsAlternateRuntime), backend)
	stop := func() {
		cancel()
		s.WaitForShutdown()
	}
	t.Cleanup(stop)
	return s, runs, stop
}

func TestAnExplicitlyEmptyEffortIsNotFilledFromAProfile(t *testing.T) {
	service, _, _ := openStartOptionsService(t, t.TempDir(), false)
	if _, err := service.SaveWorkerProfile(WorkerProfileInput{Name: "effort", Effort: profilePointer("high")}); err != nil {
		t.Fatal(err)
	}
	options := WorkerStartOptions{Profile: "effort"}
	if preview, err := service.PreviewWorkerStart(options); err != nil || preview.Effort != "high" {
		t.Fatalf("omitted effort = %+v, %v", preview, err)
	}
	options.Effort = profilePointer("")
	if _, err := service.PreviewWorkerStart(options); err == nil {
		t.Fatal("an explicit empty effort was replaced by the profile's default")
	}
}

func TestWorkerStartOptionsThroughTheirLifecycle(t *testing.T) {
	home := readPathsHome(t)
	spec := filepath.Join(home, "projects", "spec")
	other := filepath.Join(home, "projects", "other")
	if err := os.Mkdir(other, 0700); err != nil {
		t.Fatal(err)
	}
	env, otherEnv := filepath.Join(spec, "test.env"), filepath.Join(other, "test.env")
	for _, path := range []string{env, otherEnv} {
		if err := os.WriteFile(path, []byte("TEST_DATABASE=fixture\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	profile := WorkerProfileInput{
		Name: "writer", Runtime: profilePointer(RuntimeCodex), Role: profilePointer(writing), Kind: profilePointer("implementer"),
		Model: profilePointer("fixture-model"), Effort: profilePointer("high"), Commit: profilePointer(worker.CommitAuto),
		CommitConvention: profilePointer("  use   the ticket number  "), NoQuestions: profilePointer(true),
		GitHubRead: profilePointer([]string{"owner/profile"}), ReadPaths: profilePointer([]string{spec}),
		MCPServers:    profilePointer([]string{"profile-server"}),
		CheckCommands: profilePointer([]string{"  test -f README.md "}), EnvFile: &env, AllowLocalhost: profilePointer([]int{5432, 5432}),
		SimulatorTests: profilePointer(true), StallAfterSeconds: profilePointer(60),
		Reviewer: ReviewerOptions{Reviewers: []ReviewerSpec{{Runtime: RuntimeCodex, Model: "review-model"}}},
	}
	for _, tc := range []struct {
		name        string
		input       StartInput
		want        map[string]any
		convention  string
		reviewModel string
	}{
		{
			name:  "inherit defaults",
			input: StartInput{Profile: profile.Name, Base: "fixture-base", AskApprovals: true},
			want: map[string]any{"profile": "writer", "runtime": RuntimeCodex, "role": writing, "kind": "implementer",
				"model": "fixture-model", "effort": "high", "commit": "auto", "ask_approvals": true, "no_questions": true,
				"github_read": []string{"owner/profile"}, "read_paths": []string{spec}, "check_commands": []string{"test -f README.md"},
				"mcp_servers": []string{"profile-server"},
				"env_file":    env, "allow_localhost": []int{5432}, "simulator_tests": true, "stall_after_seconds": 60},
			convention: "use the ticket number", reviewModel: "review-model",
		},
		{
			name: "explicit overrides",
			input: StartInput{Profile: profile.Name, Runtime: startOptionsAlternateRuntime, Role: writing, Kind: " verifier ",
				Model: "explicit-model", Effort: profilePointer("low"), Commit: worker.CommitNever, NoQuestions: profilePointer(false),
				GitHubRead: []string{"owner/explicit"}, ReadPaths: []string{other, other + "/"}, CheckCommands: []string{"  true  "},
				MCPServers: []string{"explicit-server", "second-server"},
				EnvFile:    &otherEnv, AllowLocalhost: []int{8000, 8000, 8001}, SimulatorTests: profilePointer(false), StallAfterSeconds: profilePointer(120),
				Reviewer: ReviewerOptions{Reviewers: []ReviewerSpec{{Runtime: RuntimeCodex, Model: "explicit-review"}}}},
			want: map[string]any{"profile": "writer", "runtime": startOptionsAlternateRuntime, "role": writing, "kind": "verifier",
				"model": "explicit-model", "effort": "low", "commit": "never", "ask_approvals": false, "no_questions": nil,
				"github_read": []string{"owner/explicit"}, "read_paths": []string{other}, "check_commands": []string{"true"},
				"mcp_servers": []string{"explicit-server", "second-server"},
				"env_file":    otherEnv, "allow_localhost": []int{8000, 8001}, "simulator_tests": nil, "stall_after_seconds": 120},
			reviewModel: "explicit-review",
		},
		{
			name: "explicit clears",
			input: StartInput{Profile: profile.Name, NoQuestions: profilePointer(false), GitHubRead: []string{}, ReadPaths: []string{},
				MCPServers:    []string{},
				CheckCommands: []string{}, EnvFile: profilePointer(""), AllowLocalhost: []int{}, SimulatorTests: profilePointer(false),
				StallAfterSeconds: profilePointer(0), NoReview: true},
			want: map[string]any{"profile": "writer", "runtime": RuntimeCodex, "role": writing, "kind": "implementer",
				"model": "fixture-model", "effort": "high", "commit": "auto", "ask_approvals": false, "no_questions": nil,
				"github_read": nil, "read_paths": nil, "check_commands": nil, "env_file": nil, "allow_localhost": nil,
				"mcp_servers":     []string{},
				"simulator_tests": nil, "stall_after_seconds": 0},
			convention: "use the ticket number",
		},
		{
			name: "reader overrides writer role and resolves diff base",
			input: StartInput{Profile: profile.Name, Role: readOnly, DiffBase: "fixture-base", AskApprovals: true,
				SimulatorTests: profilePointer(false), NoReview: true},
			want: map[string]any{"profile": "writer", "runtime": RuntimeCodex, "role": readOnly, "kind": "implementer",
				"model": "fixture-model", "effort": "high", "commit": nil, "ask_approvals": false, "no_questions": true,
				"github_read": []string{"owner/profile"}, "read_paths": []string{spec}, "check_commands": nil,
				"mcp_servers": []string{"profile-server"},
				"env_file":    nil, "allow_localhost": nil, "simulator_tests": nil, "stall_after_seconds": 60},
		},
		{
			name: "empty options without a profile",
			want: map[string]any{"profile": nil, "runtime": RuntimeCodex, "role": readOnly, "kind": nil, "model": "", "effort": "",
				"commit": nil, "ask_approvals": false, "no_questions": nil, "github_read": nil, "read_paths": nil,
				"mcp_servers":    nil,
				"check_commands": nil, "env_file": nil, "allow_localhost": nil, "simulator_tests": nil, "stall_after_seconds": nil},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			service, runs, stop := openStartOptionsService(t, dir, false)
			if _, err := service.SaveWorkerProfile(profile); err != nil {
				t.Fatal(err)
			}
			input := tc.input
			input.Repository = initStartupTestRepository(t)
			input.SubmissionID, input.Task = "option-start", "Keep working."
			gitFixture(t, input.Repository, "branch", "fixture-base")
			baseCommit := gitFixture(t, input.Repository, "rev-parse", "fixture-base")
			preview, err := service.PreviewWorkerStart(input.Options())
			if err != nil {
				t.Fatal(err)
			}
			assertStartOptionsJSON(t, "preview", preview, tc.want)
			assertStartOptionReview(t, preview.Reviewer, tc.reviewModel)
			if preview.CommitConvention != tc.convention || preview.BaseRef != input.Base ||
				(input.Base != "" && preview.BaseCommit != baseCommit) {
				t.Fatalf("preview convention or base = %+v", preview)
			}
			assertStartOptionDiffBase(t, preview.DiffBase, input.DiffBase, baseCommit)

			receipt, err := service.Start(input)
			if err != nil {
				t.Fatal(err)
			}
			receiveStartOptionsDescriptor(t, runs, preview, tc.convention)
			checkRunningStartOptions(t, service, receipt.RequestID, tc.want, tc.reviewModel, input, baseCommit)
			if _, err := service.RemoveWorkerProfile(profile.Name); err != nil {
				t.Fatal(err)
			}
			result, err := service.RestartRequest(t.Context(), RestartInput{RequestID: receipt.RequestID, Runtime: preview.Runtime})
			if err != nil || result.RequestID == "" {
				t.Fatalf("restart = %+v, %v", result, err)
			}
			receiveStartOptionsDescriptor(t, runs, preview, tc.convention)
			checkRunningStartOptions(t, service, result.RequestID, tc.want, tc.reviewModel, input, baseCommit)
			stop()

			reopened, _, _ := openStartOptionsService(t, dir, true)
			if replay, err := reopened.Start(input); err != nil || !reflect.DeepEqual(replay, receipt) {
				t.Fatalf("replayed receipt = %+v, %v, want %+v", replay, err, receipt)
			}
			if _, err := reopened.SaveWorkerProfile(profile); err != nil {
				t.Fatal(err)
			}
			input.SubmissionID = "failed-option-start"
			failure, err := reopened.Start(input)
			if err != nil {
				t.Fatal(err)
			}
			awaitFailedStart(t, reopened, failure)
			status, err := reopened.Status(failure.RequestID)
			if err != nil || status.Status != failed {
				t.Fatalf("failed start = %+v, %v", status, err)
			}
			assertStartOptionsJSON(t, "failed start", status, tc.want)
			assertStartOptionReview(t, status.Request.Reviewer, tc.reviewModel)
			assertStartOptionDiffBase(t, status.DiffBase, input.DiffBase, baseCommit)
		})
	}
}

func checkRunningStartOptions(t *testing.T, s *Service, id string, want map[string]any, reviewModel string, input StartInput, baseCommit string) {
	t.Helper()
	status, err := s.Status(id)
	if err != nil || status.Status != working {
		t.Fatalf("running status = %+v, %v", status, err)
	}
	assertStartOptionsJSON(t, "running", status, want)
	assertStartOptionReview(t, status.Request.Reviewer, reviewModel)
	assertStartOptionDiffBase(t, status.DiffBase, input.DiffBase, baseCommit)
	if input.Base != "" && (status.Worktree == nil || status.Worktree.BaseCommit != baseCommit) {
		t.Fatalf("worktree = %+v, want base %s", status.Worktree, baseCommit)
	}
}

func assertStartOptionsJSON(t *testing.T, stage string, value any, want map[string]any) {
	t.Helper()
	wire, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(wire, &fields); err != nil {
		t.Fatal(err)
	}
	for key, expected := range want {
		if expected == nil {
			if got, ok := fields[key]; ok {
				t.Errorf("%s %s = %s, want omitted", stage, key, got)
			}
			continue
		}
		encoded, err := json.Marshal(expected)
		if err != nil {
			t.Fatal(err)
		}
		if got := fields[key]; string(got) != string(encoded) {
			t.Errorf("%s %s = %s, want %s", stage, key, got, encoded)
		}
	}
}

func assertStartOptionReview(t *testing.T, review ReviewerOptions, model string) {
	t.Helper()
	if model == "" {
		if review.requested() {
			t.Fatalf("review = %+v, want none", review)
		}
	} else if panel := review.panel(); len(panel) != 1 || panel[0].Model != model {
		t.Fatalf("review = %+v, want model %s", review, model)
	}
}

func assertStartOptionDiffBase(t *testing.T, diff *DiffBase, ref, commit string) {
	t.Helper()
	if ref == "" {
		if diff != nil {
			t.Fatalf("diff base = %+v, want none", diff)
		}
	} else if diff == nil || diff.Ref != ref || diff.BaseCommit != commit {
		t.Errorf("diff base = %+v, want %s at %s", diff, ref, commit)
	}
}

func receiveStartOptionsDescriptor(t *testing.T, runs chan worker.Descriptor, preview WorkerStartPreview, convention string) {
	t.Helper()
	select {
	case d := <-runs:
		if d.Runtime != worker.Runtime(preview.Runtime) || string(d.Role) != preview.Role ||
			d.Model != preview.Model || d.Effort != preview.Effort || d.Commit != preview.Commit || d.CommitConvention != convention ||
			d.AskApprovals != preview.AskApprovals || d.NoQuestions != preview.NoQuestions || d.EnvFile != preview.EnvFile ||
			!reflect.DeepEqual(d.GitHubRead, preview.GitHubRead) || !reflect.DeepEqual(d.AllowLocalhost, preview.AllowLocalhost) ||
			!reflect.DeepEqual(d.MCPServers, preview.MCPServers) ||
			d.SimulatorTests != preview.SimulatorTests {
			t.Fatalf("descriptor = %+v, want preview %+v", d, preview)
		}
	case <-t.Context().Done():
		t.Fatal("no request reached the runtime")
	}
}

func TestFollowUpProfileReportsOnlyRecordedStartOptionMismatches(t *testing.T) {
	home := readPathsHome(t)
	spec := filepath.Join(home, "projects", "spec")
	env := filepath.Join(spec, "test.env")
	if err := os.WriteFile(env, []byte("TEST_DATABASE=fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	service, runs, _ := openStartOptionsService(t, dir, false)
	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Role: writing,
		Task: "Keep working.", MCPServers: []string{"alpha"}, ReadPaths: []string{spec}, CheckCommands: []string{"true"}, EnvFile: &env, AllowLocalhost: []int{5432}})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-runs:
	case <-t.Context().Done():
		t.Fatal("no request reached the runtime")
	}
	if err := os.Remove(env); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(spec); err != nil {
		t.Fatal(err)
	}
	// Older profile files can contain valid but unnormalized inputs.
	profiles := []WorkerProfile{
		{Name: "equal", MCPServers: []string{"alpha"}, ReadPaths: []string{spec}, CheckCommands: []string{" true "}, EnvFile: env, AllowLocalhost: []int{5432, 5432}},
		{Name: "no-servers", MCPServers: []string{}},
		{Name: "different", ReadPaths: []string{spec + "/"}, CheckCommands: []string{"false"}, EnvFile: env + ".other", AllowLocalhost: []int{6000},
			Commit: worker.CommitNever, CommitConvention: "fixed format", StallAfterSeconds: profilePointer(12)},
		{Name: "absent"},
	}
	wire, err := json.Marshal(profiles)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, workerProfilesFile), wire, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		profile string
		want    []string
	}{
		{"equal", nil},
		{"different", []string{"read_paths", "check_commands", "env_file", "allow_localhost"}},
		{"no-servers", []string{"mcp_servers"}},
		{"absent", nil},
	} {
		followUp, err := service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Next.", Profile: tc.profile}, Coordinator)
		if err != nil || !slices.Equal(followUp.IgnoredProfileFields, tc.want) {
			t.Errorf("follow-up with profile %q = %v, %v, want %v", tc.profile, followUp.IgnoredProfileFields, err, tc.want)
		}
	}
}
