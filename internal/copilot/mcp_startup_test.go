package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestCopilotWaitsForImportedServersBeforeTheFirstPrompt(t *testing.T) {
	for _, resume := range []bool{false, true} {
		name := "new"
		if resume {
			name = "restored"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			s, peer := mcpStartupSession(t, resume)
			done := make(chan error, 1)
			go func() { done <- peer.initialize(ctx, s) }()

			peer.waitFor(t, ctx, peer.opened)
			peer.events <- testMCPStatusEvent(t, peer.sessionID, "alpha", "connected")
			peer.events <- testMCPStatusEvent(t, peer.sessionID, "beta", "failed")
			peer.events <- testMCPStatusEvent(t, "previous-session", "login", "needs-auth")
			peer.events <- testMCPStatusEvent(t, peer.sessionID, "login", "pending")
			select {
			case <-peer.prompted:
				t.Fatal("sent the first prompt while an installed MCP server was still pending")
			case <-time.After(30 * time.Millisecond):
			}
			peer.events <- testMCPStatusEvent(t, peer.sessionID, "login", "needs-auth")
			peer.waitFor(t, ctx, peer.prompted)
			peer.checkFinished(t, ctx, done)

			want := []worker.MCPServerStatus{
				{Name: "alpha", State: "connected"},
				{Name: "beta", State: "failed"},
				{Name: "login", State: "needs-auth"},
				{Name: "skipped", State: "needs-auth"},
			}
			if got := s.MCPServerStatuses(); !slices.Equal(got, want) {
				t.Fatalf("status = %+v, want %+v", got, want)
			}
		})
	}
}

func TestCopilotShowsServersWithNoEventAsPendingAndProceeds(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	s, peer := mcpStartupSession(t, false)
	done := make(chan error, 1)
	go func() { done <- peer.initialize(ctx, s) }()

	peer.waitFor(t, ctx, peer.opened)
	peer.events <- testMCPStatusEvent(t, peer.sessionID, "beta", "failed")
	peer.waitFor(t, ctx, peer.prompted)
	peer.checkFinished(t, ctx, done)
	want := []worker.MCPServerStatus{
		{Name: "alpha", State: "pending"},
		{Name: "beta", State: "failed"},
		{Name: "login", State: "pending"},
		{Name: "skipped", State: "needs-auth"},
	}
	if got := s.MCPServerStatuses(); !slices.Equal(got, want) {
		t.Fatalf("status after the wait = %+v, want %+v", got, want)
	}

	s.ignore(testMCPStatusEvent(t, peer.sessionID, "alpha", "connected"))
	want[0].State = "connected"
	if got := s.MCPServerStatuses(); !slices.Equal(got, want) {
		t.Fatalf("status after a late connection = %+v, want %+v", got, want)
	}
}

func TestCopilotSandboxProbeIgnoresMCPEventsFromTheEarlierSession(t *testing.T) {
	var answer policyAnswer
	answer.take("current", testMCPStatusEvent(t, "previous", "alpha", "failed"))
	if answer.unexpected != nil {
		t.Fatalf("a background MCP notification interrupted the sandbox probe: %v", answer.unexpected)
	}
}

// startupPeer speaks enough ACP to observe when the sandbox probe goes out.
// The probe returns a sentinel so these tests need neither the real CLI nor
// a sandbox or socket. The production handshake sends every message itself.
type startupPeer struct {
	options   openOptions
	inputs    policyInputs
	sessionID string
	events    chan message
	opened    chan struct{}
	prompted  chan struct{}
}

const observedPolicyProbe = "fixture observed the first prompt"

func mcpStartupSession(t *testing.T, resume bool) (*Session, *startupPeer) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close(); _ = writer.Close() })
	peer := &startupPeer{
		inputs:    policyInputs{checkout: t.TempDir(), home: t.TempDir(), release: Pin},
		sessionID: "current-session", events: make(chan message, 16),
		opened: make(chan struct{}), prompted: make(chan struct{}),
	}
	if resume {
		peer.options.resume = peer.sessionID
	}
	s := &Session{
		checkout: peer.inputs.checkout,
		imported: importedMCP{
			names:   []string{"alpha", "beta", "login"},
			skipped: []worker.MCPServerStatus{{Name: "skipped", State: "needs-auth"}},
		},
		conn: &connection{input: writer, messages: peer.events},
	}
	go func() {
		decoder := json.NewDecoder(reader)
		for {
			var request message
			if decoder.Decode(&request) != nil {
				return
			}
			answer := message{ID: request.ID}
			switch request.Method {
			case "initialize":
				answer.Result = json.RawMessage(`{"protocolVersion":1,"agentInfo":{"version":"` + Pin + `"}}`)
			case "session/new", "session/load":
				answer.Result, _ = json.Marshal(object{"sessionId": peer.sessionID})
				peer.events <- answer
				close(peer.opened)
				continue
			case "session/prompt":
				close(peer.prompted)
				answer.Error = &rpcError{Code: -32000, Message: observedPolicyProbe}
			}
			peer.events <- answer
		}
	}()
	return s, peer
}

func (p *startupPeer) initialize(ctx context.Context, s *Session) error {
	return s.initialize(ctx, p.options, p.inputs)
}

func (p *startupPeer) waitFor(t *testing.T, ctx context.Context, event <-chan struct{}) {
	t.Helper()
	select {
	case <-event:
	case <-ctx.Done():
		t.Fatal("the fake ACP exchange did not reach the expected message")
	}
}

func (p *startupPeer) checkFinished(t *testing.T, ctx context.Context, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		var refused *rpcError
		if !errors.As(err, &refused) || refused.Message != observedPolicyProbe {
			t.Fatalf("handshake should reach the first prompt, got %v", err)
		}
	case <-ctx.Done():
		t.Fatal("the fake ACP exchange did not finish")
	}
}
