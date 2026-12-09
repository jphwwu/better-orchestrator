package opencode

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// providerCheckFixture installs a fake OpenCode that answers the metadata
// commands, and a data home with the given legacy auth.json; it returns the
// fake's path.
func providerCheckFixture(t *testing.T, authList, debugConfig, legacyAuth string) string {
	t.Helper()
	cmd := fakeOpenCode(t, authList, debugConfig)
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	t.Setenv("OPENCODE_DB", "")
	if legacyAuth != "" {
		if err := os.MkdirAll(filepath.Join(data, "opencode"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(data, "opencode", "auth.json"), []byte(legacyAuth), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return cmd.Path
}

func TestCheckProviderUsesTheWorkersCoverageRule(t *testing.T) {
	const copilotOnly = `[{"id":"github-copilot","name":"GitHub Copilot","connections":[{"type":"credential","id":"c","method":"oauth"}]}]`
	const noConfig = `[{"info":{}}]`
	tests := []struct {
		name, provider, auth, config, legacy string
		wantRefused                          bool
	}{
		{"free opencode model with nothing matching", "opencode", copilotOnly, noConfig, "", false},
		{"opencode-go through the opencode login", "opencode-go", `[{"id":"opencode","connections":[{"type":"credential"}]}]`, noConfig, "", false},
		{"provider defined in opencode.json", "myproxy", copilotOnly, `[{"info":{"providers":{"myproxy":{}}}}]`, "", false},
		{"legacy auth.json login", "anthropic", copilotOnly, noConfig, `{"anthropic":{"type":"api","key":"fixture"}}`, false},
		{"connected provider", "github-copilot", copilotOnly, noConfig, "", false},
		{"nothing connected at all", "openai", `[]`, noConfig, "", false},
		{"absent everywhere", "openai", copilotOnly, noConfig, "", true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			binary := providerCheckFixture(t, test.auth, test.config, test.legacy)

			err := CheckProvider(t.Context(), binary, test.provider)

			var refused *NotConnectedError
			if got := errors.As(err, &refused); got != test.wantRefused {
				t.Fatalf("CheckProvider(%q) = %v, want refused %v", test.provider, err, test.wantRefused)
			}
		})
	}
}

func TestCheckProviderSeesALoginStoredInTheDatabase(t *testing.T) {
	if _, err := os.Stat("/usr/bin/sqlite3"); err != nil {
		t.Skip("sqlite3 is not available")
	}
	binary := providerCheckFixture(t, `[{"id":"github-copilot","connections":[{"type":"credential"}]}]`, `[{"info":{}}]`, "")
	database := filepath.Join(os.Getenv("XDG_DATA_HOME"), "opencode", "opencode.db")
	if err := os.MkdirAll(filepath.Dir(database), 0o700); err != nil {
		t.Fatal(err)
	}
	create := exec.Command("/usr/bin/sqlite3", database, "CREATE TABLE credential (integration_id TEXT); INSERT INTO credential VALUES ('openai');")
	if output, err := create.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}

	if err := CheckProvider(t.Context(), binary, "openai"); err != nil {
		t.Fatalf("a login in the database was refused: %v", err)
	}
	var refused *NotConnectedError
	if err := CheckProvider(t.Context(), binary, "anthropic"); !errors.As(err, &refused) {
		t.Fatalf("a provider absent from the database was %v, want a refusal", err)
	}
}

func TestCheckProviderAllowsWhenItCannotDecide(t *testing.T) {
	if err := CheckProvider(t.Context(), "/nonexistent/opencode", "openai"); err != nil {
		t.Fatalf("an OpenCode that cannot answer refused the start: %v", err)
	}
}
