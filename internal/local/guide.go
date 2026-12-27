package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const guidePath = "/v1/runs/guide"

func registerGuide(mux *http.ServeMux, service *core.Service) {
	mux.HandleFunc("POST "+guidePath, func(w http.ResponseWriter, r *http.Request) {
		var input core.GuideInput
		if dec, err := decodeRequestBody(w, r, &input, true); err != nil || dec.Decode(new(any)) != io.EOF {
			writeError(w, http.StatusBadRequest, errors.New("invalid guide input"))
			return
		}
		report, err := service.Guide(r.Context(), requestWorkerOwner(r), input)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, report)
	})
}

func (c *Client) Guide(ctx context.Context, input core.GuideInput) (core.GuideReport, error) {
	if c.workerOwner.OwnerID == "" {
		return core.GuideReport{}, core.ErrNoConversation
	}
	body, err := json.Marshal(input)
	if err != nil {
		return core.GuideReport{}, err
	}
	return call[core.GuideReport](ctx, c, http.MethodPost, guidePath, bytes.NewReader(body))
}
