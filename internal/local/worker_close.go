package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func registerWorkerClose(mux *http.ServeMux, service *core.Service, actor role) {
	closeWorker := func(w http.ResponseWriter, r *http.Request) {
		workerID := r.PathValue("workerID")
		var result core.CloseResult
		var err error
		if actor == user {
			result, err = service.CloseWorkerResult(r.Context(), workerID, r.URL.Query().Get("idle") == "true")
		} else {
			result, err = service.CloseOwnedWorkerResult(r.Context(), workerID, requestWorkerOwner(r).OwnerID)
		}
		switch {
		case errors.Is(err, core.ErrWorkerNotFound):
			writeError(w, http.StatusNotFound, err)
		case errors.Is(err, core.ErrWorkerCloseRefused):
			writeError(w, http.StatusForbidden, err)
		case err != nil:
			writeError(w, http.StatusInternalServerError, err)
		default:
			writeJSON(w, http.StatusOK, result)
		}
	}
	mux.HandleFunc("POST /v2/workers/{workerID}/close", closeWorker)
	mux.HandleFunc("POST /workers/{workerID}/close", closeWorker)
}

// CloseIdleWorker closes the worker unless it has work to do. A refusal wraps
// core.ErrWorkerCloseRefused.
func (c *Client) CloseIdleWorker(ctx context.Context, workerID string) error {
	_, err := c.CloseIdleWorkerResult(ctx, workerID)
	return err
}

// CloseIdleWorkerResult is CloseIdleWorker that also answers with what became
// of the worker's worktree.
func (c *Client) CloseIdleWorkerResult(ctx context.Context, workerID string) (core.CloseResult, error) {
	result, err := c.closeWorker(ctx, workerID, "?idle=true")
	if prefix := core.ErrWorkerCloseRefused.Error() + ": "; err != nil && strings.HasPrefix(err.Error(), prefix) {
		return result, fmt.Errorf("%w: %s", core.ErrWorkerCloseRefused, strings.TrimPrefix(err.Error(), prefix))
	}

	return result, err
}

func (c *Client) CloseWorker(ctx context.Context, workerID string) error {
	_, err := c.CloseWorkerResult(ctx, workerID)
	return err
}

// CloseWorkerResult is CloseWorker that also answers with what became of the
// worker's worktree.
func (c *Client) CloseWorkerResult(ctx context.Context, workerID string) (core.CloseResult, error) {
	return c.closeWorker(ctx, workerID, "")
}

// CloseOwnedWorker closes an idle worker of this conversation and answers with
// the worker and where it went. A refusal wraps core.ErrWorkerCloseRefused.
func (c *Client) CloseOwnedWorker(ctx context.Context, workerID string) (core.CloseResult, error) {
	result, err := c.closeWorker(ctx, workerID, "")
	if prefix := core.ErrWorkerCloseRefused.Error() + ": "; err != nil && strings.HasPrefix(err.Error(), prefix) {
		reason := strings.TrimPrefix(err.Error(), prefix)
		err = fmt.Errorf("%w: %s", core.ErrWorkerCloseRefused, reason)
		// The text is all that crosses the socket; an older service words it differently.
		switch {
		case strings.Contains(reason, "still canceling") || strings.Contains(reason, "close it once it is ready"):
			err = core.CancelingRefusal(reason)
		case strings.Contains(reason, "a restart is handing"):
			err = core.RestartingRefusal(reason)
		}
	}
	return result, err
}

func (c *Client) closeWorker(ctx context.Context, workerID, query string) (core.CloseResult, error) {
	result, err := worktreeCall[core.CloseResult](ctx, c, http.MethodPost, workerID, "/close"+query)
	const unconfirmed = "Close result is unconfirmed. Check the worker, its checkout and branch before retrying close"
	if ctx.Err() != nil {
		return core.CloseResult{}, fmt.Errorf("%s: %w", unconfirmed, ctx.Err())
	}
	if err != nil {
		// A decoder can populate fields before rejecting a broken reply.
		if result.WorkerID != "" || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return core.CloseResult{}, fmt.Errorf("%s: %w", unconfirmed, err)
		}
		return core.CloseResult{}, err
	}
	if result.WorkerID == "" || result.WorkerID != workerID || result.Message == "" ||
		result.BranchRemoved && !result.WorktreeRemoved || result.WorktreeRemoved && result.WorktreeKept != "" ||
		result.CleanupUnconfirmed != "" && (result.BranchRemoved || result.WorktreeKept != "") {
		return core.CloseResult{}, errors.New(unconfirmed)
	}
	return result, nil
}
