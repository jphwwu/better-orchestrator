package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func registerWorkerProfiles(mux *http.ServeMux, service *core.Service) {
	mux.HandleFunc("POST /v5/worker-start-preview", profileJSONHandler(service.PreviewWorkerStart))
	mux.HandleFunc("POST /v4/worker-start-preview", profileJSONHandler(service.PreviewWorkerStart))
	mux.HandleFunc("POST /v2/worker-start-preview", profileJSONHandler(service.PreviewWorkerStart))
	mux.HandleFunc("POST /worker-start-preview", profileJSONHandler(service.PreviewWorkerStart))
	mux.HandleFunc("POST /worker-profiles", profileJSONHandler(service.SaveWorkerProfile))
	mux.HandleFunc("PATCH /worker-profiles", profileJSONHandler(service.EditWorkerProfile))
	mux.HandleFunc("GET /worker-profiles", func(w http.ResponseWriter, _ *http.Request) {
		result, err := service.ListWorkerProfiles()
		writeProfileResult(w, result, err)
	})
	mux.HandleFunc("GET /worker-profiles/{name}", func(w http.ResponseWriter, r *http.Request) {
		result, err := service.WorkerProfile(r.PathValue("name"))
		writeProfileResult(w, result, err)
	})
	mux.HandleFunc("DELETE /worker-profiles/{name}", func(w http.ResponseWriter, r *http.Request) {
		result, err := service.RemoveWorkerProfile(r.PathValue("name"))
		writeProfileResult(w, result, err)
	})
}

func profileJSONHandler[Input, Output any](handle func(Input) (Output, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var input Input
		decoder, err := decodeRequestBody(w, r, &input, true)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if decoder.Decode(new(json.RawMessage)) != io.EOF {
			writeError(w, http.StatusBadRequest, errors.New("profile options must contain a single JSON object"))
			return
		}

		result, err := handle(input)
		writeProfileResult(w, result, err)
	}
}

func writeProfileResult(w http.ResponseWriter, result any, err error) {
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	writeJSON(w, http.StatusOK, result)
}

func (c *Client) PreviewWorkerStart(ctx context.Context, options core.WorkerStartOptions) (core.WorkerStartPreview, error) {
	path := "/worker-start-preview"
	if options.Reviewer.MayReview(options.Profile, options.NoReview, "") {
		path = "/v5/worker-start-preview"
	} else if options.RequiredCases != nil {
		path = "/v4/worker-start-preview"
	} else if options.ProjectOnly {
		path = "/v2/worker-start-preview"
	}
	return callProfileJSON[core.WorkerStartPreview](ctx, c, http.MethodPost, path, options)
}

func (c *Client) SaveWorkerProfile(ctx context.Context, input core.WorkerProfileInput) (core.WorkerProfile, error) {
	return callProfileJSON[core.WorkerProfile](ctx, c, http.MethodPost, "/worker-profiles", input)
}

func (c *Client) EditWorkerProfile(ctx context.Context, input core.WorkerProfileInput) (core.WorkerProfile, error) {
	return callProfileJSON[core.WorkerProfile](ctx, c, http.MethodPatch, "/worker-profiles", input)
}

func (c *Client) ListWorkerProfiles(ctx context.Context) (core.WorkerProfileList, error) {
	return call[core.WorkerProfileList](ctx, c, http.MethodGet, "/worker-profiles", nil)
}

func (c *Client) WorkerProfile(ctx context.Context, name string) (core.WorkerProfile, error) {
	return call[core.WorkerProfile](ctx, c, http.MethodGet, "/worker-profiles/"+url.PathEscape(name), nil)
}

func (c *Client) RemoveWorkerProfile(ctx context.Context, name string) (core.WorkerProfile, error) {
	return call[core.WorkerProfile](ctx, c, http.MethodDelete, "/worker-profiles/"+url.PathEscape(name), nil)
}

func callProfileJSON[Output any](ctx context.Context, c *Client, method, path string, input any) (Output, error) {
	var zero Output
	body, err := json.Marshal(input)
	if err != nil {
		return zero, err
	}

	return call[Output](ctx, c, method, path, bytes.NewReader(body))
}
