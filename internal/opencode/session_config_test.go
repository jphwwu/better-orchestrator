package opencode

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// sessionRejecting starts a Session on a process that answers its first
// request with an ACP error carrying message.
func sessionRejecting(t *testing.T, message string) *Session {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)

	script := `IFS= read -r line; printf '{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"` + message + `"}}\n'; sleep 5`
	session, err := startProcess(ctx, exec.CommandContext(ctx, "/bin/sh", "-c", script), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(session.Close)
	session.sessionID, session.modelID = "ses_test", "opencode-go/minimax-m4"
	return session
}

func TestRejectedModelSelectionNamesTheOptionAndCarriesOpenCodesMessage(t *testing.T) {
	session := sessionRejecting(t, "Model not found: opencode-go/minimax-m4")

	_, err := session.selectModel(context.Background(), "opencode-go/minimax-m4")

	if err == nil {
		t.Fatal("expected the rejection to fail the selection")
	}
	for _, want := range []string{"could not set the model option", "Provider message: Model not found: opencode-go/minimax-m4"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

func TestRejectedEffortSelectionNamesTheOptionAndCarriesOpenCodesMessage(t *testing.T) {
	session := sessionRejecting(t, "No such variant: high")
	var offered sessionConfig
	if err := json.Unmarshal([]byte(`{"configOptions":[{"id":"effort","currentValue":"low","options":[{"value":"low"},{"value":"high"}]}]}`), &offered); err != nil {
		t.Fatal(err)
	}

	_, err := session.selectEffort(context.Background(), "high", offered)

	if err == nil {
		t.Fatal("expected the rejection to fail the selection")
	}
	for _, want := range []string{"could not set the effort option", "Provider message: No such variant: high"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}
