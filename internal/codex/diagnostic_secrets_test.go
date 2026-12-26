package codex

import (
	"github.com/jphwwu/better-orchestrator/internal/redact"
	"github.com/jphwwu/better-orchestrator/internal/redact/redacttest"
	"testing"
)

func TestDiagnosticSecretsSelectedServer(t *testing.T) {
	config := []byte(`{"url":"https://proxyFixture:z8W@example.invalid","env":{"API_KEY":"v8K","PORT":"4321"},"http_headers":{"Authorization":"Bearer short"},"args":["--token","secretFixture"]}`)
	filter := redact.New(serverCredentials(config))
	got := filter.Text("control 4321 proxyFixture z8W short secretFixture v8K")
	redacttest.Check(t, "selected server", got, "control 4321", "proxyFixture", "z8W", "short", "secretFixture", "v8K")
}
