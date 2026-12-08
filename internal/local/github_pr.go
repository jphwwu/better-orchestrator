package local

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func registerGitHubPR(mux *http.ServeMux, service *core.Service, actor role) {
	mux.HandleFunc("GET /workers/{id}/github-pr", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		result, err := service.InspectGitHubPR(r.Context(), core.GitHubPRInput{
			WorkerID: r.PathValue("id"), PR: query.Get("pr"), Refresh: query.Get("refresh") == "true",
		})
		writeGitHubResult(w, http.StatusOK, result, err)
	})
	if actor == coordinator {
		mux.HandleFunc("POST /workers/{id}/github-feedback", func(w http.ResponseWriter, r *http.Request) {
			var input core.GitHubFeedbackInput
			decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&input); err != nil {
				writeError(w, http.StatusBadRequest, err)
				return
			}

			input.WorkerID = r.PathValue("id")
			input.WorkerOwner = requestWorkerOwner(r)
			receipt, err := service.SubmitGitHubFeedback(r.Context(), input)
			writeGitHubResult(w, http.StatusAccepted, receipt, err)
		})
	}
}

func writeGitHubResult(w http.ResponseWriter, success int, result any, err error) {
	switch {
	case errors.Is(err, core.ErrWorkerNotFound):
		writeError(w, http.StatusNotFound, err)
	case err != nil:
		writeError(w, http.StatusBadRequest, err)
	default:
		writeJSON(w, success, result)
	}
}

func (c *Client) InspectGitHubPR(ctx context.Context, input core.GitHubPRInput) (core.GitHubPRSummary, error) {
	query := url.Values{}
	if input.PR != "" {
		query.Set("pr", input.PR)
	}
	if input.Refresh {
		query.Set("refresh", "true")
	}

	path := "/workers/" + url.PathEscape(input.WorkerID) + "/github-pr?" + query.Encode()
	return call[core.GitHubPRSummary](ctx, c, http.MethodGet, path, nil)
}

func (c *Client) SubmitGitHubFeedback(ctx context.Context, input core.GitHubFeedbackInput) (core.Receipt, error) {
	return c.submit(ctx, "/workers/"+url.PathEscape(input.WorkerID)+"/github-feedback", input)
}
