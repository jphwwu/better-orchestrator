package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const simulatorTestToolName = "worktree_simulator_test"

// simulatorTestsParent holds the host sandbox directories of a Codex
// writer's simulator tests, outside the Codex sandbox's writable roots.
const simulatorTestsParent = "/private/tmp"

func simulatorTestTool() map[string]any {
	return map[string]any{
		"type": "function", "name": simulatorTestToolName,
		"description": "Run an xcodebuild test on an iOS Simulator, which your own sandbox cannot reach. " +
			"Better Orchestrator runs the command itself, at the worktree root, if the repository's " + worker.SimulatorTestsPath +
			" lists it, in a sandbox without network that writes only in your worktree and private folders, " +
			"after a heavy-command slot is free, and returns its output and exit code. " +
			"Name a simulator destination and keep paths such as -derivedDataPath inside the worktree. Swift packages and macros " +
			"cannot apply their own sandbox there: pass -IDEPackageSupportDisableManifestSandbox=YES and 'OTHER_SWIFT_FLAGS=$(inherited) -disable-sandbox'.",
		"inputSchema": map[string]any{
			"type": "object", "required": []string{"command"}, "additionalProperties": false,
			"properties": map[string]any{"command": map[string]string{
				"type":        "string",
				"description": "One xcodebuild test, test-without-building or build-for-testing command with -destination 'platform=iOS Simulator,…', without shell operators.",
			}},
		},
	}
}

// simulatorTestInstructions tell a Codex writer started with
// --simulator-tests how to run them.
const simulatorTestInstructions = ` Your sandbox cannot reach the iOS Simulator. Run simulator tests with the ` + simulatorTestToolName +
	` tool instead of the shell and without requesting escalated permissions: Better Orchestrator runs the commands that ` +
	worker.SimulatorTestsPath + ` in the repository lists, and refuses the rest.`

// simulatorTestSteer declines an escalation request for a simulator
// command of a writer that has the simulator test tool.
const simulatorTestSteer = "Your escalation request was declined without asking the user: simulator commands do not run outside your sandbox. " +
	"Run simulator tests with the " + simulatorTestToolName + " tool; Better Orchestrator runs the ones " + worker.SimulatorTestsPath +
	" lists. simctl and xcrun are never run for you."

// simulatorTestRun is what a simulator test call needs from the request
// that was running when it came.
type simulatorTestRun struct {
	list *worker.SimulatorTests
	slot worker.HeavySlot
	run  func(context.Context, sandbox.HostCommand) (sandbox.CommandRun, error)
}

// handleSimulatorTest answers a call of the simulator test tool. The check
// and the run happen outside the App Server's read loop, bound to the
// turn's context: a cancel ends the wait for a slot and the run. Codex
// shows the call as running until the answer, so the stall clock does not
// count it.
func (s *Session) handleSimulatorTest(params json.RawMessage, respond func(any) error) error {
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
	if err != nil || !s.offersSimulatorTests || !scoped || turn == nil || !turn.started ||
		call.ThreadID != turn.threadID || call.TurnID != turn.turnID || call.CallID == "" ||
		call.Namespace != "" || call.Tool != simulatorTestToolName {
		return reply("The simulator test tool is unavailable for this call.", false)
	}

	run := simulatorTestRun{list: s.SimulatorTests, slot: s.HeavySlot, run: s.runSimulatorTest}
	if run.run == nil {
		run.run = sandbox.RunSimulatorTest
	}
	go func() {
		report, exitCode := s.simulatorTest(turn.context, scope, run, call.Arguments.Command)
		turn.recordBrokered(call.CallID, report, exitCode)
		_ = reply(report, exitCode == 0)
	}()
	return nil
}

// simulatorTest checks and runs one call; it returns the report and the
// exit code, 1 for a command it did not run.
func (s *Session) simulatorTest(ctx context.Context, scope sandbox.Scope, run simulatorTestRun, command string) (string, int) {
	refused := func(reason string) (string, int) {
		report := fmt.Sprintf("Better Orchestrator did not run `%s`: %s. It runs only simulator tests that %s in the repository's base commit lists",
			command, reason, worker.SimulatorTestsPath)
		switch {
		case run.list == nil:
			report += "; this worker has no such list."
		case run.list.Unreadable != "":
			report += "; the list could not be read: " + run.list.Unreadable + "."
		default:
			var patterns []string
			for _, pattern := range run.list.Patterns {
				patterns = append(patterns, "`"+pattern.String()+"`")
			}
			if len(patterns) == 0 {
				report += ", and it lists none."
			} else {
				report += ": " + strings.Join(patterns, ", ") + "."
			}
			if len(run.list.Ignored) > 0 {
				report += " Ignored lines: " + strings.Join(run.list.Ignored, "; ") + "."
			}
		}
		return report, 1
	}
	if strings.TrimSpace(command) == "" {
		return refused("the command is empty")
	}
	invocation, err := sandbox.SimulatorTestInvocation(command, scope.Checkout, scope)
	if err != nil {
		return refused(err.Error())
	}
	if run.list == nil {
		return refused("the repository's list is missing")
	}
	if _, listed := run.list.Covers(invocation); !listed {
		return refused("the list does not cover it")
	}

	release := func() {}
	if run.slot != nil {
		if release, err = run.slot(ctx, command); err != nil {
			return fmt.Sprintf("Better Orchestrator did not run `%s`: the request ended while it waited for a heavy-command slot.", command), 1
		}
	}
	defer release()

	dirs, err := sandbox.NewHostDirs(simulatorTestsParent, sandbox.RuntimeDirectoryPrefix+"codex-simulator-")
	if err != nil {
		return fmt.Sprintf("Better Orchestrator could not run `%s`: %v.", command, err), 1
	}
	defer dirs.Remove()
	dirs.CommonGitDir, dirs.ReadPaths, dirs.StateDirectories = s.host.CommonGitDir, s.host.ReadPaths, s.host.StateDirectories

	result, err := run.run(ctx, dirs.Command(command, scope.Checkout))
	return sandbox.SimulatorTestReport(result, err)
}

// simulatorHostDirs is what a simulator test's host sandbox reads besides
// the worktree. The worker's test database stays out: a Codex writer's
// database tests run in the service's check (ticket 03), and the simulator
// profile has no network (ticket 02).
func simulatorHostDirs(descriptor worker.Descriptor) sandbox.HostDirs {
	return sandbox.HostDirs{CommonGitDir: descriptor.CommonGitDir, ReadPaths: descriptor.ReadDirectories,
		StateDirectories: descriptor.StateDirectories}
}
