package mcptools

import (
	"context"
	"encoding/json"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPWorkerProfileTools(t *testing.T) {
	service, err := core.NewService(t.Context(), t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}

	coordinator := &profileTestCoordinator{InProcess: InProcess{Service: service}}
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	server := newServer(coordinator, func(context.Context) SessionInfo { return SessionInfo{} }, nil)
	serverSession, err := server.Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })

	client := mcp.NewClient(&mcp.Implementation{Name: "profile-test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })

	profile := callProfileTool[core.WorkerProfile](t, session, "save_worker_profile", map[string]any{
		"name": "implementer", "role": "writing", "kind": "implementer", "model": "gpt-6.2-sol", "effort": "high",
		"reviewer": map[string]any{"runtime": "codex", "effort": "high", "correction_rounds": 100},
	})
	if profile.Reviewer.CorrectionRounds != 100 || !reflect.DeepEqual(profile.Reviewer.Reviewers, []core.ReviewerSpec{{Runtime: core.RuntimeCodex, Effort: "high"}}) {
		t.Fatalf("saved review = %+v", profile.Reviewer)
	}
	list := callProfileTool[core.WorkerProfileList](t, session, "list_worker_profiles", struct{}{})
	if len(list.Profiles) != 1 || !reflect.DeepEqual(list.Profiles[0], profile) {
		t.Fatalf("profile list = %+v, want %+v", list, profile)
	}
	inspect := callProfileTool[core.WorkerProfile](t, session, "inspect_worker_profile", core.WorkerProfileName{Name: profile.Name})
	if !reflect.DeepEqual(inspect, profile) {
		t.Fatalf("inspected profile = %+v, want %+v", inspect, profile)
	}

	options := map[string]any{"profile": profile.Name, "role": "read-only", "effort": "medium", "ask_approvals": true, "no_review": true}
	preview := callProfileTool[core.WorkerStartPreview](t, session, "preview_worker_start", options)
	if preview.Profile != profile.Name || preview.Role != "read-only" || preview.Runtime != core.RuntimeCodex ||
		preview.Model != profile.Model || preview.Effort != "medium" || preview.Kind != profile.Kind || preview.AskApprovals {
		t.Fatalf("launch preview = %+v", preview)
	}
	if coordinator.started.Task != "" {
		t.Fatal("preview called start")
	}

	options["repository"], options["task"] = "/fixture", "Review the changes."
	options["model"] = profile.Model
	receipt := callProfileTool[core.Receipt](t, session, "start_worker", options)
	if receipt.Model != profile.Model {
		t.Fatalf("receipt model = %q; want %q", receipt.Model, profile.Model)
	}
	resolved, err := service.PreviewWorkerStart(coordinator.started.Options())
	if err != nil || !reflect.DeepEqual(resolved, preview) {
		t.Fatalf("resolved start = %+v, %v, want %+v", resolved, err, preview)
	}
	savedPreview := callProfileTool[core.WorkerStartPreview](t, session, "preview_worker_start", map[string]any{
		"profile": profile.Name, "reviewer": map[string]any{"correction_rounds": 3},
	})
	if savedPreview.Reviewer.CorrectionRounds != 3 || !reflect.DeepEqual(savedPreview.Reviewer.Reviewers, profile.Reviewer.Reviewers) {
		t.Fatalf("resolved saved review = %+v", savedPreview.Reviewer)
	}

	reviewOptions := map[string]any{"profile": profile.Name, "reviewer": map[string]any{"runtime": "opencode", "model": "local/test", "effort": "high", "correction_rounds": 2}}
	reviewPreview := callProfileTool[core.WorkerStartPreview](t, session, "preview_worker_start", reviewOptions)
	reviewOptions["repository"], reviewOptions["task"] = "/fixture", "Implement."
	_ = callProfileTool[core.Receipt](t, session, "start_worker", reviewOptions)
	if want := (core.ReviewerOptions{CorrectionRounds: 2, Runtime: core.RuntimeOpenCode, Model: "local/test", Effort: "high"}); !reflect.DeepEqual(coordinator.started.Reviewer, want) || !reflect.DeepEqual(reviewPreview.Reviewer, want) {
		t.Fatalf("review start = %+v, preview = %+v", coordinator.started.Reviewer, reviewPreview.Reviewer)
	}

	panel := map[string]any{"profile": profile.Name, "reviewer": map[string]any{"correction_rounds": 2, "verify_findings": true,
		"verifier": map[string]string{"runtime": "codex", "model": "gpt-6.2-judge", "effort": "high"}, "reviewers": []map[string]string{
			{"runtime": "opencode", "model": "local/test", "focus": "tests"}, {"runtime": "claude-code", "focus": "security"},
		}}}
	panelPreview := callProfileTool[core.WorkerStartPreview](t, session, "preview_worker_start", panel)
	panel["repository"], panel["task"] = "/fixture", "Implement."
	_ = callProfileTool[core.Receipt](t, session, "start_worker", panel)
	if members := coordinator.started.Reviewer.Reviewers; len(members) != 2 || members[0].Model != "local/test" || members[1].Focus != "security" || !reflect.DeepEqual(panelPreview.Reviewer, coordinator.started.Reviewer) {
		t.Fatalf("panel start = %+v, preview = %+v", members, panelPreview.Reviewer)
	}
	_ = callProfileTool[core.Receipt](t, session, "submit_request", map[string]any{"worker_id": "writer", "task": "Implement.", "reviewer": panel["reviewer"]})
	_ = callProfileTool[core.Receipt](t, session, "review_request", map[string]any{"request_id": "writer-request", "reviewer": panel["reviewer"]})
	for _, options := range []core.ReviewerOptions{coordinator.started.Reviewer, coordinator.submitted.Reviewer, coordinator.review.Reviewer} {
		if options.VerifyFindings == nil || !*options.VerifyFindings || options.Verifier == nil || *options.Verifier != (core.VerifierSpec{Runtime: core.RuntimeCodex, Model: "gpt-6.2-judge", Effort: "high"}) {
			t.Fatalf("missing MCP verification settings: %+v", options)
		}
	}
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "Initial", "--allow-empty"}} {
		if output, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	head, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	basePreview := callProfileTool[core.WorkerStartPreview](t, session, "preview_worker_start", map[string]any{"role": "writing", "repository": repo, "base": "HEAD"})
	if basePreview.BaseRef != "HEAD" || basePreview.BaseCommit != strings.TrimSpace(string(head)) {
		t.Fatalf("base preview = %+v, want commit %s", basePreview, head)
	}
	_ = callProfileTool[core.Receipt](t, session, "start_worker", map[string]any{"repository": repo, "task": "Implement.", "role": "writing", "base": "origin/main"})
	if coordinator.started.Base != "origin/main" {
		t.Fatalf("start_worker base = %q", coordinator.started.Base)
	}
	diffPreview := callProfileTool[core.WorkerStartPreview](t, session, "preview_worker_start", map[string]any{"repository": repo, "diff_base": "HEAD"})
	if diff := diffPreview.DiffBase; diff == nil || diff.Ref != "HEAD" || diff.BaseCommit != strings.TrimSpace(string(head)) || diff.HeadCommit != diff.BaseCommit {
		t.Fatalf("diff_base preview = %+v, want commit %s", diffPreview.DiffBase, head)
	}
	_ = callProfileTool[core.Receipt](t, session, "start_worker", map[string]any{"repository": repo, "task": "Review.", "diff_base": "origin/main"})
	if coordinator.started.DiffBase != "origin/main" || coordinator.started.Base != "" {
		t.Fatalf("start_worker diff_base = %q, base = %q", coordinator.started.DiffBase, coordinator.started.Base)
	}
	_ = callProfileTool[core.Receipt](t, session, "submit_request", map[string]any{"worker_id": "writer", "task": "Implement.", "profile": profile.Name})
	if coordinator.submitted.Delivery != "" {
		t.Fatalf("a submit without delivery arrived with %q", coordinator.submitted.Delivery)
	}
	_ = callProfileTool[core.Receipt](t, session, "submit_request", map[string]any{"worker_id": "writer", "task": "Stop and do this.", "delivery": "interrupt"})
	if coordinator.submitted.Delivery != core.DeliveryInterrupt {
		t.Fatalf("submit_request delivery = %q, want interrupt", coordinator.submitted.Delivery)
	}
	_ = callProfileTool[core.Receipt](t, session, "submit_request", map[string]any{"worker_id": "writer", "task": "Also do this.", "delivery": "now"})
	if coordinator.submitted.Delivery != core.DeliveryNow {
		t.Fatalf("submit_request delivery = %q, want now", coordinator.submitted.Delivery)
	}
	_ = callProfileTool[core.Receipt](t, session, "submit_request", map[string]any{"worker_id": "writer", "task": "Implement.", "profile": profile.Name})
	_ = callProfileTool[core.Receipt](t, session, "review_request", map[string]any{"request_id": "writer-request", "profile": profile.Name})
	if coordinator.submitted.Profile != profile.Name || coordinator.review.Profile != profile.Name {
		t.Fatalf("profile arguments = %q for submit, %q for review", coordinator.submitted.Profile, coordinator.review.Profile)
	}

	edited := callProfileTool[core.WorkerProfile](t, session, "edit_worker_profile", map[string]any{
		"name": profile.Name, "effort": "",
	})
	if edited.Effort != "" || edited.Model != profile.Model || edited.Role != profile.Role || !reflect.DeepEqual(edited.Reviewer, profile.Reviewer) {
		t.Fatalf("edited profile = %+v", edited)
	}
	edited = callProfileTool[core.WorkerProfile](t, session, "edit_worker_profile", map[string]any{"name": profile.Name, "no_review": true})
	if !reflect.DeepEqual(edited.Reviewer, core.ReviewerOptions{}) {
		t.Fatalf("removed review = %+v", edited.Reviewer)
	}
	removed := callProfileTool[core.WorkerProfile](t, session, "remove_worker_profile", core.WorkerProfileName{Name: profile.Name})
	if !reflect.DeepEqual(removed, edited) {
		t.Fatalf("removed profile = %+v, want %+v", removed, edited)
	}

	invalid, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "save_worker_profile", Arguments: map[string]any{"name": "invalid", "ask_approvals": true},
	})
	if err == nil && !invalid.IsError {
		t.Fatalf("profile accepted unsupported approval field: %+v", invalid)
	}

	response, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "preview_worker_start", Arguments: core.WorkerStartOptions{Profile: profile.Name},
	})
	if err != nil || !response.IsError {
		t.Fatalf("preview with removed profile = %+v, %v", response, err)
	}
}

func TestMCPCommitOptionAndCommitConvention(t *testing.T) {
	service, err := core.NewService(t.Context(), t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}

	coordinator := &profileTestCoordinator{InProcess: InProcess{Service: service}}
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	server := newServer(coordinator, func(context.Context) SessionInfo { return SessionInfo{} }, nil)
	serverSession, err := server.Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "commit-test", Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })

	const convention = "Conventional Commits, ticket key in the footer"
	profile := callProfileTool[core.WorkerProfile](t, session, "save_worker_profile", map[string]any{
		"name": "implementer", "role": "writing", "commit": "never", "commit_convention": convention,
	})
	if profile.Commit != "never" || profile.CommitConvention != convention {
		t.Fatalf("saved profile = %+v", profile)
	}
	if inspected := callProfileTool[core.WorkerProfile](t, session, "inspect_worker_profile", core.WorkerProfileName{Name: "implementer"}); inspected.CommitConvention != convention || inspected.Commit != "never" {
		t.Fatalf("inspected profile = %+v", inspected)
	}

	preview := callProfileTool[core.WorkerStartPreview](t, session, "preview_worker_start", map[string]any{"profile": "implementer"})
	if preview.Commit != "never" || preview.CommitConvention != "" {
		t.Fatalf("preview of a profile with commit never = %+v", preview)
	}
	preview = callProfileTool[core.WorkerStartPreview](t, session, "preview_worker_start", map[string]any{"profile": "implementer", "commit": "auto"})
	if preview.Commit != "auto" || preview.CommitConvention != convention {
		t.Fatalf("an explicit commit must win: preview = %+v", preview)
	}
	if preview := callProfileTool[core.WorkerStartPreview](t, session, "preview_worker_start", map[string]any{"role": "writing"}); preview.Commit != "auto" {
		t.Fatalf("default preview commit = %q", preview.Commit)
	}

	_ = callProfileTool[core.Receipt](t, session, "start_worker", map[string]any{"repository": "/fixture", "task": "Implement.", "role": "writing", "commit": "never"})
	if coordinator.started.Commit != "never" {
		t.Fatalf("start_worker commit = %q", coordinator.started.Commit)
	}

	// The coordinator here is a fixture, so only the preview shows the error
	// that start_worker returns for the same options.
	response, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "preview_worker_start", Arguments: map[string]any{"role": "read-only", "commit": "never"},
	})
	if err != nil || !response.IsError {
		t.Errorf("preview with commit on a read-only worker = %+v, %v", response, err)
	}
	response, err = session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "save_worker_profile", Arguments: map[string]any{"name": "reader", "role": "read-only", "commit": "never"},
	})
	if err == nil && !response.IsError {
		t.Errorf("a read-only profile accepted commit: %+v", response)
	}
}

type profileTestCoordinator struct {
	InProcess
	started   core.StartInput
	submitted core.SubmitInput
	review    core.ReviewRequestInput
}

func (c *profileTestCoordinator) Submit(_ context.Context, input core.SubmitInput) (core.Receipt, error) {
	c.submitted = input
	return core.Receipt{WorkerID: input.WorkerID, RequestID: "follow-up"}, nil
}

func (c *profileTestCoordinator) StartIndependentReview(_ context.Context, input core.ReviewRequestInput) (core.Receipt, error) {
	c.review = input
	return core.Receipt{WorkerID: "reviewer", RequestID: "review"}, nil
}

func (c *profileTestCoordinator) Start(_ context.Context, input core.StartInput) (core.StartReceipt, error) {
	c.started = input
	receipt := core.Receipt{WorkerID: "fixture-worker", RequestID: "fixture-request", Runtime: core.RuntimeCodex}
	receipt.Model = input.Model
	return core.StartReceipt{Receipt: receipt}, nil
}

func callProfileTool[Result any](t *testing.T, session *mcp.ClientSession, name string, args any) Result {
	t.Helper()
	response, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil || response.IsError {
		t.Fatalf("%s = %+v, %v", name, response, err)
	}

	data, err := json.Marshal(response.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var result Result
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}

	return result
}
