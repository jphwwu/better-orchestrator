package local

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func registerWorkerClose(mux *http.ServeMux, service *core.Service, actor role) {
	mux.HandleFunc("POST /workers/{workerID}/close", func(w http.ResponseWriter, r *http.Request) {
		workerID := r.PathValue("workerID")
		var err error
		if actor == user && r.URL.Query().Get("idle") == "true" {
			err = service.CloseIdleWorker(r.Context(), workerID)
		} else if actor == user {
			err = service.CloseWorker(r.Context(), workerID)
		} else {
			err = service.CloseOwnedWorker(r.Context(), workerID, requestWorkerOwner(r).OwnerID)
		}
		switch {
		case errors.Is(err, core.ErrWorkerNotFound):
			writeError(w, http.StatusNotFound, err)
		case errors.Is(err, core.ErrWorkerCloseRefused):
			writeError(w, http.StatusForbidden, err)
		case err != nil:
			writeError(w, http.StatusInternalServerError, err)
		default:
			result, err := service.ClosedWorkerResult(workerID)
			if err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			writeJSON(w, http.StatusOK, result)
		}
	})
}

// CloseIdleWorker closes the worker unless it has work to do. A refusal wraps
// core.ErrWorkerCloseRefused.
func (c *Client) CloseIdleWorker(ctx context.Context, workerID string) error {
	_, err := call[struct{}](ctx, c, http.MethodPost, "/workers/"+url.PathEscape(workerID)+"/close?idle=true", nil)
	if prefix := core.ErrWorkerCloseRefused.Error() + ": "; err != nil && strings.HasPrefix(err.Error(), prefix) {
		return fmt.Errorf("%w: %s", core.ErrWorkerCloseRefused, strings.TrimPrefix(err.Error(), prefix))
	}

	return err
}

func (c *Client) CloseWorker(ctx context.Context, workerID string) error {
	_, err := call[struct{}](ctx, c, http.MethodPost, "/workers/"+url.PathEscape(workerID)+"/close", nil)
	return err
}

// CloseOwnedWorker closes an idle worker of this conversation and answers with
// the worker and where it went. A refusal wraps core.ErrWorkerCloseRefused.
func (c *Client) CloseOwnedWorker(ctx context.Context, workerID string) (core.CloseResult, error) {
	result, err := call[core.CloseResult](ctx, c, http.MethodPost, "/workers/"+url.PathEscape(workerID)+"/close", nil)
	if prefix := core.ErrWorkerCloseRefused.Error() + ": "; err != nil && strings.HasPrefix(err.Error(), prefix) {
		return result, fmt.Errorf("%w: %s", core.ErrWorkerCloseRefused, strings.TrimPrefix(err.Error(), prefix))
	}

	return result, err
}
