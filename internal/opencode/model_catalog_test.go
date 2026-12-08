package opencode

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestReviewerModelCatalogChecksSelectedModelsVariants(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "catalog")
	const script = `#!/bin/sh
case "$*" in
	"--standalone api GET /api/model")
		echo '{"data":[{"providerID":"local","id":"fast","variants":[{"id":"quick"}]},{"providerID":"local","id":"deep","variants":[{"id":"thorough"}]},{"providerID":"local","id":"plain","variants":[]}]}' ;;
	"--standalone api GET /api/model/default")
		echo '{"data":{"providerID":"local","id":"deep","variants":[{"id":"thorough"}]}}' ;;
	*) exit 1 ;;
esac
`
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct{ model, effort, wantError string }{
		{"local/fast", "quick", ""},
		{"local/fast", "thorough", "unsupported reasoning effort"},
		{"local/deep", "thorough", ""},
		{"local/deep", "default", ""},
		{"local/plain", "", ""},
		{"local/plain", "default", "does not offer"},
		{"local/unknown", "", "unsupported OpenCode model"},
		{"", "thorough", ""},
		{"", "quick", "unsupported reasoning effort"},
	} {
		t.Run(tt.model+"/"+tt.effort, func(t *testing.T) {
			process := exec.Command(binary, "acp")
			err := validateCatalogModel(t.Context(), process, worker.ModelSettings{Model: tt.model, Effort: tt.effort})
			if (err == nil) != (tt.wantError == "") || (err != nil && !strings.Contains(err.Error(), tt.wantError)) {
				t.Fatalf("validation error = %v, want %q", err, tt.wantError)
			}
		})
	}
}

func TestReviewerRejectsUnreadableModelCatalog(t *testing.T) {
	for _, response := range []string{"exit 1", "echo '{}'", "echo invalid"} {
		binary := filepath.Join(t.TempDir(), "catalog")
		if err := os.WriteFile(binary, []byte("#!/bin/sh\n"+response+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		settings := worker.ModelSettings{Model: "local/test", Effort: "high"}
		if err := validateCatalogModel(t.Context(), exec.Command(binary, "acp"), settings); err == nil {
			t.Fatalf("accepted settings with catalog response %q", response)
		}
	}
}
