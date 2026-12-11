package signin

import (
	"context"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/copilotquota"
)

// copilotEnvironment has a Copilot CLI only at the path
// BETTER_ORCHESTRATOR_COPILOT names, printing release on --version.
func copilotEnvironment(release string, signedIn error) (Environment, *string) {
	asked := new(string)
	return Environment{
		Getenv: func(name string) string {
			if name == copilotquota.BinaryEnv {
				return "/opt/copilot-pinned"
			}
			return ""
		},
		LookPath: func(name string) (string, error) {
			if name == "/opt/copilot-pinned" {
				return name, nil
			}
			return "", context.Canceled
		},
		Run: func(_ context.Context, _ []string, name string, args ...string) (string, error) {
			return "GitHub Copilot CLI " + release + ".\n", nil
		},
		CopilotSignedIn: func(_ context.Context, binary string) error {
			*asked = binary
			return signedIn
		},
	}, asked
}

func TestCopilotIsNoRuntimeWhileTheSwitchIsClosed(t *testing.T) {
	if _, found := Lookup("copilot"); found {
		t.Fatal("signin lists the Copilot CLI while its switch is closed")
	}
}

func TestCopilotStartIsCheckedAtTheConfiguredPath(t *testing.T) {
	copilot.EnableForTest(t)
	runtime, found := Lookup("copilot")
	if !found {
		t.Fatal("no Copilot runtime with the switch open")
	}

	env, asked := copilotEnvironment(copilot.Pin, nil)
	if err := runtime.Check(t.Context(), env, ""); err != nil || *asked != "/opt/copilot-pinned" {
		t.Fatalf("signed-in check = %v, asked %q", err, *asked)
	}

	env, _ = copilotEnvironment(copilot.Pin, copilotquota.ErrNotSignedIn)
	if err := runtime.Check(t.Context(), env, ""); err == nil || !strings.Contains(err.Error(), "copilot login") {
		t.Errorf("signed-out check = %v, want the login command", err)
	}

	for _, release := range []string{"1.0.122-1", "1.0.125-0"} {
		env, _ = copilotEnvironment(release, nil)
		err := runtime.Check(t.Context(), env, "")
		if err == nil || !strings.Contains(err.Error(), release) || !strings.Contains(err.Error(), copilot.Pin) {
			t.Errorf("release %s = %v, want a refusal naming both", release, err)
		}
	}
}
