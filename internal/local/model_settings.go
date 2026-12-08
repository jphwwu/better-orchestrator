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

func (c *Client) WorkerModelOptions(ctx context.Context, workerID string) (core.WorkerModelCatalog, error) {
	return call[core.WorkerModelCatalog](ctx, c, http.MethodGet, workerModelPath(workerID), nil)
}

func (c *Client) QueueWorkerModel(ctx context.Context, workerID string, settings codex.ModelSettings) error {
	body, err := json.Marshal(settings)
	if err != nil {
		return err
	}

	_, err = call[struct{}](ctx, c, http.MethodPut, workerModelPath(workerID), bytes.NewReader(body))
	return err
}

func workerModelPath(workerID string) string {
	return "/workers/" + url.PathEscape(workerID) + "/model"
}

func registerModelSettings(mux *http.ServeMux, service *core.Service, actor role) {
	mux.HandleFunc("GET /workers/{workerID}/model", func(w http.ResponseWriter, r *http.Request) {
		if actor != user {
			writeError(w, http.StatusForbidden, errors.New("only the user can open the model picker"))
			return
		}

		options, err := service.WorkerModelOptions(r.Context(), r.PathValue("workerID"))
		if err != nil {
			writeModelError(w, err)
			return
		}

		writeJSON(w, http.StatusOK, options)
	})
	mux.HandleFunc("PUT /workers/{workerID}/model", func(w http.ResponseWriter, r *http.Request) {
		if actor != user {
			writeError(w, http.StatusForbidden, errors.New("only the user can change the worker model without a request"))
			return
		}

		var input codex.ModelSettings
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}

		if err := service.QueueWorkerModel(r.Context(), r.PathValue("workerID"), input); err != nil {
			writeModelError(w, err)
			return
		}

		writeJSON(w, http.StatusOK, struct{}{})
	})
}

func writeModelError(w http.ResponseWriter, err error) {
	if errors.Is(err, core.ErrWorkerNotFound) {
		writeError(w, http.StatusNotFound, err)
		return
	}

	writeError(w, http.StatusBadRequest, err)
}
