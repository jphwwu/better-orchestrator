package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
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
	request, err := http.NewRequest(http.MethodPost, tool.url, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range header {
		request.Header[name] = values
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
	tool, err := startGitTool(func(ctx context.Context, command string) gitOutcome {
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
	if _, body := callGitTool(t, tool, tool.token, nil, "git add .", "before"); !strings.Contains(body, gitCallBetween) || !strings.Contains(body, `"isError":true`) {
		t.Errorf("a call before the first request = %s", body)
	}
	end := tool.begin(ignoreOutcome)
	defer end()

	for name, test := range map[string]struct {
		token  string
		header http.Header
		status int
	}{
		"wrong token":        {"wrong", nil, http.StatusUnauthorized},
		"no token":           {"", nil, http.StatusUnauthorized},
		"web page":           {tool.token, http.Header{"Origin": {"https://example.com"}}, http.StatusForbidden},
		"page without a URL": {tool.token, http.Header{"Origin": {""}}, http.StatusForbidden},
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
		if status, text := postGitTool(t, tool, tool.token, nil, body); status != http.StatusOK || !strings.Contains(text, `"isError":true`) {
			t.Errorf("%s = %d %s, want an error result", name, status, text)
		}
	}
	if runs.Load() != 0 {
		t.Errorf("the broker ran %d times", runs.Load())
	}

	// The same call arrives twice, such as after a lost connection.
	for _, want := range []string{"ran git add .", gitCallRepeated} {
		if _, body := callGitTool(t, tool, tool.token, nil, "git add .", "twice"); !strings.Contains(body, want) {
			t.Errorf("answer = %s, want %q", body, want)
		}
	}
	end()
	if _, body := callGitTool(t, tool, tool.token, nil, "git add .", "after"); !strings.Contains(body, gitCallBetween) {
		t.Errorf("a call after the request = %s", body)
	}
	if runs.Load() != 1 {
		t.Errorf("the broker ran %d times, want once", runs.Load())
	}
	tool.close()
	if status, _ := callGitTool(t, tool, tool.token, nil, "git add .", "closed"); status != 0 {
		t.Errorf("a closed tool answered with status %d", status)
	}
}

// The end of a request stops the running call, refuses the one that waits for
// its turn, and waits until both are answered.
func TestEndOfARequestStopsAndAnswersItsGitCalls(t *testing.T) {
	hold := make(chan struct{})
	tool, runs := countingTool(t, hold)
	var observed atomic.Int32
	end := tool.begin(func(string, string, gitOutcome) { observed.Add(1) })
	answers := make(chan string, 2)
	for _, id := range []string{"a", "b"} {
		go func() {
			_, body := callGitTool(t, tool, tool.token, nil, "git add "+id, id)
			answers <- body
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for waiting := 0; waiting != 2; {
		tool.mu.Lock()
		waiting = len(tool.request.seen)
		tool.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("the calls did not arrive")
		}
		time.Sleep(time.Millisecond)
	}
	for runs.Load() == 0 {
		time.Sleep(time.Millisecond)
	}

	end()
	if observed.Load() != 2 {
		t.Errorf("%d calls ended with the request, want both", observed.Load())
	}
	texts := <-answers + <-answers
	if !strings.Contains(texts, "stopped") || !strings.Contains(texts, gitCallStopped) || runs.Load() != 1 {
		t.Errorf("answers = %s after %d runs", texts, runs.Load())
	}
	close(hold)
}

func TestGitCallsOfAWorkerRunOneAfterTheOther(t *testing.T) {
	var active, most atomic.Int32
	tool, err := startGitTool(func(context.Context, string) gitOutcome {
		most.Store(max(most.Load(), active.Add(1)))
		time.Sleep(20 * time.Millisecond)
		active.Add(-1)
		return gitOutcome{}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer tool.close()
	end := tool.begin(ignoreOutcome)
	done := make(chan struct{})
	for _, id := range []string{"a", "b", "c"} {
		go func() { callGitTool(t, tool, tool.token, nil, "git add .", id); done <- struct{}{} }()
	}
	for range 3 {
		<-done
	}
	end()
	if most.Load() != 1 {
		t.Errorf("%d calls ran at once", most.Load())
	}
}

func TestGitToolListsOneTool(t *testing.T) {
	tool, _ := countingTool(t, nil)
	for method, want := range map[string]string{
		"initialize": `"protocolVersion":"2025-11-25"`, "tools/list": `"name":"worktree_git"`, "server/discover": "method not found", "ping": `"result":{}`,
	} {
		status, body := postGitTool(t, tool, tool.token, nil, object{"jsonrpc": "2.0", "id": 1, "method": method, "params": object{"protocolVersion": "2025-11-25"}})
		if status != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("%s = %d %s", method, status, body)
		}
	}
	if status, _ := postGitTool(t, tool, tool.token, nil, object{"jsonrpc": "2.0", "method": "notifications/initialized"}); status != http.StatusAccepted {
		t.Errorf("a notification = status %d", status)
	}
}
