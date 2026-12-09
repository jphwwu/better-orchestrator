package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpdateExplainsOfflineInstallerFailure(t *testing.T) {
	state := t.TempDir()
	if err := os.Chmod(state, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", state)
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	fakeGo := "#!/bin/sh\necho 'Could not resolve host: github.com' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(fakeGo), 0700); err != nil {
		t.Fatal(err)
	}

	err := run(t.Context(), []string{"update"})
	if err == nil || !strings.Contains(err.Error(), "check your network connection") || !strings.Contains(err.Error(), "Could not resolve host") {
		t.Fatalf("update = %v, want the installer error and a clear network explanation", err)
	}
}

func TestUpdateDocumentationExplainsHowToReconnect(t *testing.T) {
	for _, path := range []string{"../../README.md", "../../docs/coordinating-agent.md"} {
		doc, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(path, "README.md") && (!strings.Contains(string(doc), "GOPROXY=direct go install github.com/jphwwu/better-orchestrator/cmd/better-orchestrator@main") || strings.Contains(string(doc), "better-orchestrator@latest")) {
			t.Errorf("%s documents a different install target than update", path)
		}
		for _, want := range []string{"update --wait", "/mcp → Reconnect"} {
			if !strings.Contains(string(doc), want) {
				t.Errorf("%s is missing %q", path, want)
			}
		}
	}
}
