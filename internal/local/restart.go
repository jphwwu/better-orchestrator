package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// RetryFailedRequest runs the worker's failed latest request again.
func (c *Client) RetryFailedRequest(ctx context.Context, workerID string) (core.Receipt, error) {
	return call[core.Receipt](ctx, c, http.MethodPost, workerRestartPath(workerID, "retry"), nil)
}

// RestartWithModel replaces the worker's model and runs its failed latest
// request again.
func (c *Client) RestartWithModel(ctx context.Context, workerID string, settings codex.ModelSettings) (core.Receipt, error) {
	body, err := json.Marshal(settings)
	if err != nil {
		return core.Receipt{}, err
	}

	return call[core.Receipt](ctx, c, http.MethodPost, workerRestartPath(workerID, "restart"), bytes.NewReader(body))
}

func workerRestartPath(workerID, action string) string {
	return "/workers/" + url.PathEscape(workerID) + "/" + action
}

func registerRestart(mux *http.ServeMux, service *core.Service, actor role) {
	mux.HandleFunc("POST /workers/{workerID}/retry", func(w http.ResponseWriter, r *http.Request) {
		if actor != user {
			writeError(w, http.StatusForbidden, errors.New("only the user can retry a failed request without a new task"))
			return
		}

		receipt, err := service.RetryFailedRequest(r.PathValue("workerID"))
		if err != nil {
			writeModelError(w, err)
			return
		}

		writeJSON(w, http.StatusAccepted, receipt)
	})
	mux.HandleFunc("POST /workers/{workerID}/restart", func(w http.ResponseWriter, r *http.Request) {
		if actor != user {
			writeError(w, http.StatusForbidden, errors.New("only the user can restart a failed request with another model"))
			return
		}

		var input codex.ModelSettings
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}

		receipt, err := service.RestartWithModel(r.Context(), r.PathValue("workerID"), input)
		if err != nil {
			writeModelError(w, err)
			return
		}

		writeJSON(w, http.StatusAccepted, receipt)
	})
}
