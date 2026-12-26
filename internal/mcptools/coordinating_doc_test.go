package mcptools

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestCoordinatingDocumentNamesEveryMCPTool compares the tool column of the
// guide's interface overview with the registered tools.
func TestCoordinatingDocumentNamesEveryMCPTool(t *testing.T) {
	doc, err := os.ReadFile("../../docs/coordinating-agent.md")
	if err != nil {
		t.Fatal(err)
	}
	if differences := toolInventoryDifferences(string(doc), mcpToolNames(t)); len(differences) > 0 {
		t.Fatal(strings.Join(differences, ", "))
	}
}

func TestToolInventoryIgnoresCodeOutsideTheToolColumn(t *testing.T) {
	doc := strings.Join([]string{
		"# Guide",
		"",
		"Prose may name `access_report` and `submission_id`.",
		"",
		"## Interfaces",
		"",
		"Send `finished_revision` as a field.",
		"",
		"| CLI | MCP tools | Purpose |",
		"| --- | --- | --- |",
		"| `start` | `start_worker`, `preview_worker_start` | Returns `access_report` and `submission_id`. |",
		"| `demo` | – | Open the offline TUI. |",
		"| `wait` | `wait_for_reply` | Example: `a | b` with `finished_revision`. |",
		"",
		"The answer's `wip_commit` names the commit.",
		"",
		"```json",
		`{"submission_id": "1", "wip_commit": "abc"}`,
		"```",
		"",
		"## Later",
		"",
		"Read `access_report`.",
	}, "\n")
	actual := map[string]bool{"start_worker": true, "preview_worker_start": true, "wait_for_reply": true}
	if differences := toolInventoryDifferences(doc, actual); len(differences) > 0 {
		t.Fatal(strings.Join(differences, ", "))
	}
}

func TestToolInventoryReportsDifferencesByName(t *testing.T) {
	const (
		heading = "## Interfaces\n\n"
		header  = "| CLI | MCP tools | Purpose |\n| --- | --- | --- |\n"
	)
	actual := map[string]bool{"start_worker": true, "wait_for_reply": true}
	for _, test := range []struct {
		name, doc string
		want      []string
	}{
		{
			name: "a mention in prose or purpose does not replace the entry",
			doc:  heading + header + "| `start` | `start_worker` | Then call `wait_for_reply`. |\n\nUse `wait_for_reply`.\n",
			want: []string{"undocumented: wait_for_reply"},
		},
		{
			name: "misspelled tool",
			doc:  heading + header + "| `start` | `start_worker`, `wait_for_replay` | Start. |\n",
			want: []string{"undocumented: wait_for_reply", "unknown: wait_for_replay"},
		},
		{
			name: "tool that does not exist",
			doc:  heading + header + "| `start` | `start_worker`, `wait_for_reply`, `stop` | Start. |\n",
			want: []string{"unknown: stop"},
		},
		{
			name: "entry without code formatting",
			doc:  heading + header + "| `start` | `start_worker`, wait_for_reply | Start. |\n",
			want: []string{`not a code-formatted tool name: "wait_for_reply"`, "undocumented: wait_for_reply"},
		},
		{
			name: "table outside the interface overview",
			doc:  heading + "## Other\n\n" + header + "| `start` | `start_worker`, `wait_for_reply` | Start. |\n",
			want: []string{"no tool table in the interface overview"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := toolInventoryDifferences(test.doc, actual); !slices.Equal(got, test.want) {
				t.Errorf("differences = %q, want %q", got, test.want)
			}
		})
	}
}

func TestToolInventoryIgnoresFencedExamples(t *testing.T) {
	const table = "| CLI | MCP tools | Purpose |\n| --- | --- | --- |\n"
	const entry = "| `wait` | `wait_for_reply` | Wait. |\n"
	names := map[string]bool{"wait_for_reply": true}
	for _, fence := range []string{"```", "~~~~"} {
		doc := "## Interfaces\n" + fence + "markdown\n" + table + entry + fence + "\n\n" + table
		if diff := toolInventoryDifferences(doc, names); !slices.Equal(diff, []string{"undocumented: wait_for_reply"}) {
			t.Fatalf("example supplied a missing tool: %v", diff)
		}
		if diff := toolInventoryDifferences(strings.Replace(doc, "wait_for_reply", "access_report", 1)+entry, names); len(diff) != 0 {
			t.Fatalf("example added a field to the inventory: %v", diff)
		}
	}
}

// A fenced example can contain both an interface heading and a tool table.
func guideProse(doc string) string {
	var result strings.Builder
	var fence string
	for line := range strings.SplitSeq(doc, "\n") {
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) && strings.Trim(trimmed, fence[:1]) == "" {
				fence = ""
			}
		} else if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:len(trimmed)-len(strings.TrimLeft(trimmed, trimmed[:1]))]
		} else {
			result.WriteString(line)
		}
		result.WriteByte('\n')
	}
	return result.String()
}

// toolInventoryDifferences compares the MCP tools column of the table under
// "## Interfaces", the binding tool list of the guide, with the actual tools. A
// cell holds comma-separated code spans, or a dash for a command without an MCP
// tool. Code elsewhere in the guide is not an inventory entry.
func toolInventoryDifferences(doc string, actual map[string]bool) []string {
	_, section, _ := strings.Cut("\n"+guideProse(doc), "\n## Interfaces\n")
	section, _, _ = strings.Cut(section, "\n## ")
	_, rows, found := strings.Cut(section, "\n| CLI | MCP tools | Purpose |\n| --- | --- | --- |\n")
	if !found {
		return []string{"no tool table in the interface overview"}
	}
	var differences []string
	documented := map[string]bool{}
	codeName := regexp.MustCompile("^`([^`]+)`$")
	for _, row := range strings.Split(rows, "\n") {
		if !strings.HasPrefix(row, "|") {
			break
		}
		// The purpose may contain pipes, so it stays in the last part.
		cells := strings.SplitN(row, "|", 4)
		if len(cells) < 4 {
			differences = append(differences, fmt.Sprintf("incomplete tool table row: %q", row))
			continue
		}
		tools := strings.TrimSpace(cells[2])
		if tools == "–" {
			continue
		}
		for _, entry := range strings.Split(tools, ",") {
			entry = strings.TrimSpace(entry)
			match := codeName.FindStringSubmatch(entry)
			if match == nil {
				differences = append(differences, fmt.Sprintf("not a code-formatted tool name: %q", entry))
				continue
			}
			documented[match[1]] = true
		}
	}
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
	return differences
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
