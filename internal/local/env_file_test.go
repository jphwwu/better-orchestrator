package local

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestEnvFileAndPortsAgainstOldServiceGiveUpdateHint(t *testing.T) {
	for _, field := range []string{"env_file", "allow_localhost"} {
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeError(w, http.StatusBadRequest, errors.New(`json: unknown field "`+field+`"`))
		})
		client := &Client{actor: coordinator, http: &http.Client{Transport: profileTestTransport{Handler: handler}}}
		envFile := "/work/db.env"

		_, err := client.Start(t.Context(), core.StartInput{Repository: "/repo", Task: "Write", Role: "writing", EnvFile: &envFile, AllowLocalhost: []int{5432}})
		if err == nil || !strings.Contains(err.Error(), "the shared service runs an older build; update the service: better-orchestrator update") {
			t.Fatalf("%s: old service error = %v", field, err)
		}
	}
}
