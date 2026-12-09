package local

import (
	"context"
	"net/http"
	"os"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
)

type ServiceIdentity struct {
	PID   int             `json:"pid"`
	Build buildinfo.Build `json:"build"`
}

// ServiceIdentity reports the process actually serving this socket. An
// older service can answer with an unsupported route.
func (c *Client) ServiceIdentity(ctx context.Context) (ServiceIdentity, error) {
	return call[ServiceIdentity](ctx, c, http.MethodGet, "/service", nil)
}

func registerServiceIdentity(mux *http.ServeMux) {
	identity := ServiceIdentity{PID: os.Getpid(), Build: buildinfo.Current()}
	mux.HandleFunc("GET /service", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, identity)
	})
}
