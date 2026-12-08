package codex

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "app-server" {
		if _, err := os.Stat(workerPolicyFixture); err == nil {
			if err := scriptWorkerPolicy(); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		}

		var report strings.Builder
		for _, entry := range os.Environ() {
			name, value, _ := strings.Cut(entry, "=")
			fmt.Fprintf(&report, "%s %d\n", name, len(value))
		}
		if err := os.WriteFile("start-environment", []byte(report.String()), 0600); err != nil {
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

func TestAppServerReceivesOnlyRuntimeEnvironment(t *testing.T) {
	dir := t.TempDir()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	allowed := []string{"CODEX_HOME", "HTTPS_PROXY", "SSL_CERT_FILE", "LANG", "JAVA_HOME", "SDKROOT", "GOPRIVATE", "CODEX_CA_CERTIFICATE"}
	excluded := []string{"CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "OLLAMA_API_KEY", "CODEX_FAKE_TOKEN", "LC_SECRET", "GOPROXY", "NPM_TOKEN"}
	for _, name := range append(allowed, excluded...) {
		t.Setenv(name, "fixture")
	}

	// The fixture exits before initialization, after recording its environment.
	_, _ = ModelOptions(t.Context(), binary, dir)
	report, err := os.ReadFile(filepath.Join(dir, "start-environment"))
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range allowed {
		if !strings.Contains("\n"+string(report), "\n"+name+" 7\n") {
			t.Errorf("missing runtime variable %s", name)
		}
	}
	for _, name := range excluded {
		if strings.Contains("\n"+string(report), "\n"+name+" ") {
			t.Errorf("App Server inherited %s", name)
		}
	}
}
