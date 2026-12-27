package local

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"os"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
)

type ServiceIdentity struct {
	PID                int             `json:"pid"`
	Build              buildinfo.Build `json:"build"`
	JointCheckVersion  int             `json:"joint_check_version,omitempty"`
	JointCheckInstance string          `json:"joint_check_instance,omitempty"`
	BuildID            string          `json:"build_id,omitempty"`
}

// The checkout updater stamps the Go build ID of the unstamped candidate
// at link time. A revision and dirty bit alone do not identify a build.
var checkoutBuildID string

var ErrServiceBuildUnsupported = errors.New("shared service does not report its build")

// ServiceIdentity reports the process actually serving this socket. An
// older service without the route reports its build unsupported.
func (c *Client) ServiceIdentity(ctx context.Context) (ServiceIdentity, error) {
	identity, err := call[ServiceIdentity](ctx, c, http.MethodGet, "/service", nil)
	if errors.Is(err, errOlderService) {
		return ServiceIdentity{}, ErrServiceBuildUnsupported
	}
	return identity, err
}

func registerServiceIdentity(mux *http.ServeMux) ServiceIdentity {
	identity := ServiceIdentity{PID: os.Getpid(), Build: buildinfo.Current(), JointCheckVersion: jointCheckVersion,
		JointCheckInstance: rand.Text(), BuildID: checkoutBuildID}
	mux.HandleFunc("GET /service", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, identity)
	})
	return identity
}
