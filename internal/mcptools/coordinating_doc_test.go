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
	actual := map[string]bool{}
	for tool, err := range client.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		actual[tool.Name] = true
	}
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
