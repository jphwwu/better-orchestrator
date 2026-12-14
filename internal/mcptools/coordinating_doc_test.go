package mcptools

import (
	"context"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

func TestCoordinatingDocumentNamesEveryMCPTool(t *testing.T) {
	doc, err := os.ReadFile("../../docs/coordinating-agent.md")
	if err != nil {
		t.Fatal(err)
	}
	documented := map[string]bool{}
	for _, match := range regexp.MustCompile("`([a-z]+(?:_[a-z]+)+)`").FindAllStringSubmatch(string(doc), -1) {
		documented[match[1]] = true
	}
	actual := mcpToolNames(t)
	var differences []string
	for name := range actual {
		if !documented[name] {
			differences = append(differences, "undocumented: "+name)
		}
	}
	for name := range documented {
		if !actual[name] {
			differences = append(differences, "unknown: "+name)
		}
	}
	sort.Strings(differences)
	if len(differences) > 0 {
		t.Fatal(strings.Join(differences, ", "))
	}
}

// TestReferenceToolListNamesEveryMCPTool checks the sentence of the reference
// that lists the MCP tools.
func TestReferenceToolListNamesEveryMCPTool(t *testing.T) {
	doc, err := os.ReadFile("../../docs/reference.md")
	if err != nil {
		t.Fatal(err)
	}
	list := regexp.MustCompile("The MCP tools include ([^.]*)\\.").FindStringSubmatch(string(doc))
	if list == nil {
		t.Fatal("reference.md has no sentence that lists the MCP tools")
	}
	listed := map[string]bool{}
	for _, match := range regexp.MustCompile("`([a-z_]+)`").FindAllStringSubmatch(list[1], -1) {
		listed[match[1]] = true
	}
	var differences []string
	for name := range mcpToolNames(t) {
		if !listed[name] {
			differences = append(differences, "missing: "+name)
		}
	}
	sort.Strings(differences)
	if len(differences) > 0 {
		t.Fatal(strings.Join(differences, ", "))
	}
}

func TestWorkerProfileToolTableIncludesFollowUpAndReview(t *testing.T) {
	doc, err := os.ReadFile("../../docs/worker-profiles.md")
	if err != nil {
		t.Fatal(err)
	}
	_, afterHeader, found := strings.Cut(string(doc), "| Tool | Arguments |\n")
	if !found {
		t.Fatal("no worker profile tool table")
	}
	table, _, _ := strings.Cut(afterHeader, "\n\n")
	for _, tool := range []string{"submit_request", "review_request"} {
		if !strings.Contains(table, "| \x60"+tool+"\x60 |") {
			t.Errorf("%s is outside the profile tool table", tool)
		}
	}
}

// mcpToolNames lists the tools an in-process MCP server offers.
func mcpToolNames(t *testing.T) map[string]bool {
	t.Helper()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := newServer(InProcess{}, func(context.Context) SessionInfo { return SessionInfo{} }, nil).Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "documentation-test", Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	names := map[string]bool{}
	for tool, err := range client.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		names[tool.Name] = true
	}
	return names
}

func TestCopilotSandboxDecisionDocumentsImportedMCPServers(t *testing.T) {
	doc, err := os.ReadFile("../../docs/adr/0015-copilot-cli-sandbox.md")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(doc), "No other MCP server starts.") || !strings.Contains(string(doc), "imported MCP servers") {
		t.Fatal("the sandbox decision still treats the Git tool as the only possible MCP server")
	}
}
