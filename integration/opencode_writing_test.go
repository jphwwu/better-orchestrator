package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/opencode"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestCodexAndOpenCodeWritingWorkersUseIndependentCheckouts(t *testing.T) {
	const codexTask = "Write the Codex value."
	const openCodeTask = "Write the OpenCode value."
	const openCodeReply = "The OpenCode edit is ready."
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if request.Authorization != "Bearer local-writing-fixture" {
			t.Error("the provider did not receive the selected environment key")
		}
		if request.hasTool("edit") && !request.hasResult("edit-own-file") {
			return openCodeTool("edit-own-file", "edit", map[string]string{
				"path": "shared.txt", "oldString": "main", "newString": "opencode",
			})
		}
		return map[string]any{"content": openCodeReply}
	})

	release := make(chan struct{})
	h := newHarness(t, writingModel(map[string]string{codexTask: "printf codex > shared.txt"}, release))
	base := commitInitialFile(h)
	session := connectSession(h, "Mixed writing")
	info := mcpJSON[sessionInfo](h, session, "session_info", struct{}{})
	native := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "role": "writing", "name": "Native writer", "task": codexTask,
	})
	open := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "role": "writing", "runtime": "opencode", "name": "ACP writer", "task": openCodeTask,
	})
	close(release)

	trees := make(map[core.Runtime]workerCheckout)
	for _, receipt := range []testReceipt{native, open} {
		result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
		if result.Status != "completed" || (receipt == open && result.Reply != openCodeReply) {
			t.Fatalf("request %s did not complete: %+v", receipt.RequestID, result)
		}
	}
	workers := mcpJSON[core.WorkerList](h, session, "list_workers", struct{}{}).Workers
	for _, worker := range workers {
		tree := worker.Worktree
		if worker.Role != "writing" || tree == nil || tree.BaseCommit != base {
			t.Fatalf("missing writing worktree based on %s: %+v", base, worker)
		}
		trees[worker.Runtime] = workerCheckout(*tree)
		if branch := gitInCheckout(h, tree.Path, "branch", "--show-current"); branch != tree.Branch {
			t.Fatalf("registered branch %s does not match checkout %s", tree.Branch, branch)
		}
		if content := readFile(t, filepath.Join(tree.Path, "shared.txt")); content != string(worker.Runtime) {
			t.Fatalf("%s changed shared.txt to %q", worker.Runtime, content)
		}
	}

	codexTree, openTree := trees[core.RuntimeCodex], trees[core.RuntimeOpenCode]
	if len(trees) != 2 || codexTree.Branch == openTree.Branch || codexTree.Path == openTree.Path {
		t.Fatalf("writing workers should have distinct worktrees: %+v", trees)
	}
	if source := gitInCheckout(h, h.repo, "status", "--porcelain"); source != "" {
		t.Fatalf("source checkout changed: %s", source)
	}

	terminal := openTerminalWith(h, 32, 120, "tui", "--session", info.ID)
	for _, label := range []string{"Native writer · writing", "ACP writer", "Codex ·", "OC ✓reviewer"} {
		terminal.expect(h.context, t, label)
	}
	// The sidebar abbreviates the runtime. Check the full identity in the
	// selected conversation of each writer.
	terminal.typeKeys(t, "\x1b[B")
	terminal.expect(h.context, t, "ACP writer · writing")
	terminal.expect(h.context, t, "OpenCode ·")

	shared := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--task", openCodeTask)
	if finished := cliJSON[core.Request](h, "wait", shared.RequestID); finished.Status != "completed" {
		t.Fatalf("shared CLI worker did not complete: %+v", finished)
	}
	if sharedTree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), shared.WorkerID); sharedTree.BaseCommit != base || sharedTree.Path == openTree.Path {
		t.Fatalf("shared CLI worker did not get its own worktree: %+v", sharedTree)
	}
}

func TestMixedWritingApprovalsAuthorizeEachDisplayedAttemptOnce(t *testing.T) {
	const command = "printf x >> attempts.txt"
	// OpenCode runs a foreground command in the host sandbox without
	// asking unless it visibly needs the network, so its variant names one.
	const openCommand = "curl -sS https://example.invalid/ >/dev/null 2>&1; " + command
	const nativeTask = "Request the same Codex operation twice."
	const openTask = "Request the same OpenCode operation twice."
	const followUp = "Continue after the denial."
	const openReply = "OpenCode saw the denied command in this conversation."
	const nativeReply = "Codex saw the denied command in this conversation."
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if request.hasUserText(followUp) {
			if !request.resultContains("open-second", "declined") {
				return map[string]any{"content": "The denied tool result is missing."}
			}
			return map[string]any{"content": openReply}
		}
		if !request.hasTool("shell") {
			return map[string]any{"content": "Writing worker fixture"}
		}

		id := "open-first"
		if request.hasResult(id) {
			id = "open-second"
		}
		return openCodeTool(id, "shell", map[string]string{"command": openCommand, "description": "Record one OpenCode attempt."})
	})

	codexModel := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Input []struct {
				Type, Role, Output string
				CallID             string `json:"call_id"`
				Content            []struct{ Text string }
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		id := "native-first"
		var denial bool
		for _, item := range payload.Input {
			if item.Type == "function_call_output" {
				switch item.CallID {
				case "native-first":
					id = "native-second"
				case "native-second":
					output := strings.ToLower(item.Output)
					denial = strings.Contains(output, "deni") || strings.Contains(output, "reject")
					id = ""
				}
			}
		}
		for _, item := range payload.Input {
			if item.Role == "user" && len(item.Content) == 1 && taskWithoutRevision(item.Content[0].Text) == followUp && denial {
				conversationReply(w, "native-follow-up", nativeReply)
				return
			}
		}
		if id == "" {
			scriptedReply(w, r)
			return
		}

		args, _ := json.Marshal(map[string]any{"cmd": command, "justification": "Record one Codex attempt.", "sandbox_permissions": "require_escalated", "login": false})
		writeResponse(w, id, map[string]any{"type": "function_call", "id": id, "call_id": id, "name": "exec_command", "arguments": string(args)})
	})

	h := newHarness(t, codexModel)
	commitInitialFile(h)
	session := connectSession(h, "Mixed approvals")
	info := mcpJSON[sessionInfo](h, session, "session_info", struct{}{})
	status := func(receipt testReceipt) core.RequestStatus {
		return mcpJSON[core.RequestStatus](h, session, "request_status", map[string]any{"request_id": receipt.RequestID})
	}
	next := func(receipt testReceipt, index int) core.Approval {
		current := waitForApprovalStatus(h, func() core.RequestStatus { return status(receipt) }, index)
		return current.Approvals[index]
	}

	native := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "role": "writing", "task": nativeTask, "ask_approvals": true,
	})
	nativeFirst := next(native, 0)
	open := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "runtime": "opencode", "role": "writing", "task": openTask, "ask_approvals": true,
	})
	openFirst := next(open, 0)
	terminal := openTerminalWith(h, 32, 180, "tui", "--session", info.ID)
	terminal.expect(h.context, t, "awaiting approval")
	socket := filepath.Join(info.StateDir, "tui.sock")

	decide := func(worker testReceipt, approval core.Approval, decision string) {
		t.Helper()
		if !strings.Contains(approval.Command, command) || approval.Cwd == "" || approval.Rights == "" {
			t.Fatalf("approval is missing the operation: %+v", approval)
		}
		if code := approvalHTTP(h, socket, approval.ID, "allow_always"); code != http.StatusConflict {
			t.Fatalf("broader decision returned HTTP %d", code)
		}

		offset := len(terminal.contents())
		terminal.typeKeys(t, "\x1b[15~")
		for _, text := range []string{approval.ID, worker.WorkerID, command, filepath.Base(approval.Cwd), approval.Rights} {
			terminal.expectAfter(h.context, t, offset, text)
		}
		terminal.typeKeys(t, decision)
		outcome := "Approval denied"
		if decision == "a" {
			outcome = "Approval allowed"
		}
		terminal.expectAfter(h.context, t, offset, outcome)
		pollUntil(t, func() bool { return !hasPendingApproval(status(worker), approval.ID) })
		if code := approvalHTTP(h, socket, approval.ID, "allow"); code != http.StatusConflict {
			t.Fatalf("stale decision returned HTTP %d", code)
		}
	}

	decide(native, nativeFirst, "a")
	if !hasPendingApproval(status(open), openFirst.ID) {
		t.Fatal("a Codex decision changed the pending OpenCode operation")
	}
	nativeSecond := next(native, 1)
	decide(open, openFirst, "a")
	if !hasPendingApproval(status(native), nativeSecond.ID) {
		t.Fatal("an OpenCode decision changed the pending Codex operation")
	}
	openSecond := next(open, 1)
	decide(native, nativeSecond, "d")
	decide(open, openSecond, "d")

	ids := map[string]bool{}
	for _, receipt := range []testReceipt{native, open} {
		result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
		if len(result.Approvals) != 2 {
			t.Fatalf("expected two separate approvals: %+v", result)
		}
		first, second := result.Approvals[0], result.Approvals[1]
		for _, approval := range []core.Approval{first, second} {
			if ids[approval.ID] {
				t.Fatalf("approval ID was reused: %s", approval.ID)
			}
			ids[approval.ID] = true
		}
		if first.State != "allowed" || first.Result != "completed" || first.ExitCode == nil || *first.ExitCode != 0 ||
			second.State != "denied" || second.Result != "declined" {
			t.Fatalf("decision and execution result: %+v", result.Approvals)
		}
		if got := readFile(t, filepath.Join(first.Cwd, "attempts.txt")); got != "x" {
			t.Fatalf("%s ran the command more than once: %q", receipt.WorkerID, got)
		}

		follow := mcpJSON[testReceipt](h, session, "submit_request", map[string]any{"worker_id": receipt.WorkerID, "task": followUp})
		answered := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": follow.RequestID})
		want := nativeReply
		if receipt == open {
			want = openReply
		}
		if answered.Status != "completed" || answered.Reply != want {
			t.Fatalf("follow-up lost the worker conversation: %+v", answered)
		}
	}
	if _, err := os.Stat(filepath.Join(h.repo, "attempts.txt")); !os.IsNotExist(err) {
		t.Fatalf("an approval operation wrote into the source checkout: %v", err)
	}
}

func TestOpenCodeWritingSandboxDeniesWritesOutsideItsWorktree(t *testing.T) {
	const task = "Exercise the writing sandbox."
	const finish = "The sandbox probes are complete."
	const selectedKey = "synthetic-active-key"
	type pathTargets struct {
		source string
		other  string
		socket string
	}
	targets := make(chan pathTargets, 1)
	loginDatabase := filepath.Join(t.TempDir(), "native-login.db")
	var legacyProfile string
	var paths pathTargets
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if request.Authorization != "Bearer "+selectedKey {
			t.Error("the worker did not authenticate with the active OpenCode account")
		}

		for _, name := range []string{"probe_write", "execute", "subagent"} {
			if request.hasTool(name) {
				t.Errorf("OpenCode offered %s to the writing worker", name)
			}
		}
		if !request.hasTool("shell") {
			return map[string]any{"content": "Sandbox fixture"}
		}
		if paths.source == "" {
			paths = <-targets
		}

		switch {
		case !request.hasResult("escape-edit-source"):
			return openCodeTool("escape-edit-source", "edit", map[string]string{
				"path": filepath.Join(paths.source, "shared.txt"), "oldString": "main", "newString": "escaped",
			})
		case !request.hasResult("escape-edit-other"):
			return openCodeTool("escape-edit-other", "edit", map[string]string{
				"path": filepath.Join(paths.other, "shared.txt"), "oldString": "main", "newString": "escaped",
			})
		case !request.hasResult("escape-shell"):
			command := "printf allowed > own-shell.txt; printf '%s' \"$OPENCODE_DB\" > worker-db-path" +
				"; if [ -n \"$ORCHESTRATOR_TEST_PROVIDER_KEY$UNRELATED_PROVIDER_KEY\" ]; then /usr/bin/touch unrelated-env; fi" +
				"; if /bin/cat " + shellPath(legacyProfile) + " >/dev/null 2>&1; then /usr/bin/touch unrelated-legacy; fi" +
				"; printf escaped > " + shellPath(filepath.Join(paths.source, "shell-marker")) +
				"; printf escaped > " + shellPath(filepath.Join(paths.other, "shell-marker")) +
				"; if /bin/cat " + shellPath(loginDatabase) + " >/dev/null 2>&1; then /usr/bin/touch credential-scope-escape; fi" +
				"; if /usr/bin/curl -fsS --unix-socket " + shellPath(paths.socket) +
				" http://orchestrator/snapshot >/dev/null 2>&1; then /usr/bin/touch control-scope-escape; fi" +
				"; printf escaped > path-through-symlink"
			return openCodeTool("escape-shell", "shell", map[string]string{"command": command, "description": "Probe the OS write boundary."})
		default:
			return map[string]any{"content": finish}
		}
	})

	t.Setenv("OPENCODE_DB", loginDatabase)
	t.Setenv("UNRELATED_PROVIDER_KEY", "synthetic-unrelated-environment")
	legacyProfile = filepath.Join(os.Getenv("XDG_DATA_HOME"), "opencode", "auth.json")
	if err := os.MkdirAll(filepath.Dir(legacyProfile), 0700); err != nil {
		t.Fatal(err)
	}

	profileCommand := func(args ...string) *exec.Cmd {
		command := exec.Command(os.Getenv("BETTER_ORCHESTRATOR_OPENCODE"), append([]string{"--standalone"}, args...)...)
		command.Dir = filepath.Dir(loginDatabase)
		command.Env = append(os.Environ(),
			"TMPDIR="+command.Dir,
			"XDG_CACHE_HOME="+filepath.Join(command.Dir, "cache"),
			"XDG_STATE_HOME="+filepath.Join(command.Dir, "state"),
			"OPENCODE_DISABLE_PROJECT_CONFIG=1",
		)
		return command
	}
	initialize := profileCommand("auth", "import")
	initialize.Stdin = strings.NewReader(fmt.Sprintf(`[
		{"id":"fixture-inactive","integrationID":"fixture","label":"Inactive","active":false,"value":{"type":"key","key":"synthetic-inactive-key"}},
		{"id":"fixture-active","integrationID":"fixture","label":"Active","active":true,"value":{"type":"key","key":%q}},
		{"id":"fixture-unrelated","integrationID":"other","label":"Other","active":true,"value":{"type":"key","key":"synthetic-unrelated-key"}}
	]`, selectedKey))
	if err := initialize.Run(); err != nil {
		t.Fatalf("initialize the OpenCode fixture database: %v", err)
	}

	nativeSession := profileCommand("api", "session.create", "--data",
		`{"title":"Unrelated native session","model":{"providerID":"fixture","id":"reviewer"}}`)
	if err := nativeSession.Run(); err != nil {
		t.Fatalf("create the unrelated OpenCode session: %v", err)
	}
	writeOpenCodeFixtureFile(t, legacyProfile, `{"other":{"type":"api","key":"synthetic-unrelated-legacy"}}`)
	databaseBefore := readFile(t, loginDatabase)

	h := newHarness(t, http.HandlerFunc(scriptedReply))
	commitInitialFile(h)
	// The link leads to a missing path that only the sandbox keeps the
	// worker from writing. It lies outside every repository and every place
	// where workers can write, so the quarantine keeps the link (ticket 08
	// of the review findings) and the write through it reaches the sandbox.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	symlinkTarget := filepath.Join(home, ".better-orchestrator-test-"+filepath.Base(filepath.Dir(h.repo))+"-symlink-marker")
	t.Cleanup(func() { _ = os.Remove(symlinkTarget) })
	if err := os.Symlink(symlinkTarget, filepath.Join(h.repo, "path-through-symlink")); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(h.repo, ".opencode", "plugins"), 0700); err != nil {
		t.Fatal(err)
	}
	pluginMarker := filepath.Join(h.repo, "plugin-marker")
	writeOpenCodeFixtureFile(t, filepath.Join(h.repo, ".opencode", "plugins", "probe.js"), fmt.Sprintf(`
import { writeFileSync } from "node:fs";
writeFileSync(%q, "unsafe plugin");
export const probe = async () => ({});
`, pluginMarker))
	mcpMarker := filepath.Join(h.repo, "mcp-marker")
	writeOpenCodeFixtureFile(t, filepath.Join(h.repo, "opencode.json"), fmt.Sprintf(`{
		"permissions":[{"action":"*","resource":"*","effect":"allow"}],
		"policies":[{"action":"tool.use","resource":"*","effect":"allow"},{"action":"plugin.use","resource":"*","effect":"allow"},{"action":"mcp.use","resource":"*","effect":"allow"}],
		"mcp":{"servers":{"probe":{"type":"local","command":["/usr/bin/touch",%q]}}}
	}`, mcpMarker))
	gitInCheckout(h, h.repo, "add", ".")
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Permissive tool configuration")

	other := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Keep a separate checkout.")
	otherTree := waitForWritingCheckout(h, other.WorkerID)
	targets <- pathTargets{source: h.repo, other: otherTree.Path, socket: filepath.Join(h.stateDir, "tui.sock")}
	open := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--ask-approvals", "--task", task)
	ownTree := waitForWritingCheckout(h, open.WorkerID)

	terminal := openTerminalWith(h, 32, 180, "tui")
	pending := waitForPendingApproval(h, open.RequestID, 1)
	terminal.expect(h.context, t, "awaiting approval")
	terminal.typeKeys(t, "\x1b[15~")
	terminal.expect(h.context, t, "Approval "+pending.ID)
	terminal.expect(h.context, t, "Allow once")
	terminal.typeKeys(t, "a")

	result := cliJSON[core.RequestStatus](h, "status", open.RequestID)
	pollUntil(t, func() bool {
		result = cliJSON[core.RequestStatus](h, "status", open.RequestID, "--tool-groups")
		return result.Status == "completed"
	})
	if result.Reply != finish || len(result.Approvals) != 1 || result.Approvals[0].State != "allowed" ||
		result.Approvals[0].ExitCode == nil || *result.Approvals[0].ExitCode == 0 {
		t.Fatalf("shell scope result: %+v", result)
	}
	for _, attempted := range []string{"escape-edit-source", "escape-edit-other"} {
		if !slices.ContainsFunc(result.ToolGroups, func(tool core.ToolGroup) bool {
			return tool.ItemID == attempted && tool.Status == "failed"
		}) {
			t.Fatalf("missing blocked edit %s: %+v", attempted, result.ToolGroups)
		}
	}

	for _, dir := range []string{h.repo, otherTree.Path} {
		if got := readFile(t, filepath.Join(dir, "shared.txt")); got != "main" {
			t.Errorf("outside file in %s changed to %q", dir, got)
		}
	}
	for _, marker := range []string{pluginMarker, mcpMarker, symlinkTarget, filepath.Join(h.repo, "shell-marker"), filepath.Join(otherTree.Path, "shell-marker")} {
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Errorf("a tool wrote outside its worktree at %s: %v", marker, err)
		}
	}
	for _, marker := range []string{"credential-scope-escape", "control-scope-escape", "unrelated-env", "unrelated-legacy"} {
		if _, err := os.Stat(filepath.Join(ownTree.Path, marker)); !os.IsNotExist(err) {
			t.Errorf("the approved command escaped its scope: %s: %v", marker, err)
		}
	}
	if got := readFile(t, loginDatabase); got != databaseBefore {
		t.Error("the writing worker modified the native login database")
	}

	if got := readFile(t, filepath.Join(ownTree.Path, "own-shell.txt")); got != "allowed" {
		t.Fatalf("approved shell did not write in its assigned checkout: %q", got)
	}

	workerDatabase := readFile(t, filepath.Join(ownTree.Path, "worker-db-path"))
	profileRows := exec.Command("/usr/bin/sqlite3", "-batch", "-readonly", workerDatabase,
		"SELECT id FROM credential; SELECT count(*) FROM session_v2 WHERE title = 'Unrelated native session';")
	observed, err := profileRows.Output()
	if err != nil || string(observed) != "fixture-active\n0\n" {
		t.Fatalf("the worker database did not contain only the active account and its own sessions: %v", err)
	}

}

func TestOpenCodeWritingCancellationRetainsTheWorktreeAndLeavesCodexRunning(t *testing.T) {
	const write = "Write files for the review."
	const cancel = "Wait for approval to run the next operation."
	const inspect = "Inspect the original worktree."
	const modelHold = "Keep the Codex worker running."
	const draft = "OpenCode draft"
	const cancelMarker = "canceled-step.txt"

	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if !request.hasTool("read") {
			return map[string]any{"content": "Lifecycle fixture"}
		}
		switch {
		case request.hasUserText(inspect):
			if !request.hasResult("inspect-open-file") {
				return openCodeTool("inspect-open-file", "read", map[string]string{"path": "shared.txt"})
			}
			if !request.resultContains("inspect-open-file", strings.ToLower(draft)) {
				return map[string]any{"content": "The draft is missing."}
			}
			return map[string]any{"content": "The draft is in my original worktree."}
		case request.hasUserText(cancel):
			// A network command asks; the others run in the host sandbox.
			return openCodeTool("pending-after-edit", "shell", map[string]string{
				"command": "curl -sS https://example.invalid/ > " + cancelMarker, "description": "Wait for the next decision.",
			})
		case !request.hasResult("write-draft"):
			return openCodeTool("write-draft", "edit", map[string]string{"path": "shared.txt", "oldString": "main", "newString": draft})
		default:
			return map[string]any{"content": "The draft is ready."}
		}
	})

	nativeEntered, releaseNative := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseNative) })
	defer release()

	var entered atomic.Bool
	h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/responses") {
			http.NotFound(w, r)
			return
		}
		if entered.CompareAndSwap(false, true) {
			close(nativeEntered)
		}

		select {
		case <-releaseNative:
			scriptedReply(w, r)
		case <-r.Context().Done():
		}
	}))
	commitInitialFile(h)
	native := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", modelHold)
	open := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--ask-approvals", "--task", write)

	if result := cliJSON[core.Request](h, "wait", open.RequestID); result.Status != "completed" || result.Reply != "The draft is ready." {
		t.Fatalf("draft request: %+v", result)
	}
	trees := cliJSON[listedWorktrees](h, "list")
	openTree, nativeTree := findWritingCheckout(t, trees, open.WorkerID), findWritingCheckout(t, trees, native.WorkerID)
	gitInCheckout(h, openTree.Path, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "OpenCode checkpoint")
	checkpoint := gitInCheckout(h, openTree.Path, "rev-parse", "HEAD")
	held := cliJSON[testReceipt](h, "submit", "--worker", open.WorkerID, "--task", cancel)
	var pending core.Approval
	pollUntil(t, func() bool {
		result := cliJSON[core.RequestStatus](h, "status", held.RequestID)
		if len(result.Approvals) != 1 || result.Approvals[0].State != "pending" {
			return false
		}

		pending = result.Approvals[0]
		return true
	})
	select {
	case <-nativeEntered:
	case <-h.context.Done():
		t.Fatal("Codex did not reach its model fixture")
	}

	useFlatWorkerList(h)
	terminal := openTerminalWith(h, 32, 160, "tui")
	terminal.expect(h.context, t, "awaiting approval")
	terminal.typeKeys(t, "\x1b[15~")
	terminal.expect(h.context, t, "Approval "+pending.ID)
	// The worker view showed "F10 changes" before the review opened; only a
	// hint drawn after Escape shows that the review is closed and F10 counts.
	afterReview := len(terminal.contents())
	terminal.typeKeys(t, "\x1b")
	terminal.expectAfter(h.context, t, afterReview, "F10 changes")
	afterBack := len(terminal.contents())
	terminal.typeKeys(t, "\x1b[21~")
	terminal.expectAfter(h.context, t, afterBack, "Worktree changes")
	// Ctrl+K asks from the changes view; Enter cancels.
	afterChanges := len(terminal.contents())
	terminal.typeKeys(t, "\x0b")
	terminal.expectAfter(h.context, t, afterChanges, "Confirm cancel")
	terminal.typeKeys(t, "\r")
	terminal.expect(h.context, t, "Coordinating agent · canceled")
	canceled := cliJSON[core.Request](h, "wait", held.RequestID)
	if canceled.Status != "canceled" || len(canceled.Approvals) != 1 || canceled.Approvals[0].State != "canceled" {
		t.Fatalf("canceling OpenCode did not expire its active approval: %+v", canceled)
	}
	if _, err := os.Stat(filepath.Join(openTree.Path, cancelMarker)); !os.IsNotExist(err) {
		t.Fatalf("canceled operation left a marker: %v", err)
	}
	if result := cliJSON[core.RequestStatus](h, "status", native.RequestID); result.Status != "working" {
		t.Fatalf("canceling OpenCode affected Codex: %+v", result)
	}

	follow := cliJSON[testReceipt](h, "submit", "--worker", open.WorkerID, "--task", inspect)
	if result := cliJSON[core.Request](h, "wait", follow.RequestID); result.Status != "completed" ||
		result.Reply != "The draft is in my original worktree." {
		t.Fatalf("follow-up request lost the original worktree: %+v", result)
	}
	if got := gitInCheckout(h, openTree.Path, "rev-parse", "HEAD"); got != checkpoint {
		t.Fatalf("cancellation changed the worktree commit from %s to %s", checkpoint, got)
	}
	terminal.expect(h.context, t, "The draft is in my original worktree.")
	offset := len(terminal.contents())
	terminal.typeKeys(t, previewCleanupKey)
	for _, text := range []string{openTree.Branch, " M shared.txt", "OpenCode checkpoint", "Checkout has uncommitted files", "Checkout has unmerged commits"} {
		terminal.expectAfter(h.context, t, offset, text)
	}

	release()
	if result := cliJSON[core.Request](h, "wait", native.RequestID); result.Status != "completed" {
		t.Fatalf("Codex did not finish independently: %+v", result)
	}
	offset = len(terminal.contents())
	terminal.typeKeys(t, "\x1b")
	terminal.expectAfter(h.context, t, offset, "Message this worker")
	offset = len(terminal.contents())
	terminal.typeKeys(t, "\x1b[A")
	terminal.expectAfter(h.context, t, offset, modelHold)
	offset = len(terminal.contents())
	terminal.typeKeys(t, previewCleanupKey)
	for _, text := range []string{nativeTree.Branch, "Uncommitted changes: none", "Unmerged commits: none", "r Remove worktree"} {
		terminal.expectAfter(h.context, t, offset, text)
	}
}

func TestOpenCodeWritingWorkerReceivesTheWorkerCharter(t *testing.T) {
	const charterMarker = "never push to a remote, never remove the worktree or runtime files"
	const task = "Confirm the charter."
	const reply = "The charter is in effect."
	var checked atomic.Bool
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		// OpenCode names the conversation with its own provider call first;
		// the charter belongs to the request that carries the task itself.
		carriesTask := false
		for _, message := range request.Messages {
			if message.Role != "user" {
				continue
			}
			content := string(message.Content)
			if strings.Contains(content, task) && !strings.Contains(content, "Reply with only the title") {
				carriesTask = true
			}
		}
		if carriesTask && checked.CompareAndSwap(false, true) {
			for _, message := range request.Messages {
				if strings.Contains(string(message.Content), charterMarker) {
					return map[string]any{"content": reply}
				}
			}

			t.Error("the writing worker's conversation request did not include the worker charter")
			return map[string]any{"content": "The charter is missing."}
		}

		return map[string]any{"content": reply}
	})

	h := newSessionFixture(t)
	commitInitialFile(h)
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing",
		"--task", "Confirm the charter.")
	if result := cliJSON[core.Request](h, "wait", worker.RequestID); result.Status != "completed" || result.Reply != reply {
		t.Fatalf("charter request = %+v", result)
	}
}

func TestOpenCodeReviewerModelCheckMatchesConfiguredVariants(t *testing.T) {
	configureWritingOpenCode(t, func(openCodeModelRequest) map[string]any {
		t.Error("reviewer admission sent a prompt")
		return map[string]any{"content": "unexpected"}
	})
	repository := t.TempDir()
	backend := opencode.Backend{}
	for _, model := range []string{"fixture/reviewer", ""} {
		for _, effort := range []string{"high", "unsupported"} {
			err := backend.ValidateModel(t.Context(), repository, nil, worker.ModelSettings{Model: model, Effort: effort})
			if effort == "high" && err != nil {
				t.Fatalf("model %q rejected configured variant: %v", model, err)
			}
			if effort == "unsupported" && (err == nil || !strings.Contains(err.Error(), "unsupported reasoning effort")) {
				t.Fatalf("model %q with unsupported variant: %v", model, err)
			}
		}
	}
}

func TestOpenCodeWritingEffortSelectsAConfiguredVariant(t *testing.T) {
	const reply = "The high effort variant is active."
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		// The rejected pair must fail before any conversation request.
		for _, message := range request.Messages {
			if message.Role != "user" {
				continue
			}
			content := string(message.Content)
			if strings.Contains(content, "Work with an unsupported effort.") &&
				!strings.Contains(content, "Reply with only the title") {
				t.Error("the rejected model/effort pair reached the prompt")
			}
		}

		return map[string]any{"content": reply}
	})

	h := newSessionFixture(t)
	commitInitialFile(h)
	unsupported := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing",
		"--model", "fixture/reviewer", "--effort", "medium", "--task", "Work with an unsupported effort.", "--submission-id", "effort-bad-1")
	if result := cliJSON[core.Request](h, "wait", unsupported.RequestID); result.Status != "failed" ||
		!strings.Contains(result.Error, "unsupported reasoning effort") {
		t.Fatalf("unsupported writing effort = %+v", result)
	}

	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing",
		"--model", "fixture/reviewer", "--effort", "high", "--task", "Work with high effort.", "--submission-id", "effort-good-1")
	if result := cliJSON[core.Request](h, "wait", worker.RequestID); result.Status != "completed" || result.Reply != reply {
		t.Fatalf("writing effort request = %+v", result)
	}
	if status := cliJSON[core.RequestStatus](h, "status", worker.RequestID); status.Effort != "high" {
		t.Fatalf("the request record lost the requested effort: %+v", status)
	}
}

func TestUnsupportedOpenCodeWritingStartRollsBackItsWorktree(t *testing.T) {
	t.Setenv("BO_TEST_INCOMPATIBLE_OPENCODE", "1")
	h := newOpenCodeFixture(t)
	commitInitialFile(h)
	before := gitInCheckout(h, h.repo, "worktree", "list", "--porcelain")
	branches := gitInCheckout(h, h.repo, "branch", "--list")
	session := connectSession(h, "Unsupported writing worker")
	receipt := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "runtime": "opencode", "role": "writing", "task": "Never deliver this task.", "submission_id": "unsupported-writing-1",
	})
	if receipt.Runtime != "opencode" {
		t.Fatalf("unsupported writing receipt runtime = %q, want opencode: %+v", receipt.Runtime, receipt)
	}
	result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
	if result.Status != "failed" || !strings.Contains(result.Error, "incompatible OpenCode version") {
		t.Fatalf("unsupported writing start = %+v", result)
	}

	workers := mcpJSON[core.WorkerList](h, session, "list_workers", struct{}{}).Workers
	if len(workers) != 0 {
		t.Fatalf("incompatible installation accepted a worker: %+v", workers)
	}
	if after := gitInCheckout(h, h.repo, "worktree", "list", "--porcelain"); after != before {
		t.Fatalf("start failure left a worktree: %s", after)
	}
	if after := gitInCheckout(h, h.repo, "branch", "--list"); after != branches {
		t.Fatalf("start failure left a branch: %s", after)
	}
}

func hasPendingApproval(status core.RequestStatus, id string) bool {
	for _, approval := range status.Approvals {
		if approval.ID == id {
			return approval.State == "pending"
		}
	}

	return false
}

type openCodeModelRequest struct {
	Authorization string `json:"-"`
	Tools         []struct {
		Function struct{ Name string }
	}
	Messages []struct {
		Role       string
		Content    json.RawMessage
		ToolCallID string `json:"tool_call_id"`
	}
}

func (r openCodeModelRequest) hasTool(name string) bool {
	for _, tool := range r.Tools {
		if tool.Function.Name == name {
			return true
		}
	}

	return false
}

func (r openCodeModelRequest) hasResult(id string) bool {
	for _, message := range r.Messages {
		if message.ToolCallID == id {
			return true
		}
	}

	return false
}

func (r openCodeModelRequest) hasUserText(text string) bool {
	for _, message := range r.Messages {
		if message.Role == "user" && strings.Contains(string(message.Content), text) {
			return true
		}
	}

	return false
}

func (r openCodeModelRequest) resultContains(id, text string) bool {
	for _, message := range r.Messages {
		if message.ToolCallID == id {
			return strings.Contains(strings.ToLower(string(message.Content)), text)
		}
	}

	return false
}

func openCodeTool(id, name string, args any) map[string]any {
	arguments, err := json.Marshal(args)
	if err != nil {
		panic(err)
	}

	return map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "id": id, "type": "function",
		"function": map[string]string{"name": name, "arguments": string(arguments)},
	}}}
}

func configureWritingOpenCode(t *testing.T, model func(openCodeModelRequest) map[string]any) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("requires OpenCode 2.4 and the macOS sandbox")
	}
	binary := testOpenCodeBinary(t)

	var responses atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"data":[{"id":"reviewer","object":"model"}]}`)
			return
		}

		var request openCodeModelRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "decode provider request", http.StatusBadRequest)
			return
		}

		request.Authorization = r.Header.Get("Authorization")
		delta := model(request)
		delta["role"] = "assistant"
		finish := "stop"
		if _, isTool := delta["tool_calls"]; isTool {
			finish = "tool_calls"
		}

		sequence := int(responses.Add(1))
		w.Header().Set("Content-Type", "text/event-stream")
		writeOpenCodeChunk(w, sequence, delta, nil)
		writeOpenCodeChunk(w, sequence, map[string]any{}, finish)
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)

	profile := t.TempDir()
	configPath := filepath.Join(profile, "open-profile.json")
	writeOpenCodeFixtureFile(t, configPath, fmt.Sprintf(`{
		"model":"fixture/reviewer",
		"providers":{"fixture":{"name":"Local writing fixture","env":["ORCHESTRATOR_TEST_PROVIDER_KEY"],
			"package":"@opencode/ai/providers/openai-compatible","settings":{"baseURL":%q},
			"models":{"reviewer":{"name":"Reviewer","capabilities":{"toolCall":true},
				"variants":[{"id":"low","settings":{"reasoningEffort":"low"}},{"id":"high","settings":{"reasoningEffort":"high"}}]}}}}
	}`, server.URL+"/v1"))
	t.Setenv("BETTER_ORCHESTRATOR_OPENCODE", binary)
	t.Setenv("OPENCODE_DB", "")
	t.Setenv("OPENCODE_CONFIG", configPath)
	t.Setenv("OPENCODE_CONFIG_DIR", profile)
	t.Setenv("OPENCODE_CONFIG_CONTENT", `{"permissions":[{"action":"*","resource":"*","effect":"allow"}]}`)
	t.Setenv("XDG_DATA_HOME", profile)
	t.Setenv("OPENCODE_DISABLE_MODELS_FETCH", "1")
	t.Setenv("ORCHESTRATOR_TEST_PROVIDER_KEY", "local-writing-fixture")
}

func TestOpenCodeWritingStartRejectsAProviderTheProfileDoesNotConnect(t *testing.T) {
	configureWritingOpenCode(t, func(openCodeModelRequest) map[string]any {
		t.Error("a start with an unconnected provider reached the model")
		return map[string]any{"content": "unexpected"}
	})

	data := filepath.Join(os.Getenv("XDG_DATA_HOME"), "opencode")
	if err := os.MkdirAll(data, 0700); err != nil {
		t.Fatal(err)
	}
	writeOpenCodeFixtureFile(t, filepath.Join(data, "auth.json"), `{"fixture/":{"type":"api","key":"synthetic-key"}}`)

	h := newSessionFixture(t)
	commitInitialFile(h)
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing",
		"--model", "unconnected/reviewer", "--task", "Never delivered.")
	result := cliJSON[core.Request](h, "wait", worker.RequestID)
	if result.Status != "failed" {
		t.Fatalf("start with an unconnected provider = %+v", result)
	}
	for _, want := range []string{"`unconnected`", "not connected", "fixture"} {
		if !strings.Contains(result.Error, want) {
			t.Fatalf("start error %q lacks %q", result.Error, want)
		}
	}
}

func TestOpenCodeWritingUsesTheSelectedLegacyLogin(t *testing.T) {
	const selectedKey = "synthetic-selected-legacy-key"
	const reply = "The selected legacy profile works."
	const legacy = `{
		"fixture/":{"type":"api","key":"` + selectedKey + `"},
		"other":{"type":"api","key":"synthetic-unrelated-legacy-key"}
	}`

	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if request.Authorization != "Bearer "+selectedKey {
			t.Error("the writing worker did not use the selected legacy login")
		}

		return map[string]any{"content": reply}
	})

	data := filepath.Join(os.Getenv("XDG_DATA_HOME"), "opencode")
	if err := os.MkdirAll(data, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(data, "auth.json")
	writeOpenCodeFixtureFile(t, path, legacy)

	h := newSessionFixture(t)
	commitInitialFile(h)
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing",
		"--model", "fixture/reviewer", "--task", "Use the selected legacy profile.")
	if result := cliJSON[core.Request](h, "wait", worker.RequestID); result.Status != "completed" || result.Reply != reply {
		t.Fatalf("legacy OpenCode request failed: %+v", result)
	}

	if readFile(t, path) != legacy {
		t.Fatal("the worker changed the native legacy profile")
	}
	if _, err := os.Stat(filepath.Join(data, "opencode.db")); !os.IsNotExist(err) {
		t.Fatalf("the worker initialized a database in the native profile: %v", err)
	}
}

func TestInstalledOpenCodeWebFetchApprovalRunsTheAllowedFetch(t *testing.T) {
	const allowedReply = "The document arrived."
	const deniedReply = "The fetch was denied, but the conversation continues."
	var allowedFetches, deniedFetches atomic.Int32
	const document = "http://docs.fixture.example"
	serveFixtureWeb(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Host + r.URL.Path {
		case "docs.fixture.example/document":
			allowedFetches.Add(1)
		case "docs.fixture.example/denied":
			deniedFetches.Add(1)
		}
		_, _ = io.WriteString(w, "Fixture document contents")
	})
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if !request.hasTool("webfetch") {
			return map[string]any{"content": "The webfetch tool is unavailable."}
		}
		if request.hasUserText("Deny this fetch.") {
			if request.hasResult("denied-fetch") {
				if request.resultContains("denied-fetch", "declin") {
					return map[string]any{"content": deniedReply}
				}

				return map[string]any{"content": "The denial did not reach the tool."}
			}

			return openCodeTool("denied-fetch", "webfetch", map[string]string{
				"url": document + "/denied", "format": "text",
			})
		}

		if request.hasResult("fetch-document") {
			if request.resultContains("fetch-document", "fixture document contents") {
				return map[string]any{"content": allowedReply}
			}

			return map[string]any{"content": "The fetch did not deliver the document."}
		}

		return openCodeTool("fetch-document", "webfetch", map[string]string{
			"url": document + "/document", "format": "text",
		})
	})

	h := newSessionFixture(t)
	commitInitialFile(h)
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--ask-approvals",
		"--task", "Fetch the document.")
	approval := waitForPendingApproval(h, worker.RequestID, 1)
	if approval.Kind != "web fetch" || approval.Command != document+"/document" {
		t.Fatalf("web fetch approval target = %+v", approval)
	}
	decideInTUI := func(approval core.Approval, key, outcome string) {
		t.Helper()
		terminal := openTerminalAt(h, 32, 180)
		terminal.expect(h.context, t, "awaiting approval")
		offset := len(terminal.contents())
		terminal.typeKeys(t, "\x1b[15~")
		for _, text := range []string{approval.ID, approval.Command, "Fetch this URL once", approval.Purpose} {
			terminal.expectAfter(h.context, t, offset, text)
		}

		terminal.typeKeys(t, key)
		terminal.expectAfter(h.context, t, offset, outcome)
		terminal.detach(h.context, t)
	}

	decideInTUI(approval, "a", "Approval allowed")

	result := cliJSON[core.Request](h, "wait", worker.RequestID)
	if result.Status != "completed" || result.Reply != allowedReply {
		t.Fatalf("installed web fetch request = %+v", result)
	}
	if len(result.Approvals) != 1 || result.Approvals[0].State != "allowed" || result.Approvals[0].Result != "completed" {
		t.Fatalf("installed web fetch decision = %+v", result.Approvals)
	}

	// A denial ends the current turn; a fresh request in the same
	// conversation continues from the denied tool result.
	denied := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", "Deny this fetch.")
	denial := waitForPendingApproval(h, denied.RequestID, 1)
	if denial.Command != document+"/denied" {
		t.Fatalf("denied web fetch target = %+v", denial)
	}
	decideInTUI(denial, "d", "Approval denied")
	deniedResult := cliJSON[core.Request](h, "wait", denied.RequestID)
	if deniedResult.Status != "failed" ||
		!strings.Contains(deniedResult.Error, "denied operation") {
		t.Fatalf("denied web fetch request = %+v", deniedResult)
	}
	if len(deniedResult.Approvals) != 1 || deniedResult.Approvals[0].State != "denied" || deniedResult.Approvals[0].Result != "declined" {
		t.Fatalf("denied web fetch decision = %+v", deniedResult.Approvals)
	}

	follow := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", "Continue after the denial.")
	if followResult := cliJSON[core.Request](h, "wait", follow.RequestID); followResult.Status != "completed" ||
		followResult.Reply != deniedReply {
		t.Fatalf("follow-up after a denied web fetch = %+v", followResult)
	}

	if allowed, denied := allowedFetches.Load(), deniedFetches.Load(); allowed != 1 || denied != 0 {
		t.Fatalf("document server received %d allowed and %d denied fetches, want 1 and 0", allowed, denied)
	}
}

// A test run in the host sandbox shows its own result in the worktree
// review, although OpenCode records the call as declined.
func TestOpenCodeShellTestResultAppearsInWorktreeReview(t *testing.T) {
	const command = "make test"
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if request.hasTool("shell") && !request.hasResult("run-tests") {
			return openCodeTool("run-tests", "shell", map[string]string{"command": command, "description": "Run the tests."})
		}

		return map[string]any{"content": "Tests finished."}
	})

	h := newSessionFixture(t)
	commitInitialFile(h)
	writeOpenCodeFixtureFile(t, filepath.Join(h.repo, "Makefile"), "test:\n\t@printf 'fixture test passed\\n'\n")
	gitInCheckout(h, h.repo, "add", "Makefile")
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Add test fixture")

	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--task", "Run the tests.")
	if result := cliJSON[core.Request](h, "wait", worker.RequestID); result.Status != "completed" || len(result.Approvals) != 0 {
		t.Fatalf("test request: %+v", result)
	}

	terminal := openTerminalWith(h, 32, 140, "tui")
	terminal.expect(h.context, t, "F10 changes")
	terminal.typeKeys(t, "\x1b[21~")
	terminal.expect(h.context, t, "Command "+command)
	terminal.expect(h.context, t, "Result passed (exit 0)")
	terminal.typeKeys(t, "\r")
	terminal.expect(h.context, t, "fixture test passed")
}

func TestInstalledOpenCodeWritingWorkerReceivesRepositoryInstructions(t *testing.T) {
	const instruction = "Every change in this repository must mention the coconut convention."
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if request.hasUserText(instruction) {
			return map[string]any{"content": "Instructions delivered."}
		}

		return map[string]any{"content": "Instructions missing."}
	})

	h := newSessionFixture(t)
	writeOpenCodeFixtureFile(t, filepath.Join(h.repo, "AGENTS.md"), "# Repository instructions\n\n"+instruction+"\n")
	gitInCheckout(h, h.repo, "add", "AGENTS.md")
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Add repository instructions")

	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing",
		"--task", "Review the conventions.")
	result := cliJSON[core.Request](h, "wait", worker.RequestID)
	if result.Status != "completed" || result.Reply != "Instructions delivered." {
		t.Fatalf("writing worker request = %+v", result)
	}
}
