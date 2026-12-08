package local

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func registerWorkerClose(mux *http.ServeMux, service *core.Service, actor role) {
	mux.HandleFunc("POST /workers/{workerID}/close", func(w http.ResponseWriter, r *http.Request) {
		workerID := r.PathValue("workerID")
		var err error
		if actor == user {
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
			writeJSON(w, http.StatusOK, struct{}{})
		}
	})
}

func (c *Client) CloseWorker(ctx context.Context, workerID string) error {
	_, err := call[struct{}](ctx, c, http.MethodPost, "/workers/"+url.PathEscape(workerID)+"/close", nil)
	return err
}
