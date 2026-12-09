package local

import (
	"context"
	"errors"
	"net/http"
	"os"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
)

type ServiceIdentity struct {
	PID   int             `json:"pid"`
	Build buildinfo.Build `json:"build"`
}

var ErrServiceBuildUnsupported = errors.New("shared service does not report its build")

// ServiceIdentity reports the process actually serving this socket. An
// older service can answer with an unsupported route.
func (c *Client) ServiceIdentity(ctx context.Context) (ServiceIdentity, error) {
	identity, err := call[ServiceIdentity](ctx, c, http.MethodGet, "/service", nil)
	var response httpResponseError
	if errors.As(err, &response) && (response.status == http.StatusNotFound || response.status == http.StatusMethodNotAllowed) {
		return ServiceIdentity{}, ErrServiceBuildUnsupported
	}
	return identity, err
}

func registerServiceIdentity(mux *http.ServeMux) {
	identity := ServiceIdentity{PID: os.Getpid(), Build: buildinfo.Current()}
	mux.HandleFunc("GET /service", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, identity)
	})
}
