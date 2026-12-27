package tui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const demoCause = "Demo model rejected invalid input"

const demoPage = `<!DOCTYPE html>
<html>
<head>
  <title>400 Bad Request</title>
  <style>body { font-family: sans-serif; color: #333; } .box { margin: 2em }</style>
</head>
<body>
  <script>window.location = "/elsewhere"</script>
  <div class="box"><h1>400 Bad Request</h1><p>Demo model rejected invalid input</p></div>
</body>
</html>`

// codexHTTPError is the shape in which Codex reports a refused model request.
func codexHTTPError(body string) string {
	return "Codex turn failed: unexpected status 400 Bad Request: " + body +
		", url: http://127.0.0.1:8080/v1/responses, request id: req_demo"
}

func withFailure(m model, text string) model {
	request := m.data.Requests["r9"]
	request.Error = text
	m.data.Requests["r9"] = request
	return m
}

// historyText is what the history box shows, with wrapped lines joined.
func historyText(m model) string {
	g := m.geometry().history
	var lines []string
	for _, row := range screen(m)[g.y+1 : g.y+g.h-1] {
		line := strings.TrimSpace(ansi.Cut(row, g.x+2, g.x+g.w-2))
		lines = append(lines, strings.TrimSpace(strings.TrimPrefix(line, "│")))
	}
	return strings.Join(lines, " ")
}

// allHistory is every line of the conversation, also those scrolled away.
func allHistory(m model) string {
	return ansi.Strip(strings.Join(m.historyLines(m.historyArea().w).text, "\n"))
}

// Acceptance: at 80x24 and 115x32, on the main screen and the Inbox, the HTTP
// status, the cause and the actions stay visible; the HTML page is not shown
// until the user asks for it, and then as plain text.
func TestProviderHTMLErrorShowsStatusAndCauseBeforeTheRawPage(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {115, 32}} {
		for _, inbox := range []bool{false, true} {
			m := withFailure(failedWorkerModel(size[0], size[1], core.RuntimeCodex), codexHTTPError(demoPage))
			m.inboxOpen = inbox

			text := historyText(m)
			for _, want := range []string{"HTTP 400 Bad Request", demoCause, "Ctrl+R retry", "F8 restart", "F1 close", "Ctrl+T"} {
				if !strings.Contains(text, want) {
					t.Errorf("%v inbox=%t: history lacks %q:\n%s", size, inbox, want, strings.Join(screen(m), "\n"))
				}
			}
			for _, hidden := range []string{"<html", "<body", "font-family", "window.location"} {
				if all := allHistory(m); strings.Contains(all, hidden) {
					t.Errorf("%v inbox=%t: collapsed history shows %q:\n%s", size, inbox, hidden, all)
				}
			}
			if !inbox && !strings.Contains(strings.Join(screen(m), "\n"), "✕ HTTP 400") {
				t.Errorf("%v: the main list lacks the status:\n%s", size, strings.Join(screen(m), "\n"))
			}

			m = shortcut(m, tea.KeyCtrlT)
			all := allHistory(m)
			for _, want := range []string{"<!DOCTYPE html>", "font-family", "window.location", "request id: req_demo"} {
				if !strings.Contains(all, want) {
					t.Errorf("%v inbox=%t: full error lacks %q:\n%s", size, inbox, want, all)
				}
			}
			if pinned := historyText(m); !strings.Contains(pinned, demoCause) || !strings.Contains(pinned, "Ctrl+R retry") {
				t.Errorf("%v inbox=%t: the full error pushed away the summary: %s", size, inbox, pinned)
			}

			m = shortcut(m, tea.KeyCtrlT)
			if all := allHistory(m); strings.Contains(all, "font-family") {
				t.Errorf("%v inbox=%t: Ctrl+T did not collapse the error again:\n%s", size, inbox, all)
			}
		}
	}
}

// Acceptance: HTML and terminal control sequences are never executed, neither
// in the summary nor in the full error, also when written as HTML or JSON
// escapes.
func TestProviderErrorNeverReachesTheTerminalAsControlSequences(t *testing.T) {
	hostile := "\x1b]0;owned\x07\x1b]52;c;aGk=\x1b\\\x1b[2J\u202eevil\u2066\u200b\r"
	for name, text := range map[string]string{
		"page":   codexHTTPError("<html><body><p>bad " + hostile + " &#27;]0;x&#7; &#x202E;tail &lt;b&gt;</p></body></html>"),
		"json":   codexHTTPError(`{"error":{"message":"bad \u001b]0;x\u0007 \u202e tail"}}`),
		"plain":  "OpenCode failed: " + hostile,
		"header": "HTTP 500 " + hostile + " broke",
	} {
		m := withFailure(failedWorkerModel(115, 32, core.RuntimeCodex), text)
		for _, raw := range []bool{false, true} {
			if raw {
				m = shortcut(m, tea.KeyCtrlT)
			}
			shown := m.View() + strings.Join(m.historyLines(m.historyArea().w).text, "\n") + m.failureCause(m.data.Workers[0])
			for _, forbidden := range []string{"\x1b]", "\x07", "\x1b[2J", "\u202e", "\u2066", "\u200b", "\r"} {
				if strings.Contains(shown, forbidden) {
					t.Errorf("%s raw=%t: output holds %q", name, raw, forbidden)
				}
			}
		}
	}
}

// Acceptance: HTML, plain text, an empty answer and a connection error; with and
// without a reliable status. No status number, cause or login advice is made
// up, and concise messages and older entries stay as they are.
func TestFailureCauseForProviderAnswers(t *testing.T) {
	for _, test := range []struct {
		name, text, want string
	}{
		{"page with status", codexHTTPError(demoPage), "HTTP 400 Bad Request · " + demoCause},
		{"page without status", "Codex turn failed: " + demoPage, "400 Bad Request · " + demoCause},
		{"page without text", codexHTTPError("<html><head><style>p{}</style></head><body></body></html>"),
			"HTTP 400 Bad Request · no cause given"},
		{"page without text or status", "<html><body> </body></html>", "HTML response without readable text"},
		{"truncated page", "API Error: 502 <html><head><style>body { color: red", "HTTP 502 Bad Gateway · no cause given"},
		{"json", `API Error: 400 {"type":"error","error":{"type":"invalid_request_error","message":"max_tokens is too large"}}`,
			"HTTP 400 Bad Request · max_tokens is too large"},
		{"plain body", codexHTTPError(demoCause), "HTTP 400 Bad Request · " + demoCause},
		{"empty body", codexHTTPError(""), "HTTP 400 Bad Request · no cause given"},
		{"nothing recorded", "", "no cause recorded"},
		{"concise", failureCause, failureCause},
		{"older entry", "The latest attempt failed.", "The latest attempt failed."},
		{"connection", `Post "http://127.0.0.1:1/v1": dial tcp 127.0.0.1:1: connect: connection refused`,
			`Post "http://127.0.0.1:1/v1": dial tcp 127.0.0.1:1: connect: connection refused`},
		{"multi-line", "Insufficient balance\nTop up the account.", "Insufficient balance"},
		{"number that is no status", "Stopped after 500 steps", "Stopped after 500 steps"},
		{"status only inside the body", "Gateway said: <html><body>HTTP 503 upstream</body></html>", "HTTP 503 upstream"},
		{"angle brackets in text", "expected <path> argument", "expected <path> argument"},
	} {
		m := withFailure(failedWorkerModel(115, 32, core.RuntimeCodex), test.text)
		if got := m.failureCause(m.data.Workers[0]); got != test.want {
			t.Errorf("%s: cause = %q, want %q", test.name, got, test.want)
		}
		if shown := strings.ToLower(historyText(m)); strings.Contains(shown, "login") || strings.Contains(shown, "sign in") {
			t.Errorf("%s: advice to sign in was made up: %s", test.name, shown)
		}
		if !strings.Contains(historyText(m), "Ctrl+R retry") {
			t.Errorf("%s: no actions:\n%s", test.name, strings.Join(screen(m), "\n"))
		}
	}
}

// Acceptance: concise and short multi-line messages stay complete in the
// conversation; long lines and long texts are shortened with a way to the rest.
func TestOnlyNoisyErrorsAreCollapsed(t *testing.T) {
	short := "Insufficient balance\nTop up the account.\nThen retry."
	m := withFailure(failedWorkerModel(80, 24, core.RuntimeCodex), short)
	if all := allHistory(m); !strings.Contains(all, "Then retry.") || strings.Contains(all, "Ctrl+T") {
		t.Errorf("a short message was collapsed:\n%s", all)
	}

	for name, text := range map[string]string{
		"long line":  "Provider rejected the request: " + strings.Repeat("detail ", 200) + "END-MARK",
		"many lines": "Provider rejected the request" + strings.Repeat("\ntrace line", 40) + "\nEND-MARK",
	} {
		for _, size := range [][2]int{{80, 24}, {115, 32}} {
			m := withFailure(failedWorkerModel(size[0], size[1], core.RuntimeCodex), text)
			shown := historyText(m)
			for _, want := range []string{"Provider rejected the request", "Ctrl+R retry", "F1 close", "Ctrl+T"} {
				if !strings.Contains(shown, want) {
					t.Errorf("%s %v: history lacks %q:\n%s", name, size, want, strings.Join(screen(m), "\n"))
				}
			}
			if all := allHistory(m); strings.Contains(all, "END-MARK") {
				t.Errorf("%s %v: not collapsed", name, size)
			}
			if all := allHistory(shortcut(m, tea.KeyCtrlT)); !strings.Contains(all, "END-MARK") {
				t.Errorf("%s %v: Ctrl+T does not show the whole text:\n%s", name, size, all)
			}
			if m.data.Requests["r9"].Error != text {
				t.Errorf("%s: the stored error changed", name)
			}
		}
	}
}

// Acceptance: a provider error and a denied approval stay separate entries.
func TestProviderErrorStaysSeparateFromADeniedApproval(t *testing.T) {
	m := withFailure(failedWorkerModel(115, 32, core.RuntimeCodex), codexHTTPError(demoPage))
	request := m.data.Requests["r9"]
	request.Approvals = []core.Approval{{ID: "a1", State: "denied"}}
	m.data.Requests["r9"] = request
	all := allHistory(m)
	if !strings.Contains(all, "◆ Approval denied") || !strings.Contains(all, "HTTP 400 Bad Request") {
		t.Errorf("history lacks one of the two entries:\n%s", all)
	}
}

// Acceptance: only actions that exist are offered, and the warning about a
// possibly repeated write survives the summary.
func TestFailureOffersOnlyAvailableActionsAndKeepsTheWriteWarning(t *testing.T) {
	claude := withFailure(failedWorkerModel(115, 32, core.RuntimeClaudeCode), "API Error: 502 <html><body>Bad upstream</body></html>")
	if shown := strings.Join(screen(claude), "\n"); strings.Contains(shown, "F8 restart") || !strings.Contains(shown, "Ctrl+R retry") {
		t.Errorf("Claude Code has no model to restart with:\n%s", shown)
	}

	text := codexHTTPError(demoPage) + ". " + worker.UncertainWriteNote
	for _, recorded := range []bool{false, true} {
		m := withFailure(failedWorkerModel(80, 24, core.RuntimeCodex), text)
		request := m.data.Requests["r9"]
		request.UncertainWrite = recorded
		m.data.Requests["r9"] = request
		pinned := strings.Join(strings.Fields(strings.Join(m.failureLines(m.data.Workers[0], 45, 20), " ")), " ")
		all := strings.Join(strings.Fields(allHistory(m)), " ")
		for _, shown := range []string{ansi.Strip(pinned), all} {
			if !strings.Contains(shown, "may have changed files") {
				t.Errorf("recorded=%t: the write warning is gone: %s", recorded, shown)
			}
		}
	}
}

// Acceptance: a local fake provider answers 400 with an HTML page, and the same
// request then succeeds: the failure and its actions leave the screen.
func TestFakeProviderErrorAndRecovery(t *testing.T) {
	calls := 0
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, demoPage)
			return
		}
		io.WriteString(w, "Implemented.")
	}))
	defer provider.Close()

	ask := func() (int, string) {
		response, err := http.Post(provider.URL, "text/plain", strings.NewReader("Implement ticket 02."))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, string(body)
	}

	status, body := ask()
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d", status)
	}
	m := withFailure(failedWorkerModel(80, 24, core.RuntimeCodex), codexHTTPError(body))
	find(t, m, "HTTP 400")
	if !strings.Contains(historyText(m), demoCause) {
		t.Fatalf("cause missing: %s", historyText(m))
	}
	m = shortcut(m, tea.KeyCtrlR)
	m = deliver(m, retryMessage{workerID: "w9", requestID: "retry"})

	status, body = ask()
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	done := withRequests(m)
	done.Workers[0].LatestRequestID = "retry"
	done.Workers[0].RequestIDs = []string{"r9", "retry"}
	done.Workers[0].LatestActivity = "Request completed"
	done.Requests["retry"] = core.Request{Receipt: core.Receipt{RequestID: "retry", WorkerID: "w9"}, Status: "completed", Reply: body}
	m = deliver(m, snapshot(m, done))

	if shown := strings.Join(screen(m), "\n"); strings.Contains(shown, "Ctrl+R retry") || strings.Contains(shown, "Request failed") {
		t.Fatalf("failure actions stayed after the recovery:\n%s", shown)
	}
	if all := allHistory(m); !strings.Contains(all, "Implemented.") || !strings.Contains(strings.Join(strings.Fields(all), " "), demoCause) {
		t.Fatalf("history lacks the reply or the earlier failure:\n%s", all)
	}
}
