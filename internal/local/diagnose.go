package local

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// registerDiagnose serves diagnose to the coordinating agent. It only reads.
func registerDiagnose(mux *http.ServeMux, service *core.Service, actor role) {
	if actor != coordinator {
		return
	}
	mux.HandleFunc("GET /requests/{id}/diagnosis", func(w http.ResponseWriter, r *http.Request) {
		diagnosis, err := service.Diagnose(r.PathValue("id"))
		switch {
		case errors.Is(err, core.ErrRequestNotFound):
			writeError(w, http.StatusNotFound, err)
		case err != nil:
			writeError(w, http.StatusBadRequest, err)
		default:
			writeJSON(w, http.StatusOK, diagnosis)
		}
	})
}

// teeLogToFile writes the standard logger's lines to path as well as to
// where they went, and returns the function that undoes it. A log file that
// cannot be opened leaves the logger as it was.
func teeLogToFile(path string) func() {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		log.Printf("no service log in %s: %v", path, err)
		return func() {}
	}

	previous := log.Writer()
	log.SetOutput(io.MultiWriter(previous, file))
	return func() {
		log.SetOutput(previous)
		_ = file.Close()
	}
}

// Diagnose returns the shared service's diagnosis of a request. An older
// service without the route answers a bare 404; the client says to update
// it, while an unknown request ID keeps its own error.
func (c *Client) Diagnose(ctx context.Context, requestID string) (core.Diagnosis, error) {
	diagnosis, err := call[core.Diagnosis](ctx, c, http.MethodGet, "/requests/"+url.PathEscape(requestID)+"/diagnosis", nil)
	if err == nil && diagnosis.CredentialSources == nil {
		diagnosis.CredentialSources = core.UnreportedCredentialSources()
	}
	return diagnosis, err
}
