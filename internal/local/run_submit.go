package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const runSubmitPath = "/runs/submit"

func registerRunSubmit(mux *http.ServeMux, service *core.Service, actor role) {
	if actor != coordinator {
		return
	}
	mux.HandleFunc("POST "+runSubmitPath, func(w http.ResponseWriter, r *http.Request) {
		var input core.SubmitInput
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		input.WorkerOwner = requestWorkerOwner(r)
		result, err := service.SubmitRun(r.Context(), input, false)
		if err != nil && !errors.Is(err, context.Canceled) {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeRequest(w, result, err)
	})
}

func (c *Client) SubmitRun(ctx context.Context, input core.SubmitInput) (core.RunSubmitResult, error) {
	body, err := json.Marshal(input)
	if err != nil {
		return core.RunSubmitResult{}, err
	}
	result, err := call[core.RunSubmitResult](ctx, c, http.MethodPost, runSubmitPath, bytes.NewReader(body))
	return result, olderServiceAnswer(err)
}
