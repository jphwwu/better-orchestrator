package local

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// handlerTransport carries a client's requests to a handler without a socket.
type handlerTransport struct{ handler http.Handler }

func (h handlerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	recorder := httptest.NewRecorder()
	h.handler.ServeHTTP(recorder, request)
	return recorder.Result(), nil
}

func capabilityRoutes(t *testing.T) (*Client, *core.Service) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	if err := os.WriteFile(filepath.Join(config, "settings.json"), []byte(`{"model":"opus"}`), 0600); err != nil {
		t.Fatal(err)
	}
	service, err := core.NewService(t.Context(), t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	service.SetVersionReader(func(_ context.Context, runtime core.Runtime) (string, error) {
		return map[core.Runtime]string{core.RuntimeOpenCode: "2.4.3"}[runtime], nil
	})
	service.SetSignInCheck(func(context.Context, string, string) error { return nil })

	client := clientForDirectory(t.TempDir(), coordinator)
	client.http.Transport = handlerTransport{serverFor(service, coordinator).Handler}
	return client, service
}

func TestCapabilitiesRouteAnswersWhatTheServiceDescribes(t *testing.T) {
	client, _ := capabilityRoutes(t)

	report, err := client.RuntimeCapabilities(t.Context(), core.RuntimeCapabilitiesInput{Runtime: core.RuntimeOpenCode, Role: "writing"})

	if err != nil || len(report.Runtimes) != 1 || len(report.Runtimes[0].Roles) != 1 {
		t.Fatalf("report = %+v, %v", report, err)
	}
	entry := report.Runtimes[0]
	if entry.Version != "2.4.3" || entry.Roles[0].Role != "writing" || entry.Roles[0].SendNow.Support != worker.Unsupported ||
		entry.SignedIn.State != core.SignInYes {
		t.Errorf("entry = %+v", entry)
	}
}

func TestModelsRouteAnswersWhatTheServiceLists(t *testing.T) {
	client, _ := capabilityRoutes(t)

	report, err := client.ListModels(t.Context(), core.ModelCatalogInput{Runtime: core.RuntimeClaudeCode})

	if err != nil || len(report.Runtimes) != 1 || report.Runtimes[0].Catalog || report.Runtimes[0].DefaultModel != "opus" {
		t.Fatalf("report = %+v, %v", report, err)
	}
}

func TestCapabilitiesAndModelsRoutesRefuseAnUnknownRuntime(t *testing.T) {
	client, _ := capabilityRoutes(t)

	if _, err := client.RuntimeCapabilities(t.Context(), core.RuntimeCapabilitiesInput{Runtime: "copilot"}); err == nil || !strings.Contains(err.Error(), "unknown runtime") {
		t.Errorf("capabilities: %v", err)
	}
	if _, err := client.ListModels(t.Context(), core.ModelCatalogInput{Runtime: "copilot"}); err == nil || !strings.Contains(err.Error(), "unknown runtime") {
		t.Errorf("models: %v", err)
	}
}

// Only the coordinating agent asks; the user's socket has no such routes.
func TestCapabilitiesAndModelsRoutesAreNotOnTheUsersSocket(t *testing.T) {
	_, service := capabilityRoutes(t)
	for _, path := range []string{"/capabilities", "/models"} {
		response := httptest.NewRecorder()
		serverFor(service, user).Handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound {
			t.Errorf("%s on the user's socket answered %d", path, response.Code)
		}
	}
}

// An older service answers a bare 404; the client says to update it.
func TestCapabilitiesAndModelsOnAnOlderServiceSayToUpdateTheService(t *testing.T) {
	client := clientForDirectory(t.TempDir(), coordinator)
	client.http.Transport = handlerTransport{http.NotFoundHandler()}

	_, capabilitiesErr := client.RuntimeCapabilities(t.Context(), core.RuntimeCapabilitiesInput{})
	_, modelsErr := client.ListModels(t.Context(), core.ModelCatalogInput{})

	for name, err := range map[string]error{"runtime_capabilities": capabilitiesErr, "list_models": modelsErr} {
		if err == nil || !strings.Contains(err.Error(), "update the service") {
			t.Errorf("%s on an older service = %v", name, err)
		}
	}
}
