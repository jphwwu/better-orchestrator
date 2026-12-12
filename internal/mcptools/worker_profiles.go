package mcptools

import (
	"context"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type workerProfiles interface {
	PreviewWorkerStart(context.Context, core.WorkerStartOptions) (core.WorkerStartPreview, error)
	SaveWorkerProfile(context.Context, core.WorkerProfileInput) (core.WorkerProfile, error)
	EditWorkerProfile(context.Context, core.WorkerProfileInput) (core.WorkerProfile, error)
	ListWorkerProfiles(context.Context) (core.WorkerProfileList, error)
	WorkerProfile(context.Context, string) (core.WorkerProfile, error)
	RemoveWorkerProfile(context.Context, string) (core.WorkerProfile, error)
}

func addWorkerProfileTools(server *mcp.Server, profiles workerProfiles) {
	addProfileTool(server, "preview_worker_start", "Resolve launch settings, permissions and independent review without starting a worker. Prefer a Codex model family such as astra to resolve its latest version from the catalog. OpenCode models and efforts are reported as model_check \"at start\" and checked when the worker or review starts.", profiles.PreviewWorkerStart)
	addProfileTool(server, "save_worker_profile", "Save a new user-local worker profile with optional independent review settings. Prefer a Codex family such as astra to select the newest version at each start. Use edit_worker_profile for an existing profile.", profiles.SaveWorkerProfile)
	addProfileTool(server, "edit_worker_profile", "Change supplied profile settings. Prefer a Codex model family such as astra for its newest version at each start. An empty string clears a saved worker setting. Set no_review to remove the review block.", profiles.EditWorkerProfile)
	addProfileTool(server, "list_worker_profiles", "List user-local worker profiles.", func(ctx context.Context, _ struct{}) (core.WorkerProfileList, error) {
		return profiles.ListWorkerProfiles(ctx)
	})
	addProfileTool(server, "inspect_worker_profile", "Inspect the saved settings of a user-local worker profile.", func(ctx context.Context, input core.WorkerProfileName) (core.WorkerProfile, error) {
		return profiles.WorkerProfile(ctx, input.Name)
	})
	addProfileTool(server, "remove_worker_profile", "Remove a locally saved worker profile.", func(ctx context.Context, input core.WorkerProfileName) (core.WorkerProfile, error) {
		return profiles.RemoveWorkerProfile(ctx, input.Name)
	})
}

func addProfileTool[Input, Output any](server *mcp.Server, name, description string, handle func(context.Context, Input) (Output, error)) {
	mcp.AddTool(server, &mcp.Tool{Name: name, Description: description},
		func(ctx context.Context, _ *mcp.CallToolRequest, input Input) (*mcp.CallToolResult, Output, error) {
			result, err := handle(ctx, input)
			return nil, result, err
		})
}

func (p InProcess) PreviewWorkerStart(_ context.Context, input core.WorkerStartOptions) (core.WorkerStartPreview, error) {
	return p.Service.PreviewWorkerStart(input)
}

func (p InProcess) SaveWorkerProfile(_ context.Context, input core.WorkerProfileInput) (core.WorkerProfile, error) {
	return p.Service.SaveWorkerProfile(input)
}

func (p InProcess) EditWorkerProfile(_ context.Context, input core.WorkerProfileInput) (core.WorkerProfile, error) {
	return p.Service.EditWorkerProfile(input)
}

func (p InProcess) ListWorkerProfiles(context.Context) (core.WorkerProfileList, error) {
	return p.Service.ListWorkerProfiles()
}

func (p InProcess) WorkerProfile(_ context.Context, name string) (core.WorkerProfile, error) {
	return p.Service.WorkerProfile(name)
}

func (p InProcess) RemoveWorkerProfile(_ context.Context, name string) (core.WorkerProfile, error) {
	return p.Service.RemoveWorkerProfile(name)
}
