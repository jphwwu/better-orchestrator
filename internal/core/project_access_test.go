package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestProjectOnlyRefusesUnverifiableStartsBeforeRuntimeDiscovery(t *testing.T) {
	f := newCopilotFixture(t)
	if _, err := f.service.SaveWorkerProfile(WorkerProfileInput{Name: "imports", Runtime: profilePointer(RuntimeCopilot), CopilotConfig: profilePointer("user")}); err != nil {
		t.Fatal(err)
	}
	for _, input := range []StartInput{
		{}, {Runtime: RuntimeCodex, Role: writing, MCPServers: []string{}}, {Runtime: RuntimeOpenCode}, {Runtime: RuntimeClaudeCode},
		{Profile: "imports"}, {Runtime: RuntimeCopilot, MCPServers: []string{"fixture"}}, {Runtime: RuntimeCopilot, Skills: []string{"fixture"}},
		{Runtime: RuntimeCopilot, Role: writing, AskApprovals: true}, {Runtime: RuntimeCopilot, Role: writing, CheckCommands: []string{"true"}},
		{Runtime: RuntimeCopilot, Role: writing, AllowLocalhost: []int{5432}}, {Runtime: RuntimeCopilot, Role: writing, EnvFile: profilePointer("/fixture")},
		{Runtime: RuntimeCopilot, Role: writing, SimulatorTests: profilePointer(true)}, {Runtime: RuntimeCopilot, GitHubRead: []string{"test/repo"}},
		{Runtime: RuntimeCopilot, Role: writing, Reviewer: ReviewerOptions{Runtime: RuntimeCodex}},
	} {
		input.ProjectOnly, input.Repository, input.Task = true, f.repo, "must not reach a model"
		if _, err := f.service.PreviewWorkerStart(input.Options()); err == nil || !strings.Contains(err.Error(), "project_only") {
			t.Errorf("preview %+v: %v", input, err)
		}
		if _, err := f.service.Start(input); err == nil || !strings.Contains(err.Error(), "project_only") {
			t.Errorf("start %+v: %v", input, err)
		}
	}
	if f.starts(t) != 0 || len(f.service.List().Workers) != 0 {
		t.Fatal("a refused combination created a worker")
	}
}

func TestWorkerAccessReportDescribesBothRolesWithoutClaimingProof(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, rt := range []Runtime{RuntimeCodex, RuntimeCopilot} {
		for _, role := range []string{readOnly, writing} {
			service, _, stop := openStartOptionsService(t, t.TempDir(), false)
			// Use the fixture backend for both admissions, without a provider.
			service.backends.Register(worker.Runtime(RuntimeCopilot), service.backends.Registered(worker.Codex))
			input := StartInput{Runtime: rt, Role: role, Repository: initStartupTestRepository(t), Task: "fixture", AskApprovals: rt == RuntimeCodex && role == writing}
			if rt == RuntimeCopilot && role == writing {
				input.Reviewer = ReviewerOptions{Runtime: RuntimeCodex}
			}
			preview, err := service.PreviewWorkerStart(input.Options())
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := service.Start(input)
			stop()
			if err != nil || !reflect.DeepEqual(preview.AccessReport, receipt.AccessReport) {
				t.Fatalf("receipt %+v differs from preview %+v, %v", receipt, preview, err)
			}
			report := preview.AccessReport
			if report == nil || report.ProjectOnly || report.Role != role || report.Stage != "preflight" {
				t.Fatalf("preview = %+v", report)
			}
			for _, right := range []AccessRight{report.Read, report.Write, report.Network, report.Git, report.MCP, report.Approvals, report.Tools} {
				if right.Scope == "" || right.Source == "" || right.Verification == "" {
					t.Errorf("%s %s: incomplete right %+v", rt, role, right)
				}
			}
			if rt == RuntimeCodex && (!report.BroadAccess || !strings.Contains(report.Read.Scope, "outside") || !strings.Contains(report.MCP.Scope, "default")) {
				t.Errorf("Codex risks missing: %+v", report)
			}
			if rt == RuntimeCopilot && !strings.Contains(report.Tools.Scope, ".github/hooks") {
				t.Errorf("sandboxed hooks missing: %+v", report)
			}
			if rt == RuntimeCopilot && role == writing && (!report.BroadAccess || !strings.Contains(report.Review.Scope, "reviewer (Codex) can read outside")) {
				t.Errorf("Codex reviewer missing: %+v", report)
			}
			if (role == writing) != strings.Contains(report.Git.Scope, "stage") {
				t.Errorf("wrong Git rights: %+v", report)
			}
		}
	}
}

func TestWorkerAccessReportIncludesReviewersAndVerifier(t *testing.T) {
	writer := resolvedStart{startSettings: startSettings{Runtime: RuntimeCopilot, Role: writing}}
	writer.Reviewer = ReviewerOptions{Runtime: RuntimeCodex, VerifyFindings: profilePointer(true)}
	report := writer.accessReport()
	if !report.BroadAccess || !strings.Contains(report.Review.Scope, "reviewer (Codex) can read outside") ||
		!strings.Contains(report.Review.Scope, "verifier (Codex)") || !strings.Contains(report.Review.Scope, "default MCP") {
		t.Fatalf("Codex review rights = %+v", report.Review)
	}
	writer.Reviewer = ReviewerOptions{
		Reviewers:      []ReviewerSpec{{Runtime: RuntimeCopilot}, {Runtime: RuntimeCopilot}},
		VerifyFindings: profilePointer(true), Verifier: &VerifierSpec{Runtime: RuntimeCodex},
	}
	report = writer.accessReport()
	if !report.BroadAccess || !strings.Contains(report.Review.Scope, "verifier (Codex) can read outside") ||
		strings.Count(report.Review.Scope, "reviewer (Copilot CLI)") != 2 {
		t.Fatalf("panel rights = %+v", report.Review)
	}
}

func TestProjectOnlyReceiptReplayAndRestartRequireTheSamePolicy(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("project access requires macOS")
	}
	f := newCopilotFixture(t)
	input := StartInput{ProjectOnly: true, Runtime: RuntimeCopilot, Repository: f.repo, SubmissionID: "strict-start", Task: "first task"}
	preview, err := f.service.PreviewWorkerStart(input.Options())
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := f.service.Start(input)
	if err != nil || receipt.AccessReport == nil || !receipt.AccessReport.ProjectOnly || !reflect.DeepEqual(preview.AccessReport, receipt.AccessReport) {
		t.Fatalf("receipt %+v, %v", receipt, err)
	}
	if !strings.Contains(receipt.AccessReport.Tools.Scope, ".github/hooks") {
		t.Fatalf("strict reader hooks missing: %+v", receipt.AccessReport)
	}
	if got := f.wait(t, receipt.RequestID); got.Status != completed || !got.ProjectOnly {
		t.Fatalf("status = %+v", got)
	}
	relaxed := input
	relaxed.ProjectOnly = false
	if _, err := f.service.Start(relaxed); err == nil || !strings.Contains(err.Error(), "different submission") {
		t.Fatalf("replayed with different rights: %v", err)
	}
	f.reopen(t, func() {
		data, err := os.ReadFile(filepath.Join(f.stateDir, workerFilename(receipt.WorkerID)))
		if err != nil {
			t.Fatal(err)
		}
		var old struct {
			Worker struct {
				Runtime Runtime `json:"runtime"`
			} `json:"worker"`
		}
		if err := json.Unmarshal(data, &old); err != nil {
			t.Fatal(err)
		}
		// An older service sees only the recorded runtime, even if it predates
		// Copilot imports. No existing backend can open it as an ordinary session.
		if _, err := f.service.backendFor(old.Worker.Runtime); err == nil {
			t.Fatalf("legacy opener would accept the record: %+v", old)
		}
		copilottest.Set(t, copilottest.ScenarioVariable, copilottest.WidenedPolicy)
	})
	if replay, err := f.service.Start(input); err != nil || !reflect.DeepEqual(replay, receipt) {
		t.Fatalf("replay = %+v, %v", replay, err)
	}
	next, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "forbidden-after-restart"}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	status := f.wait(t, next.RequestID)
	if status.Status != failed || !status.ProjectOnly {
		t.Fatalf("wider policy after restart: %+v", status)
	}
	data, err := os.ReadFile(f.log)
	if err != nil || strings.Contains(string(data), "forbidden-after-restart") || !strings.Contains(string(data), "session/load") {
		t.Fatalf("unexpected resume log: %s (%v)", data, err)
	}
}

func TestProjectOnlyRestartCannotSwitchToCodex(t *testing.T) {
	r := startSettings{Runtime: RuntimeCopilot, Role: writing}
	r.ProjectOnly = true
	start, err := r.restartInput(RestartInput{Runtime: RuntimeCodex}, ReviewerOptions{})
	if err == nil || !strings.Contains(err.Error(), "project_only") {
		t.Fatalf("restart loses the policy: %+v, %v", start, err)
	}
}

func TestProjectOnlyFailedStartReplaysUntilReceiverConfirmation(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("project access requires macOS")
	}
	f := newCopilotFixture(t, copilottest.WidenedPolicy)
	input := StartInput{ProjectOnly: true, Runtime: RuntimeCopilot, Repository: f.repo, SubmissionID: "lost-receipt", Task: "never-prompt-this", WorkerOwner: WorkerOwner{OwnerID: bundleOwner}}
	receipt, err := f.service.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	// The first caller disappears after acceptance. Two recipients retry the
	// same submission, then leave the result unacknowledged across a restart.
	var group sync.WaitGroup
	for range 2 {
		group.Go(func() {
			replay, err := f.service.Start(input)
			if err != nil || !reflect.DeepEqual(replay, receipt) {
				t.Errorf("replay %+v, %v", replay, err)
			}
		})
	}
	group.Wait()
	if status := f.wait(t, receipt.RequestID); status.Status != failed || !strings.Contains(status.Error, "project_only") {
		t.Fatalf("failure = %+v", status)
	}
	if f.starts(t) != 1 {
		t.Fatalf("got %d launches", f.starts(t))
	}
	data, err := os.ReadFile(f.log)
	if err != nil || strings.Contains(string(data), input.Task) {
		t.Fatalf("unverified worker received the prompt: %s (%v)", data, err)
	}
	deliveries := &bundleFixture{t: t, Service: f.service}
	first := deliveries.wait(bundleOwner, "")
	requireBundle(t, first, false, receipt.RequestID)
	if deliveries.delivered(receipt.RequestID) {
		t.Fatal("delivery confirmed without the receiver")
	}
	f.reopen(t, func() {})
	deliveries.Service = f.service
	again := deliveries.wait(bundleOwner, "")
	requireBundle(t, again, true, receipt.RequestID)
	if again.ID != first.ID || deliveries.delivered(receipt.RequestID) {
		t.Fatal("missing or prematurely acknowledged failure")
	}
	if err := f.service.AckDelivery(bundleOwner, false, again.ID); err != nil {
		t.Fatal(err)
	}
	if !deliveries.delivered(receipt.RequestID) {
		t.Fatal("receiver confirmation was lost")
	}
}

func TestProjectOnlyRechecksProfileAndReadPathsBeforeReopen(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("project access requires macOS")
	}
	f := newCopilotFixture(t)
	extra, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	profile := WorkerProfileInput{Name: "reader", Runtime: profilePointer(RuntimeCopilot), ReadPaths: profilePointer([]string{extra})}
	if _, err := f.service.SaveWorkerProfile(profile); err != nil {
		t.Fatal(err)
	}
	input := StartInput{Profile: profile.Name, ProjectOnly: true, Repository: f.repo, Task: "first task"}
	if _, err := f.service.Start(input); err == nil || !strings.Contains(err.Error(), "explicit read_paths") {
		t.Fatalf("implicit path = %v", err)
	}
	input.ReadPaths = []string{extra}
	if _, err := f.service.PreviewWorkerStart(input.Options()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.EditWorkerProfile(WorkerProfileInput{Name: profile.Name, CopilotConfig: profilePointer("user")}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(input); err == nil || !strings.Contains(err.Error(), "project_only") {
		t.Fatalf("profile changed after preview: %v", err)
	}
	input.CopilotConfig = "isolated"
	receipt, err := f.service.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := json.Marshal(receipt); err != nil || strings.Contains(string(data), extra) || !strings.Contains(string(data), "additional read paths") {
		t.Fatalf("receipt reveals a local path or loses its scope: %s (%v)", data, err)
	}
	status := f.wait(t, receipt.RequestID)
	if status.Status != completed {
		t.Fatalf("start: %+v", status)
	}
	for _, value := range []any{status.Request, status.CoordinatorResult(false), status.CoordinatorBundleResult(false)} {
		if data, err := json.Marshal(value); err != nil || strings.Contains(string(data), "access_report") {
			t.Fatalf("start-only report in wait result: %s (%v)", data, err)
		}
	}
	f.reopen(t, func() {
		if err := os.Remove(extra); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(t.TempDir(), extra); err != nil {
			t.Fatal(err)
		}
	})
	next := f.submit(t, receipt.WorkerID, "must stay blocked")
	if next.Status != failed || !strings.Contains(next.Error, "project_only") || f.starts(t) != 1 {
		t.Fatalf("retargeted root: %+v", next)
	}
}

func TestWorkerAccessReportIncludesRequiredCasesWithoutOrdinaryChecks(t *testing.T) {
	s, _, _ := openStartOptionsService(t, t.TempDir(), false)
	env := databaseEnvFile(t)
	input := StartInput{Repository: initStartupTestRepository(t), Role: writing, Task: "Check the fee", Runtime: RuntimeCodex,
		RequiredCases: []RequiredCase{{"1", "echo", "700", "700"}}, EnvFile: &env, AllowLocalhost: []int{5432}}
	preview, err := s.PreviewWorkerStart(input.Options())
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := s.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	for _, report := range []*WorkerAccessReport{preview.AccessReport, receipt.AccessReport} {
		if report == nil || !strings.Contains(report.Tools.Scope, "host sandbox checks") || !strings.Contains(report.Tools.Scope, "env file values") || !strings.Contains(report.Network.Scope, "5432") {
			t.Errorf("missing required case permissions: %+v", report)
		}
	}
}
