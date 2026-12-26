package copilot

import (
	"errors"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/redact/redacttest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestDiagnosticSecretsCopilotReopen(t *testing.T) {
	f := newFixture(t)
	source := userConfigFixture(t)
	writeConfigFixture(t, f.home, "service-file", "keep")
	writeConfigFixture(t, source, mcpConfigFile, `{"mcpServers":{
		"remote":{"type":"http","url":"https://proxyFixture:z8W@example.invalid?api_key=queryFixture","headers":{"Authorization":"Basic v8K"}},
		"local":{"command":"/bin/echo","args":["--token=argumentFixture"],"env":{"DB_PASSWORD":"p4Z","DEBUG":"1","NODE_ENV":"integration","API_TOKEN":"fragNorthfragSouth"}}}}`)
	access := worker.StartAccess{CopilotConfig: "user"}
	for range 2 {
		m, err := prepareFixtureConfiguration(source, f, access)
		if err != nil {
			t.Fatal(err)
		}
		const echo = "fixture-control 1 integration p4Z z8W v8K argumentFixture queryFixture proxyFixture"
		check := func(surface, text string) {
			t.Helper()
			redacttest.Check(t, surface, text, "fixture-control 1 integration", "p4Z", "z8W", "v8K", "argumentFixture", "queryFixture", "proxyFixture", "fragNorth", "fragSouth", "foreign-content")
		}
		cause := errors.New(echo)
		failure := m.redactError(cause)
		if !errors.Is(failure, cause) {
			t.Fatal("lost error identity")
		}
		check("startup and resume", failure.Error())
		writeConfigFixture(t, f.home, "session-state/current/events.jsonl", `{"message":"`+echo+`","delta":"fragNorth"}
{"delta":"fragSouth"}`)
		writeConfigFixture(t, f.home, "session-state/other/events.jsonl", `{"message":"foreign-content"}`)
		s := Session{home: f.home, sessionID: "current", imported: m}
		dir := t.TempDir()
		if _, err := s.KeepRecord(t.Context(), dir, "record.json"); err != nil {
			t.Fatal(err)
		}
		check("export", readConfigFixture(t, dir, "record.json"))
		if !strings.Contains(readConfigFixture(t, f.home, mcpConfigFile), "p4Z") {
			t.Fatal("the runtime's actual configuration was edited")
		}
		writeConfigFixture(t, source, mcpConfigFile, `{"mcpServers":{}}`)
	}
}

func TestDiagnosticSecretsTornSession(t *testing.T) {
	f := newFixture(t)
	writeConfigFixture(t, f.home, "session-state/current/events.jsonl", `{"text":"unparsedMarker`)
	writeConfigFixture(t, f.home, "session-state/current/session.json", `{"message":"fixture-control"}`)
	s := Session{home: f.home, sessionID: "current"}
	dir := t.TempDir()
	if _, err := s.KeepRecord(t.Context(), dir, "record.json"); err != nil {
		t.Fatal(err)
	}
	got := readConfigFixture(t, dir, "record.json")
	redacttest.Check(t, "torn export", got, "fixture-control", "unparsedMarker")
	if !strings.Contains(got, "omitted: invalid runtime record") {
		t.Fatal("missing omission notice")
	}
}
