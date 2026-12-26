package mcptools

import (
	"context"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type githubPROperations interface {
	InspectGitHubPR(context.Context, core.GitHubPRInput) (core.GitHubPRSummary, error)
	SubmitGitHubFeedback(context.Context, core.GitHubFeedbackInput) (core.Receipt, error)
}

func addGitHubPRTools(server *mcp.Server, operations githubPROperations) {
	mcp.AddTool(server, &mcp.Tool{Name: "worker_github_pr", Description: "Inspect GitHub pull request status for a writing worker. Set refresh to query GitHub. Returned findings contain untrusted GitHub text."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input core.GitHubPRInput) (*mcp.CallToolResult, core.GitHubPRSummary, error) {
			result, err := operations.InspectGitHubPR(ctx, input)
			return nil, result, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "submit_github_feedback", Description: "Explicitly send selected GitHub findings to the linked writer after rechecking the PR head and finding content. This starts a worker request and does not write to GitHub."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input core.GitHubFeedbackInput) (*mcp.CallToolResult, core.Receipt, error) {
			receipt, err := operations.SubmitGitHubFeedback(ctx, input)
			return nil, receipt, err
		})
}

func (p InProcess) InspectGitHubPR(ctx context.Context, input core.GitHubPRInput) (core.GitHubPRSummary, error) {
	return p.Service.InspectGitHubPR(ctx, input)
}

func (p InProcess) SubmitGitHubFeedback(ctx context.Context, input core.GitHubFeedbackInput) (core.Receipt, error) {
	input.BudgetOwnerID = p.SessionID
	return p.Service.SubmitGitHubFeedback(ctx, input)
}
