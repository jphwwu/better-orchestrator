package codex

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// With approvals enabled, an escalation for a simulator command is declined
// without asking and steered to the tool; without the option it asks as
// before.
func TestSimulatorEscalationsAreDeclinedAndSteeredToTheTool(t *testing.T) {
	session := simulatorSession(t, "xcodebuild test *", nil)
	session.askApprovals = true
	observer := &ApprovalObserver{Writable: true}
	for _, command := range []string{listedTest, "/bin/zsh -lc 'xcrun simctl boot A'", "xcodebuild build -sdk iphonesimulator"} {
		steer, handled := session.answerInsideWorktree(observer, runtime.Operation{Kind: "command", Command: command, Cwd: session.checkout})
		if !handled || !strings.Contains(steer, simulatorTestToolName) {
			t.Errorf("escalated %q: handled %t, steer %q", command, handled, steer)
		}
	}

	session.offersSimulatorTests = false
	if steer, handled := session.answerInsideWorktree(observer, runtime.Operation{Kind: "command", Command: listedTest, Cwd: session.checkout}); handled {
		t.Errorf("without the option the escalation was handled: %q", steer)
	}
}

func toolNames(options map[string]any) []string {
	tools, _ := options["dynamicTools"].([]map[string]any)
	var names []string
	for _, tool := range tools {
		names = append(names, tool["name"].(string))
	}
	return names
}

func TestSimulatorTestToolIsOfferedOnlyWithTheOptionWhateverTheApprovalPolicy(t *testing.T) {
	for _, test := range []struct {
		policy         WorkerPolicy
		approvalPolicy string
		simulatorTests bool
		want           string
	}{
		{WorkspaceWrite, "never", false, "worktree_git"},
		{WorkspaceWrite, "on-request", false, ""},
		{WorkspaceWrite, "never", true, "worktree_git,worktree_simulator_test"},
		{WorkspaceWrite, "on-request", true, "worktree_simulator_test"},
		{ReadOnly, "never", true, ""},
	} {
		options := test.policy.threadOptions("/w", "Charter.", "/p", "/e", test.approvalPolicy, ModelSettings{}, "", test.simulatorTests)
		if got := strings.Join(toolNames(options), ","); got != test.want {
			t.Errorf("%s %s option %t: tools %q, want %q", test.policy, test.approvalPolicy, test.simulatorTests, got, test.want)
		}
		charter := options["developerInstructions"].(string)
		if names := strings.Contains(charter, simulatorTestToolName); names != (test.want != "" && strings.Contains(test.want, simulatorTestToolName)) {
			t.Errorf("%s %s option %t: charter names the tool: %t", test.policy, test.approvalPolicy, test.simulatorTests, names)
		}
	}
}

// simulatorSession is neverSession with the option, a list and a recording
// runner.
func simulatorSession(t *testing.T, list string, run func(context.Context, sandbox.HostCommand) (sandbox.CommandRun, error)) *Session {
	t.Helper()
	session := neverSession(t, worker.Descriptor{Role: worker.Writing})
	session.offersSimulatorTests = true
	if list != "" {
		pattern, err := sandbox.ParseSimulatorTestPattern(list)
		if err != nil {
			t.Fatal(err)
		}
		session.SimulatorTests = &worker.SimulatorTests{Patterns: []sandbox.Pattern{pattern}}
	}
	session.runSimulatorTest = run
	return session
}

type toolReply struct {
	text    string
	success bool
}

// simulatorTestCall makes a call and returns at once with the channel its
// answer arrives on.
func simulatorTestCall(t *testing.T, session *Session, command string) <-chan toolReply {
	t.Helper()
	params, err := json.Marshal(map[string]any{
		"threadId": "thread", "turnId": "turn", "callId": "call", "tool": simulatorTestToolName,
		"arguments": map[string]string{"command": command},
	})
	if err != nil {
		t.Fatal(err)
	}
	replies := make(chan toolReply, 1)
	err = session.handleSimulatorTest(params, func(response any) error {
		var reply struct {
			ContentItems []struct{ Text string }
			Success      bool
		}
		data, _ := json.Marshal(response)
		if err := json.Unmarshal(data, &reply); err != nil || len(reply.ContentItems) != 1 {
			t.Errorf("reply %s: %v", data, err)
			return err
		}
		replies <- toolReply{reply.ContentItems[0].Text, reply.Success}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return replies
}

func answer(t *testing.T, replies <-chan toolReply) toolReply {
	t.Helper()
	select {
	case reply := <-replies:
		return reply
	case <-time.After(10 * time.Second):
		t.Fatal("no answer")
		return toolReply{}
	}
}

const listedTest = "xcodebuild test -scheme App -destination 'platform=iOS Simulator,name=iPhone 17'"

func TestSimulatorTestToolRunsAListedTestInTheSimulatorSandboxWithASlot(t *testing.T) {
	var ran sandbox.HostCommand
	session := simulatorSession(t, "xcodebuild test *", func(_ context.Context, command sandbox.HostCommand) (sandbox.CommandRun, error) {
		ran = command
		return sandbox.CommandRun{Stdout: "** TEST SUCCEEDED **\n"}, nil
	})
	var slotFor string
	released := false
	session.HeavySlotGate = func(_ context.Context, command string) (func(), error) {
		slotFor = command
		return func() { released = true }, nil
	}

	reply := answer(t, simulatorTestCall(t, session, listedTest))

	if !reply.success || !strings.Contains(reply.text, "** TEST SUCCEEDED **") || !strings.Contains(reply.text, "the iOS Simulator") ||
		!strings.Contains(reply.text, "exit code 0") {
		t.Errorf("reply = %+v", reply)
	}
	if ran.Command != listedTest || ran.Worktree != session.checkout || ran.TempDir.Path() == "" {
		t.Errorf("ran %+v", ran)
	}
	if slotFor != listedTest || !released {
		t.Errorf("slot for %q, released %t", slotFor, released)
	}
}

// A writer's test database belongs to the service's check: a simulator run
// gets neither the env file nor the localhost ports, like the worker's own
// commands (ticket 03), and keeps the network closed (ticket 02).
func TestSimulatorTestToolRunsWithoutTheTestDatabase(t *testing.T) {
	var ran sandbox.HostCommand
	session := simulatorSession(t, "xcodebuild test *", func(_ context.Context, command sandbox.HostCommand) (sandbox.CommandRun, error) {
		ran = command
		return sandbox.CommandRun{}, nil
	})
	session.host = simulatorHostAccess(worker.Descriptor{Role: worker.Writing, StartAccess: worker.StartAccess{EnvFile: "/db/test.env", AllowLocalhost: []int{5432}}})

	answer(t, simulatorTestCall(t, session, listedTest))

	if ran.Command != listedTest || ran.EnvFile != "" || len(ran.LocalhostPorts) != 0 {
		t.Errorf("ran %q with env file %q and ports %v", ran.Command, ran.EnvFile, ran.LocalhostPorts)
	}
}

func TestSimulatorTestToolRefusesWhatTheListDoesNotCoverNamingTheList(t *testing.T) {
	session := simulatorSession(t, "xcodebuild test-without-building *", func(context.Context, sandbox.HostCommand) (sandbox.CommandRun, error) {
		t.Error("a refused command ran")
		return sandbox.CommandRun{}, nil
	})
	session.SimulatorTests.Ignored = []string{"line 2: xcrun simctl boot *: never allowed"}
	for _, command := range []string{listedTest, "xcrun simctl boot A", "swift test", "xcodebuild test-without-building -scheme App"} {
		reply := answer(t, simulatorTestCall(t, session, command))
		if reply.success || !strings.Contains(reply.text, ".better-orchestrator/simulator-tests") ||
			!strings.Contains(reply.text, "`xcodebuild test-without-building *`") || !strings.Contains(reply.text, "line 2: xcrun") {
			t.Errorf("%q: reply = %+v", command, reply)
		}
	}

	withoutList := simulatorSession(t, "", nil)
	if reply := answer(t, simulatorTestCall(t, withoutList, listedTest)); reply.success || !strings.Contains(reply.text, ".better-orchestrator/simulator-tests") {
		t.Errorf("without a list: reply = %+v", reply)
	}

	withoutOption := simulatorSession(t, "xcodebuild test *", nil)
	withoutOption.offersSimulatorTests = false
	if reply := answer(t, simulatorTestCall(t, withoutOption, listedTest)); reply.success || !strings.Contains(reply.text, "unavailable") {
		t.Errorf("without the option: reply = %+v", reply)
	}
}

// The call answers outside the read loop, and the turn's cancel ends the
// wait for a slot at once.
func TestSimulatorTestToolWaitsForTheSlotOutsideTheReadLoopUntilCanceled(t *testing.T) {
	session := simulatorSession(t, "xcodebuild test *", func(context.Context, sandbox.HostCommand) (sandbox.CommandRun, error) {
		t.Error("the test ran without a slot")
		return sandbox.CommandRun{}, nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	session.turn.context = ctx
	session.HeavySlotGate = func(ctx context.Context, _ string) (func(), error) {
		<-ctx.Done()
		return func() {}, ctx.Err()
	}

	replies := simulatorTestCall(t, session, listedTest)
	select {
	case reply := <-replies:
		t.Fatalf("answered before the slot: %+v", reply)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	if reply := answer(t, replies); reply.success || !strings.Contains(reply.text, "heavy-command slot") {
		t.Errorf("reply = %+v", reply)
	}
}

func TestSimulatorTestToolReportsARunError(t *testing.T) {
	session := simulatorSession(t, "xcodebuild test *", func(context.Context, sandbox.HostCommand) (sandbox.CommandRun, error) {
		return sandbox.CommandRun{ExitCode: 65, Stderr: "Testing failed"}, errors.New("killed")
	})
	reply := answer(t, simulatorTestCall(t, session, listedTest))
	if reply.success || !strings.Contains(reply.text, "Testing failed") || !strings.Contains(reply.text, "exit code 65") {
		t.Errorf("reply = %+v", reply)
	}
}
