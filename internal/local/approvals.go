package local

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func registerApprovals(mux *http.ServeMux, s *core.Service, actor role) {
	mux.HandleFunc("POST /approvals/{id}/{decision}", func(w http.ResponseWriter, r *http.Request) {
		if actor != user {
			writeError(w, http.StatusForbidden, errors.New("only the TUI can decide approvals"))
			return
		}
		if err := s.DecideApproval(r.PathValue("id"), r.PathValue("decision")); err != nil {
			writeError(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, http.StatusOK, struct{}{})
	})
	if actor == user {
		mux.HandleFunc("POST /workers/{workerID}/requests/{requestID}/approvals/{id}/{decision}", func(w http.ResponseWriter, r *http.Request) {
			if err := s.DecideApprovalForRequest(r.PathValue("workerID"), r.PathValue("requestID"), r.PathValue("id"), r.PathValue("decision")); err != nil {
				writeError(w, http.StatusConflict, err)
				return
			}
			writeJSON(w, http.StatusOK, struct{}{})
		})
	}
}

func (c *Client) DecideApproval(ctx context.Context, id, decision string) error {
	_, err := call[struct{}](ctx, c, http.MethodPost, "/approvals/"+url.PathEscape(id)+"/"+url.PathEscape(decision), nil)
	return err
}

func (c *Client) DecideApprovalForRequest(ctx context.Context, workerID, requestID, id, decision string) error {
	return c.decideForRequest(ctx, workerID, requestID, "approvals", id, decision, nil)
}

func (c *Client) decideForRequest(ctx context.Context, workerID, requestID, operation, id, decision string, body io.Reader) error {
	path := "/workers/" + url.PathEscape(workerID) + "/requests/" + url.PathEscape(requestID) +
		"/" + operation + "/" + url.PathEscape(id) + "/" + url.PathEscape(decision)
	_, err := call[struct{}](ctx, c, http.MethodPost, path, body)
	return err
}
