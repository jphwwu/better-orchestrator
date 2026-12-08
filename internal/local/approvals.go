package local

import (
	"context"
	"errors"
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
}

func (c *Client) DecideApproval(ctx context.Context, id, decision string) error {
	_, err := call[struct{}](ctx, c, http.MethodPost, "/approvals/"+url.PathEscape(id)+"/"+url.PathEscape(decision), nil)
	return err
}
