package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A start with a runtime that is not signed in is refused by the service for
// every client, and nothing is created. The runtime is a fixture script that
// answers the sign-in question; it never touches a real account.
func TestStartRefusesAnUnsignedRuntimeThroughMCPPreviewAndCLI(t *testing.T) {
	fixture := filepath.Join(t.TempDir(), "opencode")
	script := "#!/bin/sh\ncase \"$*\" in\n*\"auth list\"*) echo '[{\"id\":\"openai\",\"connections\":[{\"type\":\"credential\"}]}]' ;;\n*\"debug config\"*) echo '[{\"info\":{}}]' ;;\n*) exit 1 ;;\nesac\n"
	if err := os.WriteFile(fixture, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_OPENCODE", fixture)
	t.Setenv("BETTER_ORCHESTRATOR_NO_SIGNIN_CHECK", "")
	// The check reads OpenCode's login files; point them at an empty home.
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	h := newSessionFixture(t)
	session := connectMCP(h)
	input := map[string]any{"runtime": "opencode", "model": "github-copilot/gpt-5", "repository": h.repo, "task": "Review."}

	expectMCPRequestError(h, session, "start_worker", input, "opencode auth login")
	delete(input, "task")
	expectMCPRequestError(h, session, "preview_worker_start", input, "github-copilot")

	output, err := h.command("start", "--runtime", "opencode", "--model", "github-copilot/gpt-5", "--repo", h.repo, "--task", "Review.").CombinedOutput()
	if err == nil || !strings.Contains(string(output), "opencode auth login") {
		t.Fatalf("CLI start = %v: %s, want the refusal with the fix", err, output)
	}
	if list := mcpJSON[map[string]any](h, session, "list_workers", map[string]any{}); len(list["workers"].([]any)) != 0 {
		t.Fatalf("a refused start left workers: %v", list)
	}
}
