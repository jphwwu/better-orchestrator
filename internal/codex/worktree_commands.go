package codex

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

const worktreeGitToolName = "worktree_git"

func worktreeGitTool() map[string]any {
	return map[string]any{
		"type": "function", "name": worktreeGitToolName,
		"description": "Stage, rename, remove or commit files on your assigned branch, or merge your assigned base when the task requests it. " +
			"It also dissolves the WIP commit Better Orchestrator made when it stopped an earlier run: git reset --soft HEAD~1, once and only while HEAD is that commit, keeps its changes staged.",
		"inputSchema": map[string]any{
			"type": "object", "required": []string{"command"}, "additionalProperties": false,
			"properties": map[string]any{"command": map[string]string{
				"type": "string", "description": "A git add, mv, rm, commit or assigned-base merge command at the worktree root, or git reset --soft HEAD~1 for the service's WIP commit.",
			}},
		},
	}
}

func (s *Session) handleWorktreeGit(params json.RawMessage, respond func(any) error) error {
	reply := func(output string, success bool) error {
		return respond(map[string]any{
			"contentItems": []map[string]string{{"type": "inputText", "text": output}},
			"success":      success,
		})
	}

	var call struct {
		ThreadID, TurnID, CallID, Namespace, Tool string
		Arguments                                 struct{ Command string }
	}
	err := json.Unmarshal(params, &call)
	turn := s.turn
	scope, scoped := s.commandScope()
	if err != nil || !scoped || !scope.Commits || s.askApprovals || turn == nil || !turn.started ||
		call.ThreadID != turn.threadID || call.TurnID != turn.turnID || call.CallID == "" ||
		call.Namespace != "" || call.Tool != worktreeGitToolName {
		return reply("The worktree Git tool is unavailable for this call.", false)
	}
	if strings.TrimSpace(call.Arguments.Command) == "" || len(call.Arguments.Command) > 4096 {
		return reply(sandbox.CommitGuidance, false)
	}

	// The turn's context ends the Git run when the request is canceled.
	result, err := sandbox.RunGit(turn.context, call.Arguments.Command, scope.Checkout, s.git)
	report, exitCode := sandbox.GitBrokerReport(call.Arguments.Command, result, err)
	turn.recordBrokered(call.CallID, report, exitCode)
	return reply(report, exitCode == 0)
}

// noEscalationNeeded answers an escalation request for a command that the
// Codex sandbox runs as it is.
const noEscalationNeeded = "Your last escalation request was declined without asking the user because the command needs no escalation: " +
	"it only reads inside your worktree, which your sandbox allows. Run it again without requesting escalated permissions."

// answerInsideWorktree handles an escalation request of a writing worker for
// a command that stays inside its worktree, without asking the user. An
// accepted escalation would run the command outside the Codex sandbox, so it
// never accepts one:
//
//   - a read the sandbox already allows is declined with the hint to run it
//     without escalation;
//   - supported Git writes on the worker's branch, which the Codex sandbox
//     cannot allow because its writable roots are whole directories, run in
//     Better Orchestrator's own sandbox (sandbox.RunGit), which confines
//     Git writes to the assigned branch metadata, denies the
//     network and starts no program but git. The escalation is declined and
//     the result follows as a steering message.
//
// It returns the steering text and whether it handled the request; every
// other command keeps asking.
func (s *Session) answerInsideWorktree(a *ApprovalObserver, op runtime.Operation) (string, bool) {
	if !a.Writable || op.Kind != "command" || len(op.Command) > 4096 {
		return "", false
	}
	scope, ok := s.commandScope()
	if !ok {
		return "", false
	}
	checkout := scope.Checkout
	// An accepted escalation would run the test without any sandbox.
	if s.offersSimulatorTests && sandbox.NeedsSimulator(op.Command) {
		s.turn.recordRefusal(op.ItemID, simulatorTestSteer)
		return simulatorTestSteer, true
	}

	switch sandbox.Classify(op.Command, op.Cwd, scope) {
	case sandbox.Read:
		s.turn.recordRefusal(op.ItemID, noEscalationNeeded)
		return noEscalationNeeded, true
	case sandbox.RefuseCommit:
		// Also with approvals enabled: the user chose commit: never for this
		// worker, so no escalation may run git commit outside the sandbox.
		s.turn.recordRefusal(op.ItemID, sandbox.CommitRefusal())
		return sandbox.CommitRefusal(), true
	case sandbox.Commit:
		result, err := sandbox.RunGit(s.context, op.Command, checkout, s.git)
		if err != nil {
			report, _ := sandbox.GitBrokerReport(op.Command, result, err)
			s.turn.recordRefusal(op.ItemID, report)
			return report, true
		}
		s.turn.recordBrokered(op.ItemID, result.Output, result.ExitCode)
		return commitReport(op.Command, result), true
	default:
		// Git commits through aliases, plumbing and nested shells look like
		// any other command, and outside the Codex sandbox the shared Git
		// directory is writable. Under commit: never, no escalation that
		// names git runs, and the user is not asked.
		if scope.NoCommit && sandbox.MentionsGit(op.Command) {
			s.turn.recordRefusal(op.ItemID, commitRefusedEscalation)
			return commitRefusedEscalation, true
		}
		if sandbox.ClassifyRuntimeShell(op.Command, op.Cwd, &scope, true) == sandbox.DenyCommit {
			report := sandbox.DeclinedGit(op.Command)
			s.turn.recordRefusal(op.ItemID, report)
			return report, true
		}
		return "", false
	}
}

// commitRefusedEscalation answers an escalation of a commit: never worker
// that names git and is not a plain read.
var commitRefusedEscalation = sandbox.CommitRefusal() +
	" Your escalation request was declined without asking the user: with commit: never, no command that mentions git runs outside your sandbox."

// commandScope describes what a writing worker's Codex sandbox confines.
func (s *Session) commandScope() (sandbox.Scope, bool) {
	if s.private == "" {
		return sandbox.Scope{}, false
	}
	checkout, err := filepath.EvalSymlinks(s.checkout)
	if err != nil {
		return sandbox.Scope{}, false
	}
	return sandbox.Scope{
		GitWritePolicy: s.git.GitWritePolicy, Checkout: checkout, Writable: []string{s.private}, Commits: s.git.Validate() == nil, NoCommit: s.git.NoCommit,
		LookPath: exec.LookPath, PathEntries: filepath.SplitList(os.Getenv("PATH")),
	}, true
}

// grantRights states what allowing a command class means for a Codex
// worker. An accepted escalation would run the command outside the Codex
// sandbox, so a grant never accepts one.
const grantRights = "Nothing runs outside the Codex sandbox. This and later escalation requests of this worker for matching " +
	"commands in this directory are declined without asking until its request ends, and the worker runs them in its sandbox: " +
	"no network, writes only in its worktree and temporary folder, and it cannot reach the iOS Simulator, so simulator tests fail there. " +
	"The commands still run code this worker wrote."

// grantedSteer tells the worker how a grant answered its escalation.
func grantedSteer(command string) string {
	return fmt.Sprintf("Your escalation request for `%s` was declined without asking the user: the user allowed this command "+
		"for you only inside your sandbox. Run it again without requesting escalated permissions. Later commands that match "+
		"it also run in your sandbox without escalation.", command)
}

// grantable parses an escalated command a grant could cover, or says why
// none can. A request for additional permissions asks for rights beyond the
// plain command and always asks.
func (s *Session) grantable(a *ApprovalObserver, op Operation, additional bool) (sandbox.Invocation, error) {
	switch {
	case !a.Writable:
		return sandbox.Invocation{}, errors.New("only a writing worker's commands can be allowed for the worker")
	case op.Kind != "command":
		return sandbox.Invocation{}, errors.New("only commands can be allowed for the worker")
	case additional:
		return sandbox.Invocation{}, errors.New("the request asks for additional permissions beyond running the command")
	}
	scope, ok := s.commandScope()
	if !ok {
		return sandbox.Invocation{}, errors.New(sandbox.ReasonUnknownSandbox)
	}
	return sandbox.Grantable(op.Command, op.Cwd, scope)
}

func commitReport(command string, result sandbox.GitRun) string {
	output := strings.TrimSpace(result.Output)
	if output == "" {
		output = "(no output)"
	}
	return fmt.Sprintf("Better Orchestrator ran your last command `%s` on your branch, without asking the user, "+
		"in a sandbox limited to your worktree and your branch's Git data, and declined the escalation itself. "+
		"Do not run it again. Exit code %d. Output:\n%s", command, result.ExitCode, output)
}
