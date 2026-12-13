package mcptools

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Claude Code shows the model 4,096 characters of a server's instructions, and
// OpenAI asks that the first 512 characters stand on their own. The budget
// stays below both, so the text does not grow into a second guide.
const (
	instructionsBudget      = 2048
	instructionsIntroBudget = 512
)

func TestServerSendsInstructionsToTheCoordinatingAgent(t *testing.T) {
	text := sentInstructions(t)

	if length := utf8.RuneCountInString(text); length == 0 || length > instructionsBudget {
		t.Errorf("instructions have %d characters, want 1 to %d", length, instructionsBudget)
	}
	intro, _, _ := strings.Cut(text, "\n\n")
	if length := utf8.RuneCountInString(intro); length > instructionsIntroBudget {
		t.Errorf("the first paragraph has %d characters, want at most %d", length, instructionsIntroBudget)
	}
	for _, essential := range []string{"`start_worker`", "`wait_for_reply`", "`request_changes`", "never push", "Only the user decides approvals"} {
		if !strings.Contains(intro, essential) {
			t.Errorf("the first paragraph does not mention %q", essential)
		}
	}
}

func TestInstructionsNameOnlyOfferedMCPTools(t *testing.T) {
	offered := mcpToolNames(t)
	named := regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(sentInstructions(t), -1)
	if len(named) == 0 {
		t.Fatal("the instructions name no tool")
	}
	for _, match := range named {
		if !offered[match[1]] {
			t.Errorf("the instructions name the unknown tool %q", match[1])
		}
	}
}

// sentInstructions reads the instructions from the initialize result.
func sentInstructions(t *testing.T) string {
	t.Helper()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := newServer(InProcess{}, func(context.Context) SessionInfo { return SessionInfo{} }, nil).Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "instructions-test", Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	return client.InitializeResult().Instructions
}
