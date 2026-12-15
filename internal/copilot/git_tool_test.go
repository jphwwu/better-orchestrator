package copilot

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func shortStartup(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// postGitTool sends one message and returns the HTTP status, 0 without an
// answer, and the body.
func postGitTool(t *testing.T, tool *gitTool, token string, header http.Header, body any) (int, string) {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, tool.URL, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range header {
		request.Header[name] = values
		if name == "Host" {
			request.Host = values[0]
		}
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, ""
	}
	defer response.Body.Close()
	var text bytes.Buffer
	_, _ = text.ReadFrom(response.Body)
	return response.StatusCode, text.String()
}

func callGitTool(t *testing.T, tool *gitTool, token string, header http.Header, command, id string) (int, string) {
	t.Helper()
	return postGitTool(t, tool, token, header, object{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": object{
		"name": gitToolName, "arguments": object{"command": command}, "_meta": object{"com.github.copilot/toolCallId": id},
	}})
}

// countingTool is a tool whose broker only counts, and blocks while hold is
// open.
func countingTool(t *testing.T, hold <-chan struct{}) (*gitTool, *atomic.Int32) {
	t.Helper()
	var runs atomic.Int32
	tool, err := startGitTool(func(ctx, _ context.Context, command string) gitOutcome {
		runs.Add(1)
		if hold != nil {
			select {
			case <-hold:
			case <-ctx.Done():
				return gitOutcome{report: "stopped", exitCode: 1}
			}
		}
		return gitOutcome{report: "ran " + command}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tool.close)
	return tool, &runs
}

func ignoreOutcome(string, string, gitOutcome) {}

func TestGitToolRunsNothingForACallItMustNotTake(t *testing.T) {
	tool, runs := countingTool(t, nil)
	if _, body := callGitTool(t, tool, tool.Token, nil, "git add .", "before"); !strings.Contains(body, gitCallBetween) || !strings.Contains(body, `"isError":true`) {
		t.Errorf("a call before the first request = %s", body)
	}
	request := tool.begin(t.Context(), ignoreOutcome)

	for name, test := range map[string]struct {
		token  string
		header http.Header
		status int
	}{
		"wrong token":        {"wrong", nil, http.StatusUnauthorized},
		"no token":           {"", nil, http.StatusUnauthorized},
		"web page":           {tool.Token, http.Header{"Origin": {"https://example.com"}}, http.StatusForbidden},
		"page without a URL": {tool.Token, http.Header{"Origin": {""}}, http.StatusForbidden},
		"another host":       {tool.Token, http.Header{"Host": {"rebound.example.com"}}, http.StatusForbidden},
	} {
		if status, _ := callGitTool(t, tool, test.token, test.header, "git add .", name); status != test.status {
			t.Errorf("%s = status %d, want %d", name, status, test.status)
		}
	}

	call := func(params object) object {
		return object{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": params}
	}
	meta := object{"com.github.copilot/toolCallId": "x"}
	for name, body := range map[string]object{
		"another tool":      call(object{"name": "shell", "arguments": object{"command": "ls"}, "_meta": meta}),
		"no command":        call(object{"name": gitToolName, "arguments": object{}, "_meta": meta}),
		"further argument":  call(object{"name": gitToolName, "arguments": object{"command": "git add .", "cwd": "/"}, "_meta": meta}),
		"command of a list": call(object{"name": gitToolName, "arguments": object{"command": []string{"git"}}, "_meta": meta}),
		"no tool call ID":   call(object{"name": gitToolName, "arguments": object{"command": "git add ."}}),
	} {
		if status, text := postGitTool(t, tool, tool.Token, nil, body); status != http.StatusOK || !strings.Contains(text, `"isError":true`) {
			t.Errorf("%s = %d %s, want an error result", name, status, text)
		}
	}
	if runs.Load() != 0 {
		t.Errorf("the broker ran %d times", runs.Load())
	}

	// The same call arrives twice, such as after a lost connection.
	for _, want := range []string{"ran git add .", gitCallRepeated} {
		if _, body := callGitTool(t, tool, tool.Token, nil, "git add .", "twice"); !strings.Contains(body, want) {
			t.Errorf("answer = %s, want %q", body, want)
		}
	}
	endRequest(t, tool, request)
	if _, body := callGitTool(t, tool, tool.Token, nil, "git add .", "after"); !strings.Contains(body, gitCallBetween) {
		t.Errorf("a call after the request = %s", body)
	}
	// No call runs again in a later request, whether it ran or not.
	next := tool.begin(t.Context(), ignoreOutcome)
	for _, id := range []string{"twice", "before", "after"} {
		if _, body := callGitTool(t, tool, tool.Token, nil, "git add .", id); !strings.Contains(body, gitCallRepeated) {
			t.Errorf("the call %q in the next request = %s", id, body)
		}
	}
	endRequest(t, tool, next)
	if runs.Load() != 1 {
		t.Errorf("the broker ran %d times, want once", runs.Load())
	}
	tool.close()
	if status, _ := callGitTool(t, tool, tool.Token, nil, "git add .", "closed"); status != 0 {
		t.Errorf("a closed tool answered with status %d", status)
	}
}

// endRequest ends a request whose calls may finish.
func endRequest(t *testing.T, tool *gitTool, request *gitToolRequest) {
	t.Helper()
	if !tool.end(request) {
		t.Error("the calls of the request did not end")
	}
}

// waitForCalls waits until count calls of the running request arrived.
func waitForCalls(t *testing.T, tool *gitTool, count int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for waiting := 0; waiting != count; time.Sleep(time.Millisecond) {
		tool.mu.Lock()
		waiting = tool.request.open
		tool.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatalf("%d calls arrived, want %d", waiting, count)
		}
	}
}

func shorten(t *testing.T, limit *time.Duration, to time.Duration) {
	t.Helper()
	before := *limit
	*limit = to
	t.Cleanup(func() { *limit = before })
}

// rawCall opens a connection and sends a call up to the last bytes of its
// body, which it returns.
func rawCall(t *testing.T, tool *gitTool, id string, further int) (net.Conn, string) {
	t.Helper()
	body, _ := json.Marshal(object{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": object{
		"name": gitToolName, "arguments": object{"command": "git add ."}, "_meta": object{"com.github.copilot/toolCallId": id},
	}})
	connection, err := net.Dial("tcp", tool.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	_, err = fmt.Fprintf(connection, "POST /mcp HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\n\r\n%s",
		tool.Host, tool.Token, len(body)+further, body[:len(body)-1])
	if err != nil {
		t.Fatal(err)
	}
	return connection, string(body[len(body)-1:])
}

// slowBody is the body of a message that arrives only once the test lets it.
type slowBody struct {
	reached, release chan struct{}
	io.Reader
}

func (b *slowBody) Read(data []byte) (int, error) {
	select {
	case <-b.reached:
	default:
		close(b.reached)
	}
	<-b.release
	return b.Reader.Read(data)
}

// The head of a call arrives between two requests or in the earlier one, and
// its body during the later one, to which it does not belong.
func TestGitCallDoesNotRunInARequestThatStartedAfterItArrived(t *testing.T) {
	for _, duringEarlier := range []bool{false, true} {
		var runs atomic.Int32
		tool := newGitTool(func(context.Context, context.Context, string) gitOutcome {
			runs.Add(1)
			return gitOutcome{}
		})
		tool.Host, tool.Token = "example.com", "worker"
		var earlier *gitToolRequest
		if duringEarlier {
			earlier = tool.begin(t.Context(), ignoreOutcome)
		}
		data, _ := json.Marshal(object{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": object{
			"name": gitToolName, "arguments": object{"command": "git add ."}, "_meta": object{"com.github.copilot/toolCallId": "late"},
		}})
		body := &slowBody{reached: make(chan struct{}), release: make(chan struct{}), Reader: bytes.NewReader(data)}
		call := httptest.NewRequest(http.MethodPost, "/mcp", body)
		call.Header.Set("Authorization", "Bearer "+tool.Token)
		answer, done := httptest.NewRecorder(), make(chan struct{})
		go func() { tool.ServeHTTP(answer, call); close(done) }()
		<-body.reached
		endRequest(t, tool, earlier)
		later := tool.begin(t.Context(), ignoreOutcome)
		close(body.release)
		<-done
		if !strings.Contains(answer.Body.String(), gitCallBetween) || runs.Load() != 0 {
			t.Errorf("arrived during the earlier request %v: answer = %s after %d runs", duringEarlier, answer.Body, runs.Load())
		}
		endRequest(t, tool, later)
	}
}

// A body that stops or goes on after the message runs nothing, and neither
// holds up the end of the request.
func TestGitToolRunsNothingForAnUnfinishedMessage(t *testing.T) {
	shorten(t, &defaultGitToolLimits.read, 200*time.Millisecond)
	tool, runs := countingTool(t, nil)
	request := tool.begin(t.Context(), ignoreOutcome)
	stalled, _ := rawCall(t, tool, "stalled", 0)
	// A whole message, and the announcement of more.
	announced, rest := rawCall(t, tool, "announced", 100)
	_, _ = announced.Write([]byte(rest))
	for name, connection := range map[string]net.Conn{"stalled": stalled, "announced": announced} {
		_ = connection.SetReadDeadline(time.Now().Add(5 * time.Second))
		answer, err := io.ReadAll(connection)
		if err != nil || strings.Contains(string(answer), "ran git add") {
			t.Errorf("%s: answer = %q, %v", name, answer, err)
		}
	}
	trailing, rest := rawCall(t, tool, "trailing", 2)
	_, _ = trailing.Write([]byte(rest + "{}"))
	if response, err := http.ReadResponse(bufio.NewReader(trailing), nil); err != nil {
		t.Error(err)
	} else if answer, _ := io.ReadAll(response.Body); !strings.Contains(string(answer), "parse error") {
		t.Errorf("a second message in the body = %s", answer)
	}
	endRequest(t, tool, request)
	if runs.Load() != 0 {
		t.Errorf("the broker ran %d times", runs.Load())
	}
}

// The limits are for the messages, not for the command between them.
func TestGitCallMayTakeLongerThanTheLimitsOfItsMessages(t *testing.T) {
	shorten(t, &defaultGitToolLimits.read, 100*time.Millisecond)
	shorten(t, &defaultGitToolLimits.write, 100*time.Millisecond)
	tool, err := startGitTool(func(ctx, _ context.Context, command string) gitOutcome {
		time.Sleep(600 * time.Millisecond)
		return gitOutcome{report: fmt.Sprint("ran, stopped: ", ctx.Err())}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer tool.close()
	request := tool.begin(t.Context(), ignoreOutcome)
	// Both calls use one connection, which keeps the limits of the first.
	for _, id := range []string{"a", "b"} {
		if _, body := callGitTool(t, tool, tool.Token, nil, "git add .", id); !strings.Contains(body, "ran, stopped: ") || !strings.Contains(body, "nil") {
			t.Errorf("answer = %q", body)
		}
	}
	// Nor does a call that waits behind a long one count as given up.
	answers := make(chan string, 2)
	for _, id := range []string{"c", "d"} {
		go func() { _, body := callGitTool(t, tool, tool.Token, nil, "git add .", id); answers <- body }()
	}
	for range 2 {
		if body := <-answers; !strings.Contains(body, "ran, stopped: ") {
			t.Errorf("answer = %q", body)
		}
	}
	endRequest(t, tool, request)
}

// A call Copilot gave up while it waited for its turn does not run.
func TestGitCallThatWasGivenUpInTheQueueDoesNotRun(t *testing.T) {
	hold := make(chan struct{})
	tool, runs := countingTool(t, hold)
	request := tool.begin(t.Context(), ignoreOutcome)
	first := make(chan struct{})
	go func() { callGitTool(t, tool, tool.Token, nil, "git add a", "a"); close(first) }()
	for runs.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	connection, rest := rawCall(t, tool, "b", 0)
	_, _ = connection.Write([]byte(rest))
	waitForCalls(t, tool, 2)
	_ = connection.Close()
	// The server notices the end of the connection on its own.
	time.Sleep(200 * time.Millisecond)
	close(hold)
	<-first
	endRequest(t, tool, request)
	if runs.Load() != 1 {
		t.Errorf("the broker ran %d times, want the first call only", runs.Load())
	}
}

// Neither a peer that takes no answer nor a command that ignores its end
// holds up the end of a request for good.
func TestEndOfARequestNeverWaitsWithoutABound(t *testing.T) {
	shorten(t, &defaultGitToolLimits.write, 200*time.Millisecond)
	shorten(t, &defaultGitToolLimits.finish, 5*time.Second)
	shorten(t, &defaultGitToolLimits.stop, 200*time.Millisecond)
	large, err := startGitTool(func(context.Context, context.Context, string) gitOutcome {
		return gitOutcome{report: strings.Repeat("x", 64<<20)}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer large.close()
	request := large.begin(t.Context(), ignoreOutcome)
	connection, rest := rawCall(t, large, "deaf", 0)
	_, _ = connection.Write([]byte(rest))
	waitForCalls(t, large, 1)
	started := time.Now()
	endRequest(t, large, request)
	if took := time.Since(started); took > 4*time.Second {
		t.Errorf("a peer that takes no answer held up the end for %s", took)
	}

	shorten(t, &defaultGitToolLimits.finish, 200*time.Millisecond)
	release := make(chan struct{})
	stubborn, err := startGitTool(func(context.Context, context.Context, string) gitOutcome { <-release; return gitOutcome{} })
	if err != nil {
		t.Fatal(err)
	}
	defer stubborn.close()
	finish := sync.OnceFunc(func() { close(release) })
	defer finish()
	request = stubborn.begin(t.Context(), ignoreOutcome)
	go callGitTool(t, stubborn, stubborn.Token, nil, "git add .", "stubborn")
	waitForCalls(t, stubborn, 1)
	if stubborn.end(request) || !stubborn.stillRuns() {
		t.Error("a command that still runs counts as ended")
	}
	finish()
	for deadline := time.Now().Add(5 * time.Second); stubborn.stillRuns(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("a command that ended counts as running")
		}
	}
}

// A cancel closes the tool before Copilot learns of it.
func TestCancelAdmitsNoGitCallOnceItIsOnItsWay(t *testing.T) {
	tool, _ := countingTool(t, nil)
	connection := &connection{}
	session := &Session{conn: connection, gitTool: tool}
	turn := &turn{session: session, gitCalls: tool.begin(t.Context(), ignoreOutcome)}
	// The test holds the write of session/cancel.
	connection.killed.Store(true)
	connection.sendMu.Lock()
	done := make(chan struct{})
	go func() { turn.cancel(); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for !turn.isCanceled() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if _, body := callGitTool(t, tool, tool.Token, nil, "git add .", "late"); !strings.Contains(body, gitCallBetween) {
		t.Errorf("a call during the cancel = %s", body)
	}
	connection.sendMu.Unlock()
	<-done
}

// A connection of another session says nothing about this one.
func TestGitToolStatusCountsForItsSessionOnly(t *testing.T) {
	tool, _ := countingTool(t, nil)
	messages := make(chan message, 1)
	session := &Session{sessionID: "mine", gitTool: tool, conn: &connection{messages: messages}}
	status := func(id string) message {
		params, _ := json.Marshal(object{"sessionId": id, "type": mcpStatusEvent, "data": object{"serverName": gitToolServer, "status": "connected"}})
		return message{Method: sessionEventMethod, Params: params}
	}
	session.opening(status("other"))
	startup, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := session.awaitGitTool(startup); err == nil {
		t.Error("the connection of another session counts")
	}
	messages <- status("mine")
	if err := session.awaitGitTool(t.Context()); err != nil {
		t.Error(err)
	}
}

// A cancel lets the running call finish within a bound and stops it then. The
// one that waits for its turn never runs, and the request ends once both are
// answered.
func TestCancelLetsTheRunningGitCallFinishWithinABound(t *testing.T) {
	shorten(t, &defaultGitToolLimits.canceled, 300*time.Millisecond)
	for name, test := range map[string]struct {
		finishes bool
		want     string
	}{
		"finishes":   {true, "ran git add "},
		"is stopped": {false, "stopped"},
	} {
		t.Run(name, func(t *testing.T) {
			hold := make(chan struct{})
			release := sync.OnceFunc(func() { close(hold) })
			defer release()
			tool, runs := countingTool(t, hold)
			canceled, cancel := context.WithCancel(t.Context())
			var observed atomic.Int32
			request := tool.begin(canceled, func(string, string, gitOutcome) { observed.Add(1) })
			answers := make(chan string, 2)
			for _, id := range []string{"a", "b"} {
				go func() {
					_, body := callGitTool(t, tool, tool.Token, nil, "git add "+id, id)
					answers <- body
				}()
			}
			waitForCalls(t, tool, 2)
			for runs.Load() == 0 {
				time.Sleep(time.Millisecond)
			}

			cancel()
			if test.finishes {
				time.AfterFunc(50*time.Millisecond, release)
			}
			started := time.Now()
			if !tool.end(request) || observed.Load() != 2 || tool.stillRuns() {
				t.Errorf("%d calls ended with the request, want both", observed.Load())
			}
			if took := time.Since(started); took > 2*time.Second {
				t.Errorf("the end took %s", took)
			}
			texts := <-answers + <-answers
			if !strings.Contains(texts, test.want) || !strings.Contains(texts, gitCallStopped) || runs.Load() != 1 {
				t.Errorf("answers = %s after %d runs", texts, runs.Load())
			}
		})
	}
}

func TestGitCallsOfAWorkerRunOneAfterTheOther(t *testing.T) {
	var active, most atomic.Int32
	tool, err := startGitTool(func(context.Context, context.Context, string) gitOutcome {
		most.Store(max(most.Load(), active.Add(1)))
		time.Sleep(20 * time.Millisecond)
		active.Add(-1)
		return gitOutcome{}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer tool.close()
	request := tool.begin(t.Context(), ignoreOutcome)
	done := make(chan struct{})
	for _, id := range []string{"a", "b", "c"} {
		go func() { callGitTool(t, tool, tool.Token, nil, "git add .", id); done <- struct{}{} }()
	}
	for range 3 {
		<-done
	}
	endRequest(t, tool, request)
	if most.Load() != 1 {
		t.Errorf("%d calls ran at once", most.Load())
	}
}

func TestGitToolListsOneTool(t *testing.T) {
	tool, _ := countingTool(t, nil)
	for method, want := range map[string]string{
		"initialize": `"protocolVersion":"2025-11-25"`, "tools/list": `"name":"worktree_git"`, "server/discover": "method not found", "ping": `"result":{}`,
	} {
		status, body := postGitTool(t, tool, tool.Token, nil, object{"jsonrpc": "2.0", "id": 1, "method": method, "params": object{"protocolVersion": "2025-11-25"}})
		if status != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("%s = %d %s", method, status, body)
		}
	}
	if status, _ := postGitTool(t, tool, tool.Token, nil, object{"jsonrpc": "2.0", "method": "notifications/initialized"}); status != http.StatusAccepted {
		t.Errorf("a notification = status %d", status)
	}
}

func TestGitToolBindsConcurrentCallsAndRefusesIncompleteBodies(t *testing.T) {
	const call = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"worktree_git","arguments":{"command":"git add ."},"_meta":{"com.github.copilot/toolCallId":"once"}}}`
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var runs atomic.Int32
			tool := newGitTool(func(context.Context, context.Context, string) gitOutcome {
				runs.Add(1)
				return gitOutcome{report: name}
			})
			tool.Host, tool.Token = "example.com", name
			request := tool.begin(t.Context(), ignoreOutcome)
			post := func(body string) string {
				req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+name)
				w := httptest.NewRecorder()
				tool.ServeHTTP(w, req)
				return w.Body.String()
			}
			for _, invalid := range []string{call[:len(call)-1], call + "{}"} {
				if answer := post(invalid); !strings.Contains(answer, "parse error") || runs.Load() != 0 {
					t.Fatalf("invalid message ran: %s", answer)
				}
			}
			replies := make(chan string, 2)
			for range 2 {
				go func() { replies <- post(call) }()
			}
			var answers string
			for range 2 {
				select {
				case answer := <-replies:
					answers += answer
				case <-time.After(time.Second):
					t.Fatal("the Git tool did not answer")
				}
			}
			if runs.Load() != 1 || strings.Count(answers, `"text":"`+name+`"`) != 1 || strings.Count(answers, gitCallRepeated) != 1 {
				t.Errorf("duplicate call ran %d times, answers %s", runs.Load(), answers)
			}
			endRequest(t, tool, request)
		})
	}
}

func TestGitToolCancellationStopsOnlyAfterTheRunningStepsGracePeriod(t *testing.T) {
	started := make(chan struct{})
	var runs atomic.Int32
	tool := newGitTool(func(ctx, next context.Context, command string) gitOutcome {
		if runs.Add(1) != 1 {
			t.Error("a second step started after cancellation")
			return gitOutcome{}
		}
		close(started)
		<-next.Done()
		<-ctx.Done()
		return gitOutcome{report: "running step stopped", exitCode: 1}
	})
	tool.limits.canceled = 50 * time.Millisecond
	tool.Host, tool.Token = "example.com", "worker"
	stop, cancel := context.WithCancel(t.Context())
	defer cancel()
	request := tool.begin(stop, ignoreOutcome)
	replies := make(chan string, 2)
	post := func(id string) {
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"worktree_git","arguments":{"command":"git add ."},"_meta":{"com.github.copilot/toolCallId":%q}}}`, id)
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer worker")
		w := httptest.NewRecorder()
		tool.ServeHTTP(w, req)
		replies <- w.Body.String()
	}
	go post("running")
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("the first Git step never started")
	}
	go post("waiting")
	waitForCalls(t, tool, 2)
	start := time.Now()
	cancel()
	endRequest(t, tool, request)
	if elapsed := time.Since(start); elapsed < tool.limits.canceled || elapsed > 2*time.Second {
		t.Errorf("the Git step stopped after %s, expected the configured grace period", elapsed)
	}
	answers := <-replies + <-replies
	if !strings.Contains(answers, "running step stopped") || !strings.Contains(answers, gitCallStopped) || runs.Load() != 1 {
		t.Errorf("canceled calls = %s, runs = %d", answers, runs.Load())
	}
}
