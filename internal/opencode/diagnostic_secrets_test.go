//go:build darwin

package opencode

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/redact/redacttest"
)

func TestDiagnosticSecretsOpenCodeExport(t *testing.T) {
	f := newRecordFixture(t, `printf '%s' '{"error":{"status":429,"message":"fixture-control p4Z proxyFixture z8W","body":"Authorization: Basic v8K","headers":{"Authorization":"Bearer unknownFixture"}},"parts":[{"text":"fragNorth"},{"text":"fragSouth"}]}'`,
		"PROVIDER_API_KEY=p4Z", "HTTPS_PROXY=http://proxyFixture:z8W@example.invalid", "ACCESS_TOKEN=fragNorthfragSouth")
	record, err := f.session.KeepRecord(t.Context(), f.out, "record.json")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(record.Path)
	if err != nil || !json.Valid(data) || !strings.Contains(string(data), `"status":429`) {
		t.Fatal("missing export or status")
	}
	redacttest.Check(t, "export", string(data), "fixture-control", "p4Z", "v8K", "proxyFixture", "z8W", "unknownFixture", "fragNorth", "fragSouth")
}

func TestDiagnosticSecretsOpenCodeErrors(t *testing.T) {
	for _, raw := range []string{"fixture-control Authorization: Basic v8K", "fixture-control Proxy-Authorization: Bearer p4Z", "fixture-control https://proxyFixture:z8W@example.invalid"} {
		redacttest.Check(t, "provider message", providerMessage(raw), "fixture-control", "v8K", "p4Z", "z8W", "proxyFixture")
		redacttest.Check(t, "export stderr", exportFailure(errors.New("failed"), raw, nil), "fixture-control", "v8K", "p4Z", "z8W", "proxyFixture")
	}
}

func TestDiagnosticSecretsOpenCodeRotatedFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := newRecordFixture(t, `printf '%s' '{"error":{"message":"fixture-control p4Z z8W"}}'`)
	path := filepath.Join(dir, "db.env")
	f.session.hostDirs.EnvFile = path
	f.session.rememberEnvFile([]string{"p4Z"})
	if err := os.WriteFile(path, []byte("DB_PASSWORD=z8W\n"), 0600); err != nil {
		t.Fatal(err)
	}
	record, err := f.session.KeepRecord(t.Context(), f.out, "rotated.json")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(record.Path)
	if err != nil {
		t.Fatal(err)
	}
	redacttest.Check(t, "rotated export", string(data), "fixture-control", "p4Z", "z8W")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if record, err := f.session.KeepRecord(t.Context(), f.out, "no-file.json"); err == nil || record.Path != "" {
		t.Fatal("kept an unverifiable export")
	}
}

func TestDiagnosticSecretsOpenCodeTruncatedStderr(t *testing.T) {
	f := newRecordFixture(t, `printf '%4088s' x >&2; printf '%s' fragNorthfragSouth >&2; exit 1`, "PROVIDER_API_KEY=fragNorthfragSouth")
	_, err := f.session.KeepRecord(t.Context(), f.out, "record.json")
	if err == nil {
		t.Fatal("missing export error")
	}
	redacttest.Check(t, "truncated stderr", err.Error(), "export failed", "fragNorth", "fragSouth")
}
