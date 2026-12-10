package opencode

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriterConfigTurnsOffEnvSecretsAndKeepsOtherExperimentalSettings(t *testing.T) {
	sources := []openCodeConfigSource{{Type: "document", Info: map[string]json.RawMessage{
		"experimental": json.RawMessage(`{"env_secrets":true,"todo":true,"subagent_depth":2}`),
	}}}
	policy := WorkerPolicy{Checkout: t.TempDir(), SourceCheckout: t.TempDir(), CommonGitDir: t.TempDir()}

	encoded, err := scopedWritingConfig(policy, sources, modelSelection{ProviderID: "fixture", Model: "model"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	experimental := experimentalSettings(t, encoded)
	if experimental["env_secrets"] != false {
		t.Errorf("the writer's config keeps env_secrets: %v", experimental)
	}
	if experimental["todo"] != true || experimental["subagent_depth"] != float64(2) {
		t.Errorf("the writer's config changed other experimental settings: %v", experimental)
	}
}

func TestWriterConfigTurnsOffEnvSecretsWithoutAnExperimentalBlock(t *testing.T) {
	policy := WorkerPolicy{Checkout: t.TempDir(), SourceCheckout: t.TempDir(), CommonGitDir: t.TempDir()}

	encoded, err := scopedWritingConfig(policy, nil, modelSelection{ProviderID: "fixture", Model: "model"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	if experimental := experimentalSettings(t, encoded); experimental["env_secrets"] != false {
		t.Errorf("the writer's config does not turn off env_secrets: %v", experimental)
	}
}

// A read-only worker reads the user's own configuration files. OpenCode takes
// the whole experimental block from the highest-priority document that has
// one, so adding a block to the worker's config would hide the user's other
// experimental settings; the environment turns env_secrets off instead.
func TestReadOnlyConfigTurnsOffEnvSecretsOnlyInAnInheritedExperimentalBlock(t *testing.T) {
	policy := WorkerPolicy{Checkout: t.TempDir()}

	t.Setenv("OPENCODE_CONFIG_CONTENT", `{"experimental":{"env_secrets":true,"todo":true}}`)
	encoded, err := workerConfig(policy)
	if err != nil {
		t.Fatal(err)
	}
	if experimental := experimentalSettings(t, encoded); experimental["env_secrets"] != false || experimental["todo"] != true {
		t.Errorf("the read-only config does not turn off only env_secrets: %v", experimental)
	}

	t.Setenv("OPENCODE_CONFIG_CONTENT", `{"small_model":"fixture/small"}`)
	encoded, err = workerConfig(policy)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]json.RawMessage
	if err := json.Unmarshal([]byte(encoded), &config); err != nil {
		t.Fatal(err)
	}
	if _, found := config["experimental"]; found {
		t.Errorf("the read-only config adds an experimental block that hides the user's: %s", config["experimental"])
	}
}

func TestReadOnlyConfigLeavesANonObjectExperimentalValueAlone(t *testing.T) {
	for _, value := range []string{"null", "true", `"on"`, "[]"} {
		t.Setenv("OPENCODE_CONFIG_CONTENT", `{"experimental":`+value+`}`)

		encoded, err := workerConfig(WorkerPolicy{Checkout: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		var config map[string]json.RawMessage
		if err := json.Unmarshal([]byte(encoded), &config); err != nil {
			t.Fatal(err)
		}
		if string(config["experimental"]) != value {
			t.Errorf("experimental %s: the read-only config rewrote it to %s", value, config["experimental"])
		}
	}
}

func TestWriterConfigReplacesANonObjectExperimentalValue(t *testing.T) {
	for _, value := range []string{"null", "true", `"on"`, "[]"} {
		config := map[string]json.RawMessage{"experimental": json.RawMessage(value)}
		policy := WorkerPolicy{Checkout: filepath.Join(t.TempDir(), "worktrees", "worker"), SourceCheckout: t.TempDir(), CommonGitDir: t.TempDir()}

		encoded, err := json.Marshal(applyWorkerConfig(policy, config))
		if err != nil {
			t.Fatal(err)
		}
		if experimental := experimentalSettings(t, string(encoded)); experimental["env_secrets"] != false || len(experimental) != 1 {
			t.Errorf("experimental %s: the writer's config has %v, want only env_secrets false", value, experimental)
		}
	}
}

func TestWorkersNeverSeeTheEnvSecretsFlag(t *testing.T) {
	t.Setenv("OPENCODE_FLAGS", "env_secrets, todo,all")
	policies := map[string]WorkerPolicy{
		"read-only": {Checkout: t.TempDir()},
		"writing":   {Checkout: filepath.Join(t.TempDir(), "worktrees", "worker"), SourceCheckout: t.TempDir(), CommonGitDir: t.TempDir()},
	}
	for name, policy := range policies {
		process, err := commandInSandbox(t.Context(), "/usr/bin/true", t.TempDir(), policy, loginFiles{})
		if err != nil {
			t.Fatal(err)
		}
		if policy.writing() {
			// The writer's launch replaces the environment with the scoped one.
			process.Env = scopedWorkerEnvironment(process, "config", "private.db", workerEnvironmentScope{})
		}

		flags := openCodeFlags(t, name, process.Env)
		if !strings.HasSuffix(flags, ",-env_secrets") && flags != "-env_secrets" {
			t.Errorf("the %s worker's OPENCODE_FLAGS does not end by turning env_secrets off: %q", name, flags)
		}
		for _, item := range strings.Split(flags, ",") {
			if strings.TrimSpace(item) == "env_secrets" {
				t.Errorf("the %s worker sees the env_secrets flag: %q", name, flags)
			}
		}
		if name == "read-only" && (!strings.Contains(flags, "todo") || !strings.Contains(flags, "all")) {
			t.Errorf("the read-only worker lost its other flags: %q", flags)
		}
	}
}

func TestWriterEnvironmentAddsNoOtherFlags(t *testing.T) {
	command := &exec.Cmd{Dir: t.TempDir(), Env: []string{"PATH=/usr/bin", "OPENCODE_FLAGS=todo"}}

	flags := openCodeFlags(t, "writing", scopedWorkerEnvironment(command, "config", "private.db", workerEnvironmentScope{}))

	if flags != "-env_secrets" {
		t.Errorf("the writer's OPENCODE_FLAGS = %q, want only -env_secrets", flags)
	}
}

func TestWithoutEnvSecretsFlag(t *testing.T) {
	for _, test := range []struct{ inherited, want string }{
		{"", "-env_secrets"},
		{"env_secrets", "-env_secrets"},
		{" env_secrets ,todo", "todo,-env_secrets"},
		{"all,-media_blob,-env_secrets", "all,-media_blob,-env_secrets"},
		{",,todo,", "todo,-env_secrets"},
	} {
		if got := withoutEnvSecretsFlag(test.inherited); got != test.want {
			t.Errorf("withoutEnvSecretsFlag(%q) = %q, want %q", test.inherited, got, test.want)
		}
	}
}

func experimentalSettings(t *testing.T, encoded string) map[string]any {
	t.Helper()
	var config struct {
		Experimental map[string]any `json:"experimental"`
	}
	if err := json.Unmarshal([]byte(encoded), &config); err != nil {
		t.Fatal(err)
	}

	return config.Experimental
}

func openCodeFlags(t *testing.T, name string, environment []string) string {
	t.Helper()
	var values []string
	for _, entry := range environment {
		if value, found := strings.CutPrefix(entry, "OPENCODE_FLAGS="); found {
			values = append(values, value)
		}
	}
	if len(values) != 1 {
		t.Fatalf("the %s worker's environment has %d OPENCODE_FLAGS entries, want 1: %q", name, len(values), values)
	}

	return values[0]
}
