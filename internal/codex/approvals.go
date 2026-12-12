package codex

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/githubread"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

type Operation = runtime.Operation
type FileChange = runtime.FileChange

type ApprovalObserver struct {
	runtime.ApprovalObserver
	Writable bool
	// finished learns that a command item ended.
	finished func(itemID string)
	commands map[string]commandCallbacks
	patches  map[string][]runtime.FileChange
}

type commandCallbacks struct {
	count         int
	hasApprovalID bool
}

func (a *ApprovalObserver) observe(method string, p turnNotification) {
	switch method {
	case "item/started":
		if p.Item.Type == "fileChange" {
			a.setPatch(p.Item.ID, p.Item.Changes)
		}
	case "item/fileChange/patchUpdated":
		a.setPatch(p.ItemID, p.Changes)
	case "item/completed":
		switch p.Item.Type {
		case "commandExecution":
			if a.finished != nil {
				a.finished(p.Item.ID)
			}
			// A compound command may request separate decisions for its subcommands.
			// Its aggregate result belongs to the tool group.
			callbacks := a.commands[p.Item.ID]
			if callbacks.count == 1 && !callbacks.hasApprovalID {
				a.Completed(p.Item.ID, p.Item.Status, p.Item.ExitCode)
			}
		case "fileChange":
			a.Completed(p.Item.ID, p.Item.Status, p.Item.ExitCode)
		}
	}
}

func (a *ApprovalObserver) setPatch(id string, raw json.RawMessage) {
	var changes []runtime.FileChange
	if len(raw) != 0 {
		if err := json.Unmarshal(raw, &changes); err != nil {
			changes = nil
		}
	}

	if a.patches == nil {
		a.patches = make(map[string][]runtime.FileChange)
	}
	if old, ok := a.patches[id]; ok && !slices.Equal(old, changes) {
		a.Changed(id)
	}
	a.patches[id] = changes
}

func (s *Session) handleRequest(event message) error {
	respond := func(result any) error {
		body, err := json.Marshal(result)
		if err != nil {
			return err
		}
		return s.send(message{ID: event.ID, Result: body})
	}

	answer := func(allow bool) error {
		decision := "decline"
		if allow {
			decision = "accept"
		}
		return respond(map[string]string{"decision": decision})
	}

	switch event.Method {
	case "item/tool/requestUserInput":
		return s.handleQuestion(event, respond)
	case "item/tool/call":
		var call struct{ Tool string }
		if json.Unmarshal(event.Params, &call) == nil {
			switch call.Tool {
			case simulatorTestToolName:
				return s.handleSimulatorTest(event.Params, respond)
			case githubread.ToolName:
				return s.handleGitHubRead(event.Params, respond)
			}
		}
		return s.handleWorktreeGit(event.Params, respond)
	case "item/permissions/requestApproval":
		// Even the shortest nonempty permission-profile grant lasts a whole turn.
		return respond(map[string]any{"permissions": map[string]any{}})
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		if !s.askApprovals {
			return answer(false)
		}

		var p struct {
			ThreadID, TurnID, ItemID, Kind, Command, Cwd, Reason, GrantRoot string
			ApprovalID                                                      *string
			NetworkApprovalContext, AdditionalPermissions                   json.RawMessage
			AvailableDecisions                                              []json.RawMessage
		}
		err := json.Unmarshal(event.Params, &p)
		turn := s.turn
		if err != nil || turn == nil || !turn.started || p.ThreadID != turn.threadID || p.TurnID != turn.turnID || p.ItemID == "" {
			return answer(false)
		}
		a := turn.approvals
		if a == nil || !a.Writable {
			return answer(false)
		}
		if event.Method == "item/commandExecution/requestApproval" {
			if a.commands == nil {
				a.commands = make(map[string]commandCallbacks)
			}
			callbacks := a.commands[p.ItemID]
			callbacks.count++
			callbacks.hasApprovalID = callbacks.hasApprovalID || (p.ApprovalID != nil && *p.ApprovalID != "")
			a.commands[p.ItemID] = callbacks
		}
		if len(p.NetworkApprovalContext) > 0 && string(p.NetworkApprovalContext) != "null" {
			return answer(false)
		}
		// The installed server omits decline from its suggested buttons but
		// accepts it on the wire. Only offer a grant when plain accept is available.
		if p.AvailableDecisions != nil && !slices.ContainsFunc(p.AvailableDecisions, func(raw json.RawMessage) bool {
			return string(raw) == `"accept"`
		}) {
			return answer(false)
		}

		additional := len(p.AdditionalPermissions) > 0 && string(p.AdditionalPermissions) != "null"
		op := runtime.Operation{ItemID: p.ItemID, Purpose: p.Reason}
		if op.Purpose == "" {
			op.Purpose = "No reason supplied by Codex"
		}
		if event.Method == "item/fileChange/requestApproval" {
			op.Kind = "file change"
			op.Changes = a.patches[p.ItemID]
			op.Rights = "Apply the displayed file changes once"
			if p.GrantRoot != "" || len(op.Changes) == 0 || slices.ContainsFunc(op.Changes, func(change runtime.FileChange) bool {
				return change.Path == "" || (change.Kind.Type != "add" && change.Kind.Type != "update" && change.Kind.Type != "delete")
			}) {
				return answer(false)
			}
		} else {
			if (p.Kind != "" && p.Kind != "command") || strings.TrimSpace(p.Command) == "" || strings.TrimSpace(p.Cwd) == "" {
				return answer(false)
			}
			op.Kind = "command"
			op.Command = p.Command
			op.Cwd = p.Cwd
			op.Rights = "Run this command once with elevated permissions"
			if additional {
				op.Rights = "Per-command permissions: " + string(p.AdditionalPermissions)
			}
		}

		if reason := s.branchViolation(a, op); reason != "" {
			return s.denyAutomatically(string(event.ID), op, reason, answer)
		}
		if steer, handled := s.answerInsideWorktree(a, op); handled {
			return s.declineAndSteer(steer, answer)
		}

		if grant, err := s.grantable(a, op, additional); err == nil {
			op.Invocation, op.Grant, op.GrantRights = &grant, grant.Pattern().String(), grantRights
		} else if op.Kind == "command" {
			op.NoGrant = err.Error()
		}

		a.Pending(string(event.ID), op, s.outsideSandbox(a, op, answer, turn.turnID))
		return nil
	default:
		return s.send(message{ID: event.ID, Error: &rpcError{Code: -32601, Message: "Unsupported App Server request"}})
	}
}

// branchViolation returns the denial reason for a command of a writing worker
// that would create or switch branches inside its worktree.
func (s *Session) branchViolation(a *ApprovalObserver, op runtime.Operation) string {
	if !a.Writable || s.branch == "" || op.Kind != "command" {
		return ""
	}

	cwd, err := filepath.EvalSymlinks(op.Cwd)
	if err != nil {
		return ""
	}

	checkout, err := filepath.EvalSymlinks(s.checkout)
	if err != nil {
		return ""
	}

	return branchViolation(op.Command, cwd, checkout, s.branch, localBranchExists)
}

// denyAutomatically refuses an operation without asking the user, records it
// in the request's approvals, and tells the worker why. The approval
// protocol's decline carries no text, so the reason follows as a steering
// message into the running turn.
func (s *Session) denyAutomatically(serverID string, op runtime.Operation, reason string, answer func(bool) error) error {
	if s.Approvals != nil && s.Approvals.Denied != nil {
		s.Approvals.Denied(serverID, op, reason)
	}
	return s.declineAndSteer("Your last command was denied automatically. "+reason, answer)
}

// declineAndSteer declines an escalation and sends text into the running
// turn, because the protocol's decline carries no text.
func (s *Session) declineAndSteer(text string, answer func(bool) error) error {
	if err := answer(false); err != nil {
		return err
	}

	turn := s.turn
	if turn == nil || turn.turnID == "" {
		return nil
	}
	s.steer(turn.turnID, text)
	return nil
}

// steer sends text into the given turn. It may run outside the reading
// goroutine (a decision from the TUI), so it uses its own request IDs.
func (s *Session) steer(turnID, text string) {
	if turnID == "" {
		return
	}
	params, err := json.Marshal(map[string]any{
		"threadId": s.thread, "expectedTurnId": turnID,
		"input": []map[string]any{{"type": "text", "text": text, "text_elements": []any{}}},
	})
	if err != nil {
		return
	}

	// The response is an unmatched message that the turn observer ignores. A
	// failed steer leaves the worker with the plain denial.
	id, _ := json.Marshal("steer-" + strconv.FormatInt(s.steerID.Add(1), 10))
	_ = s.send(message{ID: id, Method: "turn/steer", Params: params})
}
