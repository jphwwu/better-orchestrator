package claudecode

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestLauncherUsesProviderVariablesOnlyFromUserSettings(t *testing.T) {
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	t.Setenv("CODEX_THREAD_ID", "service-only")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "service-only")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "service-only")
	t.Setenv("ANTHROPIC_API_KEY", "service-only")
	t.Setenv("GIT_CONFIG_PARAMETERS", "service-only")
	t.Setenv("DEVELOPER_DIR", "/fixture/developer")
	settings := []byte(`{"env":{"ANTHROPIC_API_KEY":"settings-key","NPM_TOKEN":"unrelated"}}`)
	if err := os.WriteFile(filepath.Join(config, "settings.json"), settings, 0600); err != nil {
		t.Fatal(err)
	}

	for _, role := range []worker.Role{worker.Writing, worker.ReadOnly} {
		_, env, err := readSettings(config, string(role), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		launch := launcher{role: role, env: env, directory: t.TempDir()}
		got := launch.command(t.Context(), "--print").Environ()
		if !slices.Contains(got, "ANTHROPIC_API_KEY=settings-key") || !slices.Contains(got, "DEVELOPER_DIR=/fixture/developer") {
			t.Errorf("%s worker lost its configured key or toolchain", role)
		}
		for _, entry := range got {
			if strings.Contains(entry, "service-only") || strings.HasPrefix(entry, "NPM_TOKEN=") {
				t.Errorf("%s worker inherited an unrelated value in %s", role, strings.SplitN(entry, "=", 2)[0])
			}
		}
	}
}
