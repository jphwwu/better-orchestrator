package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
)

// Run a scripted App Server only in the process the harness invokes with
// "app-server". It sends callbacks that a model cannot deterministically
// produce, including a managed network request covering several operations.
func TestMain(m *testing.M) {
	// The fake Copilot CLI of the Copilot runtime tests; it acts only when a
	// test asked for it (copilottest.EnableVariable).
	copilottest.RunIfRequested()
	if len(os.Args) > 1 && os.Args[1] == "--github-read-fixture" {
		if err := githubClaudeFixture(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 2 && os.Args[1] == "--standalone" {
		if err := serveOpenCodeMetadataFixture(os.Args[2]); err != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && (os.Args[1] == "acp" || os.Args[1] == "--version") {
		if err := serveOpenCodeFixture(os.Args[1]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 2 && os.Args[1] == "login" && os.Args[2] == "status" {
		// `doctor` asks the runtime binary, which is this test binary, for its sign-in.
		fmt.Println("Logged in using the integration fixture")
		return
	}
	if os.Getenv("BETTER_ORCHESTRATOR_STATE_DIR") != "" && !strings.HasPrefix(strings.Join(os.Args[1:], " "), "-test.") && (len(os.Args) < 2 || os.Args[1] != "app-server") {
		// A fixture runtime must never start the suite again: that nested run
		// leaves its own services behind.
		fmt.Fprintln(os.Stderr, "integration fixture: unexpected arguments", os.Args[1:])
		os.Exit(1)
	}
	if len(os.Args) > 1 && os.Args[1] == "app-server" {
		serve := serveApprovalFixture
		if os.Getenv("BETTER_ORCHESTRATOR_TEST_SESSION_FIXTURE") == "1" {
			serve = serveSessionFixture
		}
		if err := serve(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	copilottest.DisableRealCLI()
	os.Exit(runIntegrationTests(m))
}

// Each fixture owns its state directory and repository. All fixtures in this
// suite exercise the same CLI build, outside their individual deadlines.
var suiteBinary string

func runIntegrationTests(m *testing.M) int {
	// Each conversation fixture supplies its own identity, even when the suite
	// is launched from a real Codex thread or Claude session.
	os.Unsetenv("CODEX_THREAD_ID")
	os.Unsetenv("CLAUDE_CODE_SESSION_ID")
	// Every fixture's service has its own preferences, so without this each
	// attention event would reach the user's desktop as a real notification.
	os.Setenv("BETTER_ORCHESTRATOR_NO_ALERTS", "1")
	// The fixture runtimes answer no sign-in question, and a real check would
	// run the user's own programs. One test turns the check back on.
	os.Setenv("BETTER_ORCHESTRATOR_NO_SIGNIN_CHECK", "1")
	// The Keychain entries and the OpenCode Go and OpenRouter accounts are
	// the user's; no fixture reads them.
	os.Setenv("BETTER_ORCHESTRATOR_NO_PROVIDER_QUOTAS", "1")

	root, err := os.MkdirTemp("", "bo-test-cli-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(root)

	suiteBinary = filepath.Join(root, "better-orchestrator")
	build := exec.Command("go", "build", "-trimpath", "-o", suiteBinary, "./cmd/better-orchestrator")
	build.Dir = ".."
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "build the integration CLI:", err)
		return 1
	}
	return m.Run()
}

func serveApprovalFixture() error {
	dec, enc := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	type packet map[string]any
	var request packet
	receive := func() (packet, error) {
		var p packet
		err := dec.Decode(&p)
		return p, err
	}

	for {
		var err error
		request, err = receive()
		if err != nil {
			return err
		}
		result := packet{}
		switch request["method"] {
		case "initialize":
		case "initialized":
			continue
		case "config/read":
			result["config"] = packet{}
		case "thread/start":
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			result = packet{
				"thread": packet{"id": "thread"}, "cwd": cwd,
				"sandbox":        packet{"type": "workspaceWrite", "excludeTmpdirEnvVar": true, "excludeSlashTmp": true, "writableRoots": []string{cwd}},
				"approvalPolicy": "on-request", "approvalsReviewer": "user",
			}
		case "account/rateLimits/read":
			result = packet{"rateLimits": packet{}}
		case "turn/start":
			result = packet{"turn": packet{"id": "turn"}}
		default:
			return fmt.Errorf("unexpected request %v", request["method"])
		}
		if err := enc.Encode(packet{"id": request["id"], "result": result}); err != nil {
			return err
		}
		if request["method"] == "turn/start" {
			break
		}
	}

	emit := func(method string, params packet) error {
		params["threadId"] = "thread"
		params["turnId"] = "turn"
		return enc.Encode(packet{"method": method, "params": params})
	}
	if err := emit("turn/started", packet{"turn": packet{"id": "turn"}}); err != nil {
		return err
	}
	changes := []packet{{"kind": packet{"type": "update"}, "path": "example.txt", "diff": "-old\n+new"}}
	if err := emit("item/started", packet{"item": packet{"id": "edit", "type": "fileChange", "changes": changes}}); err != nil {
		return err
	}

	command := "item/commandExecution/requestApproval"
	patch := "item/fileChange/requestApproval"
	parentFixture := os.Getenv("BETTER_ORCHESTRATOR_TEST_APPROVAL_PARENT")
	sharedParent := parentFixture != ""
	type approvalCase struct {
		method   string
		params   packet
		response string
	}
	cases := []approvalCase{
		{"item/permissions/requestApproval", packet{"permissions": packet{"network": packet{"enabled": true}}}, `{"permissions":{}}`},
		{command, packet{"command": "echo hi", "cwd": "/", "networkApprovalContext": packet{"host": "example.invalid", "protocol": "https", "port": 443}}, `{"decision":"decline"}`},
		{command, packet{"command": "echo hi", "cwd": "/", "availableDecisions": []string{"acceptForSession", "cancel"}}, `{"decision":"decline"}`},
		{patch, packet{"grantRoot": "/"}, `{"decision":"decline"}`},
		{patch, packet{"itemId": "missing-changes"}, `{"decision":"decline"}`},
		{patch, packet{"reason": "Update fixture"}, `{"decision":"accept"}`},
	}

	if sharedParent {
		cases = []approvalCase{
			{command, packet{"itemId": "shared-command", "command": "echo allowed", "cwd": "/", "reason": "First operation"}, `{"decision":"accept"}`},
			{command, packet{"itemId": "shared-command", "command": "echo denied", "cwd": "/", "reason": "Second operation"}, `{"decision":"decline"}`},
		}
		switch parentFixture {
		case "single subcommand":
			cases = cases[:1]
			cases[0].params["approvalId"] = "subcommand-callback"
		case "single command with empty approval ID":
			cases = cases[:1]
			cases[0].params["approvalId"] = ""
		case "single command":
			cases = cases[:1]
		}
		if err := emit("item/started", packet{"item": packet{"id": "shared-command", "type": "commandExecution", "command": "combined command"}}); err != nil {
			return err
		}
		if err := enc.Encode(packet{"method": "turn/started", "params": packet{"threadId": "thread", "turn": packet{"id": "prior-turn"}}}); err != nil {
			return err
		}
	}

	for index, test := range cases {
		params := test.params
		params["threadId"] = "thread"
		params["turnId"] = "turn"
		if _, ok := params["itemId"]; !ok {
			params["itemId"] = "edit"
		}
		var id any = fmt.Sprintf("callback-%d", index)
		if sharedParent && index == 0 {
			id = float64(17)
		}
		if err := enc.Encode(packet{"method": test.method, "params": params, "id": id}); err != nil {
			return err
		}
		response, err := receive()
		if err != nil {
			return err
		}
		body, _ := json.Marshal(response["result"])
		if response["id"] != id || string(body) != test.response {
			return fmt.Errorf("approval fixture %v: got %s, expected %s", id, body, test.response)
		}
	}

	if sharedParent {
		if err := emit("item/completed", packet{"item": packet{"id": "shared-command", "type": "commandExecution", "status": "completed", "exitCode": 0}}); err != nil {
			return err
		}
	} else if err := emit("item/completed", packet{"item": packet{"id": "edit", "type": "fileChange", "status": "failed"}}); err != nil {
		return err
	}
	if err := emit("item/completed", packet{"item": packet{"type": "agentMessage", "text": "Scope verified"}}); err != nil {
		return err
	}
	return emit("turn/completed", packet{"turn": packet{"id": "turn", "status": "completed"}})
}

func TestApprovalLimitsAndFileChangeReview(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", binary)

	h := newHarness(t, http.NotFoundHandler())
	commitInitialFile(h)
	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--ask-approvals", "--task", "Review approval scope.")

	terminal := openTerminal(h)
	terminal.expect(h.context, t, "F4 review")
	terminal.typeKeys(t, "\x1bOS")
	for _, detail := range []string{"file change", "example.txt", "-old", "+new", "Update fixture"} {
		terminal.expect(h.context, t, detail)
	}

	status := cliJSON[struct{ Approvals []observedApproval }](h, "status", receipt.RequestID)
	if len(status.Approvals) != 1 {
		t.Fatalf("unexpected approval prompts: %+v", status)
	}

	id := status.Approvals[0].ID
	for _, attempt := range []struct {
		socket, decision string
		code             int
	}{
		{"coordinator.sock", "allow", http.StatusForbidden},
		{"tui.sock", "acceptForSession", http.StatusConflict},
		{"tui.sock", "acceptWithExecpolicyAmendment", http.StatusConflict},
	} {
		result := approvalHTTP(h, filepath.Join(h.stateDir, attempt.socket), id, attempt.decision)
		if result != attempt.code {
			t.Fatalf("%s %s: got HTTP %d", attempt.socket, attempt.decision, result)
		}
	}
	terminal.typeKeys(t, "a")

	result := cliJSON[struct {
		Approvals []observedApproval
		Reply     string
	}](h, "wait", receipt.RequestID)
	if result.Reply != "Scope verified" || len(result.Approvals) != 1 || result.Approvals[0].State != "allowed" || result.Approvals[0].Result != "failed" {
		t.Fatalf("want allowed file edit, failed execution: %+v", result)
	}
}

func approvalHTTP(h *harness, socket, id, decision string) int {
	h.t.Helper()
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	req, err := http.NewRequestWithContext(h.context, http.MethodPost, "http://orchestrator/approvals/"+id+"/"+decision, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	res, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	return res.StatusCode
}

func TestUserDecidesCallbacksForTheSameCommandItemSeparately(t *testing.T) {
	for _, mode := range []string{"multiple callbacks", "single subcommand", "single command", "single command with empty approval ID"} {
		t.Run(mode, func(t *testing.T) {
			testCallbackOutcomes(t, mode)
		})
	}
}

func testCallbackOutcomes(t *testing.T, mode string) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", binary)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_APPROVAL_PARENT", mode)
	h := newHarness(t, http.NotFoundHandler())
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--ask-approvals", "--task", "Review two callbacks for the same command.")
	terminal := openTerminal(h)
	type result struct {
		Approvals  []observedApproval
		Reply      string
		ToolGroups []struct {
			ItemID   string `json:"item_id"`
			Status   string
			ExitCode *int `json:"exit_code"`
		} `json:"tool_groups"`
	}
	operations := []struct{ command, key, state string }{
		{"echo allowed", "a", "allowed"},
		{"echo denied", "d", "denied"},
	}
	if mode != "multiple callbacks" {
		operations = operations[:1]
	}
	// Only a lone callback for a whole command owns the command's outcome.
	ownsOutcome := mode == "single command" || mode == "single command with empty approval ID"

	var firstID string
	for index, operation := range operations {
		var pending observedApproval
		pollUntil(t, func() bool {
			approvals := cliJSON[result](h, "status", receipt.RequestID).Approvals
			if len(approvals) != index+1 || approvals[index].State != "pending" {
				return false
			}
			pending = approvals[index]
			return true
		})
		if pending.ID == "" || pending.ID == firstID || pending.Command != operation.command {
			t.Fatalf("callback %d = %+v", index, pending)
		}
		firstID = pending.ID
		terminal.expect(h.context, t, "F4 review "+pending.ID)
		terminal.typeKeys(t, "\x1bOS")
		terminal.expect(h.context, t, operation.command)
		terminal.typeKeys(t, operation.key)
	}

	finished := cliJSON[result](h, "wait", receipt.RequestID, "--tool-groups")
	if finished.Reply != "Scope verified" || len(finished.Approvals) != len(operations) {
		t.Fatalf("recorded callback decisions = %+v", finished)
	}
	for i, approval := range finished.Approvals {
		if approval.State != operations[i].state {
			t.Fatalf("callback state = %q, want %q", approval.State, operations[i].state)
		}
		if ownsOutcome {
			if approval.Result != "completed" || approval.ExitCode == nil || *approval.ExitCode != 0 {
				t.Fatalf("command outcome missing from its only callback: %+v", approval)
			}
		} else if approval.Result != "" || approval.ExitCode != nil {
			t.Fatalf("parent command outcome was attributed to callback: %+v", approval)
		}
	}
	for _, group := range finished.ToolGroups {
		if group.ItemID == "shared-command" && group.Status == "completed" && group.ExitCode != nil && *group.ExitCode == 0 {
			return
		}
	}
	t.Fatalf("parent command result missing from tool groups: %+v", finished.ToolGroups)
}
