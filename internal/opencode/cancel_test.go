//go:build darwin

package opencode

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

// cancelFixture is a scripted OpenCode whose first prompt runs until it is
// canceled. What it does with session/cancel depends on mode:
//   - keep answers the prompt with stopReason cancelled after a late update
//     of the canceled turn, like OpenCode 2.4.6 and 2.5.1;
//   - permission asks for a permission first, then answers cancelled;
//   - held asks for a permission while the first prompt runs (HELD), which
//     the session holds open, and answers the cancel like keep, without the
//     late update;
//   - ignore never answers;
//   - exit ends the process.
//
// Every other prompt gets the reply "Second." and every line the fixture
// reads goes to log.
type cancelFixture struct {
	session *Session
	log     string
	process *exec.Cmd
	// ready, when set, is closed once the first prompt is in the state the
	// test cancels it in; otherwise Working. in the reply is enough.
	ready chan struct{}
}

func newCancelFixture(t *testing.T, mode string) *cancelFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	chunk := func(text string) string {
		return `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"` + text + `"}}}}`
	}
	log := filepath.Join(t.TempDir(), "received")
	process := exec.CommandContext(ctx, "/bin/sh", "-c", `
first=""
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$LOG"
  id=$(printf '%s' "$line" | sed -n 's/^.*"id":\([0-9][0-9]*\).*$/\1/p')
  case "$line" in
  *'"session/cancel"'*)
    case "$MODE" in
    keep)
      printf '%s\n' "$LATE"
      printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"cancelled"}}\n' "$first";;
    held)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"cancelled"}}\n' "$first";;
    permission)
      printf '{"jsonrpc":"2.0","id":"perm-1","method":"session/request_permission","params":{"sessionId":"session-1","toolCall":{"toolCallId":"late","name":"shell","kind":"execute","status":"pending","rawInput":{"command":"touch late"}},"options":[{"kind":"allow_once","optionId":"once"},{"kind":"reject_once","optionId":"reject"}]}}\n'
      IFS= read -r answer
      printf '%s\n' "$answer" >> "$LOG"
      printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"cancelled"}}\n' "$first";;
    exit)
      exit 0;;
    esac;;
  *'"session/prompt"'*'First request.'*)
    first=$id
    printf '%s\n' "$WORKING"
    if [ "$MODE" = held ]; then printf '%s\n' "$HELD"; fi;;
  *'"session/prompt"'*)
    printf '%s\n' "$SECOND"
    printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}\n' "$id";;
  esac
done
`)
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The held permission is a shell command in the checkout, shown running
	// first, the way OpenCode asks for one.
	call := `{"toolCallId":"held","title":"touch held","name":"shell","kind":"execute","status":"%s","rawInput":{"command":"touch held","cwd":"` + checkout + `"}}`
	held := `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":` +
		strings.Replace(fmt.Sprintf(call, "in_progress"), "{", `{"sessionUpdate":"tool_call_update",`, 1) + "}}\n" +
		`{"jsonrpc":"2.0","id":"perm-held","method":"session/request_permission","params":{"sessionId":"session-1","toolCall":` + fmt.Sprintf(call, "pending") +
		`,"options":[{"kind":"allow_once","optionId":"once"},{"kind":"reject_once","optionId":"reject"}]}}`
	process.Env = append(process.Environ(), "MODE="+mode, "LOG="+log, "HELD="+held,
		"WORKING="+chunk("Working."), "LATE="+chunk(" Late."), "SECOND="+chunk("Second."))
	session, err := startProcess(ctx, process, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	session.sessionID, session.checkout = "session-1", checkout
	return &cancelFixture{session: session, log: log, process: process}
}

// cancelFirstPrompt runs the first prompt, cancels it once OpenCode works
// on it and returns what Run returned and how long Run took after the
// cancel.
func (f *cancelFixture) cancelFirstPrompt(t *testing.T) (string, error, time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	working := make(chan struct{})
	var once sync.Once
	type outcome struct {
		reply string
		err   error
	}
	done := make(chan outcome, 1)
	go func() {
		reply, err := f.session.Run(ctx, "First request.", func(runtime.ToolUpdate) {}, func(text string) {
			if strings.Contains(text, "Working.") {
				once.Do(func() { close(working) })
			}
		})
		done <- outcome{reply, err}
	}()

	select {
	case <-working:
	case <-time.After(5 * time.Second):
		t.Fatal("the fixture did not start the first prompt")
	}
	if f.ready != nil {
		select {
		case <-f.ready:
		case <-time.After(5 * time.Second):
			t.Fatal("the first prompt did not get ready for the cancel")
		}
	}
	canceled := time.Now()
	cancel()
	select {
	case result := <-done:
		return result.reply, result.err, time.Since(canceled)
	case <-time.After(10 * time.Second):
		t.Fatal("the canceled prompt did not return")
		return "", nil, 0
	}
}

func (f *cancelFixture) received(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(f.log)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestCancelKeepsTheSessionForTheNextPrompt(t *testing.T) {
	f := newCancelFixture(t, "keep")

	reply, err, _ := f.cancelFirstPrompt(t)
	if err != nil {
		t.Fatalf("canceled prompt = %v", err)
	}
	// The update OpenCode sent before it answered the canceled prompt
	// belongs to the canceled request.
	if reply != "Working. Late." {
		t.Errorf("canceled reply = %q, want the late update in it", reply)
	}
	if !f.session.Reusable() {
		t.Fatal("a cancel that OpenCode answered must keep the session")
	}
	if err := f.session.StopBackgroundTerminals(); err != nil || !f.session.Reusable() {
		t.Fatalf("stopping the canceled turn's work ended the kept session: %v", err)
	}

	second, err := f.session.Run(t.Context(), "Second request.", func(runtime.ToolUpdate) {}, func(string) {})
	if err != nil || second != "Second." {
		t.Fatalf("follow-up = %q, %v; want it to run in the same process", second, err)
	}
	received := f.received(t)
	if strings.Index(received, "session/cancel") > strings.Index(received, "Second request.") {
		t.Errorf("the follow-up went out before the cancel:\n%s", received)
	}
	if f.session.StopEndedSession() != "" {
		t.Errorf("a kept session reports %q", f.session.StopEndedSession())
	}
}

func TestPermissionRequestAfterTheCancelIsAnsweredCancelled(t *testing.T) {
	f := newCancelFixture(t, "permission")
	f.session.private = true
	var asked []runtime.Operation
	f.session.Approvals = &runtime.ApprovalObserver{
		Pending: func(_ string, operation runtime.Operation, _ func(runtime.Decision) error) {
			asked = append(asked, operation)
		},
		Resolved: func(string) {}, Changed: func(string) {}, Completed: func(string, string, *int) {},
	}

	if _, err, _ := f.cancelFirstPrompt(t); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.received(t), `"id":"perm-1","result":{"outcome":{"outcome":"cancelled"}}`) {
		t.Fatalf("the late permission request was not answered cancelled:\n%s", f.received(t))
	}
	if len(asked) != 0 || !f.session.Reusable() {
		t.Fatalf("asked %+v, reusable %v", asked, f.session.Reusable())
	}
}

// A permission request that waits for Better Orchestrator's answer when the
// request is canceled is answered cancelled, as ACP asks, and not dropped
// with the canceled request's context. While it waits, the session reports
// it open; the cancel's answer closes it.
func TestPermissionHeldAtTheCancelIsAnsweredCancelled(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	f := newCancelFixture(t, "held")
	f.session.private = true
	f.ready = make(chan struct{})
	f.session.Approvals = &runtime.ApprovalObserver{
		// Nobody decides: the permission stays open until the cancel.
		Pending:  func(string, runtime.Operation, func(runtime.Decision) error) { close(f.ready) },
		Resolved: func(string) {}, Changed: func(string) {}, Completed: func(string, string, *int) {},
	}
	var mu sync.Mutex
	var observed []string
	f.session.ObservePermission = func(callbackID, tool string, open bool) {
		mu.Lock()
		defer mu.Unlock()
		observed = append(observed, fmt.Sprintf("%s %q open=%t", callbackID, tool, open))
	}

	if _, err, _ := f.cancelFirstPrompt(t); err != nil {
		t.Fatal(err)
	}

	received := f.received(t)
	answer := strings.Index(received, `"id":"perm-held","result":{"outcome":{"outcome":"cancelled"}}`)
	if answer < 0 || answer > strings.Index(received, "session/cancel") {
		t.Fatalf("the held permission request was not answered cancelled before session/cancel:\n%s", received)
	}
	if strings.Contains(logged.String(), "could not answer a permission request") {
		t.Errorf("service log = %q", logged.String())
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{`"perm-held" "touch held" open=true`, `"perm-held" "touch held" open=false`}
	if !slices.Equal(observed, want) {
		t.Errorf("observed permissions = %q, want %q", observed, want)
	}
	if !f.session.Reusable() {
		t.Fatal("a cancel that OpenCode answered must keep the session")
	}
}

func TestCancelThatOpenCodeDoesNotAnswerEndsTheProcess(t *testing.T) {
	limit := cancelAnswerLimit
	cancelAnswerLimit = 200 * time.Millisecond
	t.Cleanup(func() { cancelAnswerLimit = limit })
	f := newCancelFixture(t, "ignore")

	_, err, took := f.cancelFirstPrompt(t)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-f.session.stopped:
	default:
		t.Fatal("an unanswered cancel must end the process before Run returns")
	}
	if f.session.Reusable() {
		t.Fatal("the session of an ended process must not be reused")
	}
	if took > 3*time.Second {
		t.Errorf("Run took %s after the cancel", took)
	}
	// Better Orchestrator ended the process, not OpenCode.
	if reason := f.session.StopEndedSession(); reason != "" {
		t.Errorf("stop ended session = %q", reason)
	}
}

func TestOpenCodeThatExitsOnCancelIsDetected(t *testing.T) {
	f := newCancelFixture(t, "exit")

	if _, err, _ := f.cancelFirstPrompt(t); err != nil {
		t.Fatal(err)
	}
	if f.session.Reusable() {
		t.Fatal("a session whose process ended must not be reused")
	}
	if reason := f.session.StopEndedSession(); !strings.Contains(reason, "ended its process after session/cancel") {
		t.Fatalf("stop ended session = %q, want what was observed", reason)
	}
}

// After a cancel the request's end still ends every process the worker
// started, but the kept OpenCode process, recorded at the first request,
// stays for the next one.
func TestEndingTheWorkersProcessesKeepsTheKeptOpenCode(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writable, protected := filepath.Join(root, "writable"), filepath.Join(root, "protected")
	for _, dir := range []string{writable, protected} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	marker, err := sandbox.NewProcessMarker(writable, protected)
	if err != nil {
		t.Fatal(err)
	}
	profile := `(version 1)(allow default)(deny file-write*)(allow file-write* (subpath "` + writable + `"))`
	start := func() *exec.Cmd {
		t.Helper()
		process := exec.Command("/usr/bin/sandbox-exec", "-p", profile, "/bin/sleep", "60")
		if err := process.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = process.Process.Kill(); _ = process.Wait() })
		return process
	}

	openCode := start()
	session := &Session{processes: &marker, process: openCode}
	session.recordOwnProcesses()
	command := start()
	exited := make(chan struct{})
	go func() { _ = command.Wait(); close(exited) }()

	if err := session.EndWorkerProcesses(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker's command still runs")
	}
	if err := syscall.Kill(openCode.Process.Pid, 0); err != nil {
		t.Fatalf("the kept OpenCode process was ended: %v", err)
	}
}

// A call of the shell tool that OpenCode made in the canceled turn and that
// still waits for the event loop when the cancel ends belongs to no later
// request: the follow-up refuses it, and its command never runs.
func TestShellToolCallOfACanceledTurnDoesNotRunInTheFollowUp(t *testing.T) {
	f := newCancelFixture(t, "keep")
	checkout := sandboxtest.HostTempDir(t)
	hostDirs, err := sandbox.NewHostDirs(sandboxtest.HostTempDir(t), "better-orchestrator-opencode-host-")
	if err != nil {
		t.Fatal(err)
	}
	f.session.checkout = checkout
	f.session.hostDirs = hostDirs
	f.session.shellScope = shellScope(WorkerPolicy{Checkout: checkout}, os.Environ(), t.TempDir(), hostDirs.Temp.Path(), hostDirs.Cache.Path())
	tool, err := startShellTool()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tool.Close)
	tool.setSession(f.session.sessionID)
	f.session.shellTool = tool

	if _, err, _ := f.cancelFirstPrompt(t); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(checkout, "late")
	answered := make(chan shellToolReply, 1)
	go func() {
		reply, err := postShellTool(t.Context(), tool, tool.Token,
			shellToolCallMessage(f.session.sessionID, map[string]any{"command": "touch " + marker}))
		if err != nil {
			t.Error(err)
		}
		answered <- reply
	}()
	// The call reached the tool but not the event loop: hand it back so it
	// waits on the tool's channel when the follow-up starts.
	var pending shellToolCall
	select {
	case pending = <-tool.calls:
	case <-time.After(5 * time.Second):
		t.Fatal("the late call did not reach the tool")
	}
	go func() { tool.calls <- pending }()

	second, err := f.session.Run(t.Context(), "Second request.", func(runtime.ToolUpdate) {}, func(string) {})
	if err != nil || second != "Second." {
		t.Fatalf("follow-up = %q, %v", second, err)
	}
	select {
	case reply := <-answered:
		if !reply.result.IsError || !strings.Contains(reply.text(), "earlier request") {
			t.Fatalf("the late call got %+v %q, want a refusal naming the earlier request", reply.err, reply.text())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the follow-up did not answer the late call")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the canceled turn's command ran: %v", err)
	}
}
