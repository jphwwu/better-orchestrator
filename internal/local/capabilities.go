package local

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/signin"
)

// errUpdateTheService is what a client says when the shared service predates
// a route: it answers with a bare 404.
var errUpdateTheService = errors.New("the shared service runs an older build and has no such route; update the service: better-orchestrator update")

// runtimeVersionReader reads runtime versions with the runtimes' own
// --version. Codex runs the binary the service was started with.
func runtimeVersionReader(codexBinary string) core.VersionReader {
	return func(ctx context.Context, runtime core.Runtime) (string, error) {
		probe, ok := signin.Lookup(string(runtime))
		if !ok {
			return "", errors.New("unknown runtime")
		}
		binary := ""
		if runtime == core.RuntimeCodex {
			binary = codexBinary
		}
		return probe.Version(ctx, signin.DefaultEnvironment(), binary)
	}
}

// registerCapabilities serves runtime_capabilities and list_models to the
// coordinating agent. Both only read, and neither starts a runtime session.
func registerCapabilities(mux *http.ServeMux, service *core.Service, actor role) {
	if actor != coordinator {
		return
	}

	mux.HandleFunc("GET /capabilities", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		report, err := service.RuntimeCapabilities(r.Context(), core.RuntimeCapabilitiesInput{
			Runtime: core.Runtime(query.Get("runtime")), Role: query.Get("role"),
		})
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, report)
	})
	mux.HandleFunc("GET /models", func(w http.ResponseWriter, r *http.Request) {
		report, err := service.ListModels(r.Context(), core.ModelCatalogInput{Runtime: core.Runtime(r.URL.Query().Get("runtime"))})
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, report)
	})
}

// RuntimeCapabilities asks the shared service what each runtime offers.
func (c *Client) RuntimeCapabilities(ctx context.Context, input core.RuntimeCapabilitiesInput) (core.RuntimeCapabilityReport, error) {
	query := url.Values{}
	if input.Runtime != "" {
		query.Set("runtime", string(input.Runtime))
	}
	if input.Role != "" {
		query.Set("role", input.Role)
	}

	report, err := call[core.RuntimeCapabilityReport](ctx, c, http.MethodGet, "/capabilities?"+query.Encode(), nil)
	return report, olderServiceAnswer(err)
}

// ListModels asks the shared service for the models of each runtime.
func (c *Client) ListModels(ctx context.Context, input core.ModelCatalogInput) (core.ModelCatalogReport, error) {
	query := url.Values{}
	if input.Runtime != "" {
		query.Set("runtime", string(input.Runtime))
	}

	report, err := call[core.ModelCatalogReport](ctx, c, http.MethodGet, "/models?"+query.Encode(), nil)
	return report, olderServiceAnswer(err)
}

// olderServiceAnswer turns the bare 404 of a service without the route into
// the hint to update it; any other error stays.
func olderServiceAnswer(err error) error {
	var response httpResponseError
	if errors.As(err, &response) && response.status == http.StatusNotFound && response.message == "" {
		return errUpdateTheService
	}
	return err
}
