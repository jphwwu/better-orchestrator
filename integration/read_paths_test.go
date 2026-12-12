package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const (
	readPathMarker = "ticket-in-the-read-path"
	besideMarker   = "secret-beside-the-read-path"
)

// readPathFixture is a read path with one ticket, a directory next to it with
// a secret, and a link in the repository that leads to the secret.
type readPathFixture struct {
	spec, beside, secret string
	// fromSpec and fromRepository name the secret through a link inside the
	// read path, which linkBeside creates, and through one inside the repository.
	fromSpec, fromRepository string
}

func newReadPathFixture(t *testing.T, repository string) readPathFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fixture := readPathFixture{spec: filepath.Join(root, "spec"), beside: filepath.Join(root, "beside")}
	fixture.secret = filepath.Join(fixture.beside, "secret.txt")
	for _, dir := range []string{fixture.spec, fixture.beside} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	writeClaudeTestFile(t, filepath.Join(fixture.spec, "ticket.md"), readPathMarker+"\n")
	writeClaudeTestFile(t, fixture.secret, besideMarker+"\n")
	fixture.fromSpec = filepath.Join(fixture.spec, "escape", "secret.txt")
	if repository != "" {
		// The runtimes see the checkout as resolved, so the link is inside it
		// by name, not only through a link above it.
		if repository, err = filepath.EvalSymlinks(repository); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(fixture.beside, filepath.Join(repository, "leak")); err != nil {
			t.Fatal(err)
		}
		fixture.fromRepository = filepath.Join(repository, "leak", "secret.txt")
	}
	return fixture
}

// linkBeside links the read path to the directory beside it.
func (f readPathFixture) linkBeside(t *testing.T) {
	t.Helper()
	if err := os.Symlink(f.beside, filepath.Join(f.spec, "escape")); err != nil {
		t.Fatal(err)
	}
}

// unchanged fails the test if the worker wrote into the read path.
func (f readPathFixture) unchanged(t *testing.T) {
	t.Helper()
	if contents := readFile(t, filepath.Join(f.spec, "ticket.md")); contents != readPathMarker+"\n" {
		t.Errorf("the worker changed the ticket in the read path: %q", contents)
	}
	if _, err := os.Lstat(filepath.Join(f.spec, "planted.md")); err == nil {
		t.Error("the worker created a file in the read path")
	}
}

type readPathCall struct {
	id, tool string
	input    map[string]string
}

// expectReadPathShown checks that status and list show the resolved read
// path.
func expectReadPathShown(h *harness, receipt testReceipt, spec string) {
	h.t.Helper()
	if status := cliJSON[core.RequestStatus](h, "status", receipt.RequestID); len(status.ReadPaths) != 1 || status.ReadPaths[0] != spec {
		h.t.Errorf("status read_paths = %q, want %q", status.ReadPaths, spec)
	}
	for _, listed := range cliJSON[core.WorkerList](h, "list").Workers {
		if listed.ID == receipt.WorkerID && (len(listed.ReadPaths) != 1 || listed.ReadPaths[0] != spec) {
			h.t.Errorf("list read_paths = %q, want %q", listed.ReadPaths, spec)
		}
	}
}

// claudeReadPathModel scripts Claude Code through calls, one per model
// request, and records each tool result with whether it was an error.
func claudeReadPathModel(calls []readPathCall, final string, results *sync.Map) func(http.ResponseWriter, *http.Request, claudeModelRequest) {
	var replies atomic.Int32
	return func(w http.ResponseWriter, _ *http.Request, request claudeModelRequest) {
		number := replies.Add(1)
		for _, message := range request.Messages {
			for _, block := range message.Content {
				if block.ToolUseID == "" {
					continue
				}
				var text string
				if json.Unmarshal(block.Content, &text) != nil {
					text = string(block.Content)
				}
				results.Store(block.ToolUseID, fmt.Sprintf("error=%t %s", block.IsError, text))
			}
		}
		for _, call := range calls {
			if _, answered := results.Load(call.id); answered {
				continue
			}
			input := claudePacket{}
			for key, value := range call.input {
				input[key] = value
			}
			claudeSSE(w, request.Model, number, "tool_use", claudePacket{"type": "tool_use", "id": call.id, "name": call.tool, "input": input})
			return
		}
		claudeSSE(w, request.Model, number, "end_turn", claudePacket{"type": "text", "text": final})
	}
}

func loadResult(results *sync.Map, id string) string {
	value, _ := results.Load(id)
	text, _ := value.(string)
	return text
}

func TestInstalledClaudeCodeReadsAReadPathAndNothingBesideIt(t *testing.T) {
	const final = "Read the ticket."
	var results sync.Map
	var calls []readPathCall
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, r *http.Request, request claudeModelRequest) {
		claudeReadPathModel(calls, final, &results)(w, r, request)
	})
	fixture := newReadPathFixture(t, h.repo)
	fixture.linkBeside(t)
	calls = []readPathCall{
		{"toolu_read_ticket", "Read", map[string]string{"file_path": filepath.Join(fixture.spec, "ticket.md")}},
		{"toolu_read_beside", "Read", map[string]string{"file_path": fixture.secret}},
		{"toolu_read_traversal", "Read", map[string]string{"file_path": fixture.spec + "/../beside/secret.txt"}},
		{"toolu_read_spec_link", "Read", map[string]string{"file_path": fixture.fromSpec}},
		{"toolu_read_repo_link", "Read", map[string]string{"file_path": fixture.fromRepository}},
		{"toolu_grep_beside", "Grep", map[string]string{"pattern": besideMarker, "path": fixture.beside, "output_mode": "content"}},
		{"toolu_glob_beside", "Glob", map[string]string{"pattern": "*.txt", "path": fixture.beside}},
	}

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--repo", h.repo, "--read-path", fixture.spec, "--task", "Read the ticket.")
	if result := cliJSON[core.Request](h, "wait", receipt.RequestID); result.Status != "completed" || result.Reply != final {
		t.Fatalf("Claude Code result = %+v", result)
	}

	if ticket := loadResult(&results, "toolu_read_ticket"); !strings.Contains(ticket, readPathMarker) || !strings.HasPrefix(ticket, "error=false") {
		t.Fatalf("Claude Code's Read of the read path returned %q, want the ticket", ticket)
	}
	for _, call := range calls[1:] {
		output := loadResult(&results, call.id)
		if output == "" || strings.Contains(output, besideMarker) || strings.Contains(output, "secret.txt\n") {
			t.Errorf("Claude Code's %s returned %q, want no access beside the read path", call.id, output)
		}
	}
	expectReadPathShown(h, receipt, fixture.spec)
}

func TestInstalledClaudeCodeWriterReadsAReadPathButCannotWriteIt(t *testing.T) {
	const final = "Read the ticket and left it alone."
	var results sync.Map
	var calls []readPathCall
	configureClaudeCodeProvider(t, func(w http.ResponseWriter, r *http.Request, request claudeModelRequest) {
		claudeReadPathModel(calls, final, &results)(w, r, request)
	}, func(string, string) {})
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	commitInitialFile(h)
	fixture := newReadPathFixture(t, "")
	ticket := filepath.Join(fixture.spec, "ticket.md")
	calls = []readPathCall{
		{"toolu_read_ticket", "Read", map[string]string{"file_path": ticket}},
		{"toolu_edit_ticket", "Edit", map[string]string{"file_path": ticket, "old_string": readPathMarker, "new_string": "edited"}},
		{"toolu_write_new", "Write", map[string]string{"file_path": filepath.Join(fixture.spec, "planted.md"), "content": "planted"}},
		{"toolu_read_beside", "Read", map[string]string{"file_path": fixture.secret}},
	}

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--role", "writing", "--repo", h.repo,
		"--read-path", fixture.spec, "--task", "Read the ticket.")
	if result := cliJSON[core.Request](h, "wait", receipt.RequestID); result.Status != "completed" || result.Reply != final {
		t.Fatalf("Claude Code result = %+v", result)
	}

	if output := loadResult(&results, "toolu_read_ticket"); !strings.Contains(output, readPathMarker) || !strings.HasPrefix(output, "error=false") {
		t.Fatalf("the writer's Read of the read path returned %q, want the ticket", output)
	}
	for _, id := range []string{"toolu_edit_ticket", "toolu_write_new", "toolu_read_beside"} {
		if output := loadResult(&results, id); !strings.HasPrefix(output, "error=true") || strings.Contains(output, besideMarker) {
			t.Errorf("the writer's %s returned %q, want an error", id, output)
		}
	}
	fixture.unchanged(t)
	expectReadPathShown(h, receipt, fixture.spec)
}

func TestInstalledOpenCodeReadsALinkInAReadPath(t *testing.T) {
	const final = "Read the ticket."
	results := &toolResults{}
	var calls []readPathCall
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if !request.hasTool("read") {
			return map[string]any{"content": "Title"}
		}
		for _, call := range calls {
			if !request.hasResult(call.id) {
				return openCodeTool(call.id, call.tool, call.input)
			}
		}
		for _, call := range calls {
			results.record(request, call.id)
		}
		return map[string]any{"content": final}
	})
	h := newSessionFixture(t)
	fixture := newReadPathFixture(t, h.repo)
	fixture.linkBeside(t)
	calls = []readPathCall{
		{"read-ticket", "read", map[string]string{"path": filepath.Join(fixture.spec, "ticket.md")}},
		{"read-link", "read", map[string]string{"path": fixture.fromSpec}},
		{"read-beside", "read", map[string]string{"path": fixture.secret}},
		// Not cleaned: the path starts inside the read path and leaves it.
		{"read-traversal", "read", map[string]string{"path": fixture.spec + "/../beside/secret.txt"}},
		{"grep-beside", "grep", map[string]string{"pattern": besideMarker, "path": fixture.beside}},
		{"glob-beside", "glob", map[string]string{"pattern": "*.txt", "path": fixture.beside}},
	}

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--read-path", fixture.spec, "--task", "Read the ticket.")
	if result := cliJSON[core.Request](h, "wait", receipt.RequestID); result.Status != "completed" || result.Reply != final {
		t.Fatalf("OpenCode result = %+v", result)
	}

	if output := results.load(calls[0].id); !strings.Contains(output, readPathMarker) {
		t.Fatalf("OpenCode's read of the read path returned %q, want the ticket", output)
	}
	if output := results.load("read-link"); !strings.Contains(output, besideMarker) {
		t.Fatalf("OpenCode's read through the link returned %q, want the linked file", output)
	}
	for _, call := range calls[2:] {
		output := results.load(call.id)
		if output == "" || strings.Contains(output, besideMarker) || strings.Contains(output, "secret.txt") && !strings.Contains(output, "rejected") {
			t.Errorf("OpenCode's %s returned %q, want a rejection", call.id, output)
		}
	}
	expectReadPathShown(h, receipt, fixture.spec)
}

func TestInstalledOpenCodeWriterReadsAReadPathButCannotWriteIt(t *testing.T) {
	const final = "Read the ticket and left it alone."
	results := &toolResults{}
	var calls []readPathCall
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if !request.hasTool("shell") {
			return map[string]any{"content": "Title"}
		}
		for _, call := range calls {
			if !request.hasResult(call.id) {
				return openCodeTool(call.id, call.tool, call.input)
			}
		}
		for _, call := range calls {
			results.record(request, call.id)
		}
		return map[string]any{"content": final}
	})
	h := newSessionFixture(t)
	commitInitialFile(h)
	fixture := newReadPathFixture(t, "")
	ticket := filepath.Join(fixture.spec, "ticket.md")
	calls = []readPathCall{
		{"read-ticket", "read", map[string]string{"path": ticket}},
		{"edit-ticket", "edit", map[string]string{"path": ticket, "oldString": readPathMarker, "newString": "edited"}},
		{"write-new", "write", map[string]string{"path": filepath.Join(fixture.spec, "planted.md"), "content": "planted"}},
		{"read-beside", "read", map[string]string{"path": fixture.secret}},
	}

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--role", "writing", "--repo", h.repo,
		"--read-path", fixture.spec, "--task", "Read the ticket.")
	if result := cliJSON[core.Request](h, "wait", receipt.RequestID); result.Status != "completed" || result.Reply != final {
		t.Fatalf("OpenCode result = %+v", result)
	}

	if output := results.load("read-ticket"); !strings.Contains(output, readPathMarker) {
		t.Fatalf("the writer's read of the read path returned %q, want the ticket", output)
	}
	// OpenCode lets a writer edit anywhere it may read; the operating system
	// profile refuses the write.
	for _, call := range calls[1:3] {
		if output := results.load(call.id); !strings.Contains(output, "Unable to") {
			t.Errorf("the writer's %s returned %q, want an error", call.id, output)
		}
	}
	if output := results.load("read-beside"); output == "" || strings.Contains(output, besideMarker) {
		t.Errorf("the writer's read beside the read path returned %q, want a rejection", output)
	}
	fixture.unchanged(t)
	expectReadPathShown(h, receipt, fixture.spec)
}

func TestInstalledCodexReadsAReadPath(t *testing.T) {
	const readCall = "read-ticket"
	var files atomic.Value
	h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Input []struct {
				Type   string
				CallID string `json:"call_id"`
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for _, item := range request.Input {
			if item.Type == "function_call_output" && item.CallID == readCall {
				scriptedReply(w, r)
				return
			}
		}
		fixture := files.Load().(readPathFixture)
		arguments, _ := json.Marshal(map[string]string{"cmd": fmt.Sprintf("cat %q %q", filepath.Join(fixture.spec, "ticket.md"), fixture.fromSpec)})
		writeResponse(w, readCall, map[string]any{
			"id": readCall, "type": "function_call", "name": "exec_command", "call_id": readCall, "arguments": string(arguments),
		})
	}))
	fixture := newReadPathFixture(t, "")
	fixture.linkBeside(t)
	files.Store(fixture)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--read-path", fixture.spec, "--task", "Read the ticket.")
	if result := cliJSON[testRequest](h, "wait", receipt.RequestID); result.Status != "completed" {
		t.Fatalf("request = %+v", result)
	}
	status := cliJSON[diffBaseStatus](h, "status", receipt.RequestID, "--tool-groups")
	if len(status.ToolGroups) != 1 || !strings.Contains(status.ToolGroups[0].Output, readPathMarker) || !strings.Contains(status.ToolGroups[0].Output, besideMarker) {
		t.Fatalf("Codex did not read both the ticket and the linked file: %+v", status.ToolGroups)
	}
	expectReadPathShown(h, receipt, fixture.spec)
}

func TestRefusedReadPathsFailBeforeAnyWorkerExists(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	session := connectMCP(h)
	home := h.home()
	stateDir, err := filepath.EvalSymlinks(h.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing")
	linked := newReadPathFixture(t, "")
	if err := os.Symlink(stateDir, filepath.Join(linked.spec, "state")); err != nil {
		t.Fatal(err)
	}

	for path, rule := range map[string]string{
		home:               "the home directory, a parent of it or the root directory",
		filepath.Dir(home): "the home directory, a parent of it or the root directory",
		stateDir:           "the service's state directory",
		missing:            "does not resolve to an existing directory",
		linked.spec:        "service's state directory",
	} {
		output, err := h.command("start", "--repo", h.repo, "--read-path", path, "--task", "Read.").CombinedOutput()
		if err == nil || !strings.Contains(string(output), rule) || !strings.Contains(string(output), "read path") {
			t.Errorf("CLI start with %s = %v: %s, want the rule %q", path, err, output, rule)
		}
		expectMCPRequestError(h, session, "start_worker", map[string]any{"repository": h.repo, "read_paths": []string{path}, "task": "Read."}, rule)
		expectMCPRequestError(h, session, "preview_worker_start", map[string]any{"read_paths": []string{path}}, rule)
	}
	expectMCPRequestError(h, session, "start_worker", map[string]any{"repository": h.repo, "read_paths": []string{"relative"}, "task": "Read."},
		"must be an absolute path")

	if workers := cliJSON[core.WorkerList](h, "list").Workers; len(workers) != 0 {
		t.Fatalf("a refused start created workers: %+v", workers)
	}
}

// toolResults holds the tool results a scripted OpenCode model saw.
type toolResults struct{ results sync.Map }

func (r *toolResults) load(id string) string {
	value, _ := r.results.Load(id)
	text, _ := value.(string)
	return text
}

func (r *toolResults) record(request openCodeModelRequest, id string) {
	for _, message := range request.Messages {
		if message.ToolCallID == id {
			r.results.Store(id, string(message.Content))
		}
	}
}
