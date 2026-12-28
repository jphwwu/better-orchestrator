package local

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func registerWorktreeChanges(mux *http.ServeMux, service *core.Service, actor role) {
	if actor == coordinator {
		review := func(w http.ResponseWriter, r *http.Request) {
			var input core.ReviewRequestInput
			if _, err := decodeRequestBody(w, r, &input, true); err != nil {
				writeError(w, http.StatusBadRequest, err)
				return
			}

			input.WorkerOwner = requestWorkerOwner(r)
			receipt, err := service.StartIndependentReview(r.Context(), input)
			switch {
			case errors.Is(err, core.ErrRequestNotFound), errors.Is(err, core.ErrWorkerNotFound):
				writeError(w, http.StatusNotFound, err)
			case err != nil:
				writeError(w, http.StatusBadRequest, err)
			default:
				writeJSON(w, http.StatusAccepted, receipt)
			}
		}
		mux.HandleFunc("POST /requests/review", review)
		mux.HandleFunc("POST /v2/requests/review", review)
		mux.HandleFunc("POST /v3/requests/review", review)
	}
	// Both sockets inspect the same evidence without consuming the reply.
	inspectRequest := func(w http.ResponseWriter, r *http.Request) {
		result, err := service.InspectRequestChanges(r.Context(), r.PathValue("id"), r.URL.Query().Get("patch") == "true")
		switch {
		case errors.Is(err, core.ErrRequestNotFound), errors.Is(err, core.ErrWorkerNotFound):
			writeError(w, http.StatusNotFound, err)
		case err != nil:
			writeError(w, http.StatusBadRequest, err)
		default:
			writeJSON(w, http.StatusOK, result)
		}
	}
	inspectWorker := func(w http.ResponseWriter, r *http.Request) {
		if actor != user {
			writeError(w, http.StatusForbidden, errors.New("only the TUI can review worktree changes"))
			return
		}

		inspect := service.ReviewWorktreeChanges
		if r.URL.Query().Get("summary") == "true" {
			inspect = service.SummarizeWorktreeChanges
		}

		review, err := inspect(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeJSON(w, http.StatusOK, review)
	}
	// Older clients can still inspect a new service. New clients only
	// use the routes that isolate Git's automatic index refresh.
	for _, prefix := range []string{"GET ", "GET /v2"} {
		mux.HandleFunc(prefix+"/requests/{id}/changes", inspectRequest)
		mux.HandleFunc(prefix+"/workers/{id}/changes", inspectWorker)
	}
}

func (c *Client) WorktreeChanges(ctx context.Context, workerID string) (core.WorktreeChanges, error) {
	return worktreeCall[core.WorktreeChanges](ctx, c, http.MethodGet, workerID, "/changes")
}

// WorktreeChangeSummary is WorktreeChanges without patches or revisions.
func (c *Client) WorktreeChangeSummary(ctx context.Context, workerID string) (core.WorktreeChanges, error) {
	return worktreeCall[core.WorktreeChanges](ctx, c, http.MethodGet, workerID, "/changes?summary=true")
}

func (c *Client) InspectRequestChanges(ctx context.Context, requestID string, patch bool) (core.RequestChanges, error) {
	path := "/v2/requests/" + url.PathEscape(requestID) + "/changes"
	if patch {
		path += "?patch=true"
	}
	result, err := call[core.RequestChanges](ctx, c, http.MethodGet, path, nil)
	if err == nil {
		result.VerifyExecutionScope()
	}
	missingCoverage := result.Acceptance.Ready && (result.Acceptance.ReviewRequired || result.Review != nil) && (result.Review == nil || result.Review.Snapshot == "")
	missingTransfer := result.Acceptance.Ready && (result.Transfer.Match != "verified" || result.Transfer.HeadTree == "" ||
		result.Transfer.Tree != result.Transfer.HeadTree || result.Transfer.Tree != result.Worktree.Revision.Tree)
	missingCheckout := result.Acceptance.Ready && (result.Worktree.Path == "" || result.Worktree.Unavailable != "" || result.Worktree.Recovery == nil)
	if err == nil && (missingCoverage || missingTransfer || missingCheckout || result.Acceptance.NextAction == "") {
		result.Acceptance = core.Acceptance{CheckMatch: "unverified", Blockers: []string{"acceptance unavailable"},
			NextAction: "Update the service and inspect again."}
	} else if err == nil && result.Worktree.Path == "" && slices.Contains(result.Acceptance.Blockers, "writing worktree unavailable") {
		// Earlier services applied writer checks to readers. Without a
		// checkout or a known role, report only what the client can verify.
		result.Acceptance = core.Acceptance{CheckMatch: "unverified", Blockers: []string{"worker role unavailable"},
			NextAction: "Inspect status " + requestID + " or MCP request_status. Update the service for a role-specific diagnosis."}
	}
	if err == nil && len(result.Worktree.Untracked) != 0 {
		result.Acceptance.BlockUntracked()
	}
	return result, err
}

// A worker-only patch is useful without an acceptance decision, but
// the fallback must also require a service with private index inspection.
func (c *Client) InspectFinishedWorktree(ctx context.Context, workerID, requestID string) (core.RequestChanges, error) {
	result, err := c.InspectRequestChanges(ctx, requestID, true)
	if errors.Is(err, errOlderService) {
		result.Worktree, err = c.WorktreeChanges(ctx, workerID)
	}
	return result, err
}

func (c *Client) StartIndependentReview(ctx context.Context, input core.ReviewRequestInput) (core.Receipt, error) {
	return c.submit(ctx, "/v3/requests/review", input)
}
