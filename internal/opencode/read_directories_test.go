package opencode

import (
	"encoding/json"
	"reflect"
	"testing"
)

func externalDirectoryDenied(t *testing.T, policy WorkerPolicy) (bool, []restriction) {
	t.Helper()
	config := applyWorkerConfig(policy, map[string]json.RawMessage{})
	var policies, permissions []restriction
	if err := json.Unmarshal(config["policies"], &policies); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(config["permissions"], &permissions); err != nil {
		t.Fatal(err)
	}

	denied := slicesContains(policies, restriction{"tool.use", "external_directory:*", "deny"})
	return denied, permissions
}

func slicesContains(rules []restriction, want restriction) bool {
	for _, rule := range rules {
		if rule == want {
			return true
		}
	}
	return false
}

func TestReadOnlyWorkerKeepsTheExternalDirectoryDenialWithoutReadDirectories(t *testing.T) {
	denied, _ := externalDirectoryDenied(t, WorkerPolicy{Checkout: "/repo"})
	if !denied {
		t.Fatal("a read-only worker lost the policy denial for directories outside its checkout")
	}
}

func TestReadDirectoriesLiftOnlyTheBlanketDenialAndStayReadOnly(t *testing.T) {
	denied, permissions := externalDirectoryDenied(t, WorkerPolicy{Checkout: "/repo", ReadDirectories: []string{"/state/.review-worker_1"}})
	if denied {
		t.Fatal("a worker with a read directory kept the denial that blocks it")
	}

	// The permission rules still refuse everything but reading and searching,
	// and an external directory is not among the allowed actions.
	if effect := openCodeEffect(permissions, "external_directory", "/home/user/.ssh/*"); effect != "deny" {
		t.Errorf("external_directory = %s, want deny", effect)
	}
	for _, action := range []string{"edit", "shell", "webfetch"} {
		if effect := openCodeEffect(permissions, action, "*"); effect != "deny" {
			t.Errorf("%s = %s, want deny", action, effect)
		}
	}
	if effect := openCodeEffect(permissions, "read", "/state/.review-worker_1/committed.patch"); effect != "allow" {
		t.Errorf("read = %s, want allow", effect)
	}
}

func TestWritingWorkerLiftsTheExternalDirectoryDenialOnlyForReadDirectories(t *testing.T) {
	plain := WorkerPolicy{Checkout: "/worktree", SourceCheckout: "/repo", Branch: "feature"}
	if denied, _ := externalDirectoryDenied(t, plain); !denied {
		t.Fatal("a writing worker without read directories lost the policy denial for directories outside its checkout")
	}

	reading := plain
	reading.ReadDirectories = []string{"/Users/me/tickets"}
	denied, permissions := externalDirectoryDenied(t, reading)
	if denied {
		t.Fatal("a writing worker with a read path kept the denial that blocks it")
	}
	// Every other directory outside the worktree stays refused, and the
	// writer's own rules add no external directory.
	if effect := openCodeEffect(permissions, "external_directory", "/Users/me/.ssh/*"); effect != "deny" {
		t.Errorf("external_directory = %s, want deny", effect)
	}
}

func TestSessionParametersGrantTheReadDirectories(t *testing.T) {
	plain := WorkerPolicy{Checkout: "/repo"}.newSessionParams()
	if _, found := plain["additionalDirectories"]; found || plain["cwd"] != "/repo" {
		t.Fatalf("plain session parameters = %+v", plain)
	}

	granted := WorkerPolicy{Checkout: "/repo", ReadDirectories: []string{"/state/.review-worker_1"}}.newSessionParams()
	if !reflect.DeepEqual(granted["additionalDirectories"], []string{"/state/.review-worker_1"}) || granted["cwd"] != "/repo" {
		t.Fatalf("session parameters = %+v", granted)
	}
}
