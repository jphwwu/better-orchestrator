package tui

import (
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// serviceRecorder is a session's user socket that answers every request and
// remembers what it was asked.
type serviceRecorder struct {
	mu       sync.Mutex
	requests []string
	bodies   []string
}

// sentBodies are the bodies of the requests, in the order of sent.
func (r *serviceRecorder) sentBodies() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.bodies)
}

func (r *serviceRecorder) sent() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.requests)
}

// recordingClient is a real client of a session whose service records the
// requests. The socket path has to stay short, so it lives in a temporary
// directory of its own.
func recordingClient(t *testing.T) (*local.Client, *serviceRecorder) {
	t.Helper()
	recorder := &serviceRecorder{}
	client := userSocketClient(t, http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		recorder.mu.Lock()
		body, _ := io.ReadAll(request.Body)
		recorder.requests = append(recorder.requests, request.Method+" "+request.URL.Path)
		recorder.bodies = append(recorder.bodies, string(body))
		recorder.mu.Unlock()
		w.Write([]byte("{}"))
	}))
	return client, recorder
}

func userSocketClient(t *testing.T, handler http.Handler) *local.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "bo-tui")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "tui.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}

	server := &http.Server{Handler: handler}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })

	return local.UserClientFor(local.SessionInfo{StateDir: dir})
}

// testClock is a clock the test moves by hand.
type testClock struct{ now time.Time }

func (c *testClock) time() time.Time { return c.now }

func (c *testClock) advance(d time.Duration) { c.now = c.now.Add(d) }

var inboxStart = time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)

func shortApproval(id string, sequence uint64) core.Approval {
	return core.Approval{ID: id, State: "pending", Sequence: sequence, RequestedAt: inboxStart.Add(-time.Duration(10-sequence) * time.Minute),
		Operation: codex.Operation{Kind: "command", Command: "go test ./...", Cwd: "/src/api", Purpose: "Run the tests",
			Rights: "Run once", Grant: "go test *", GrantRights: "Later matching commands run without asking"}}
}

// approvalModel is the test model with one approval for each given worker
// index, on the request "r2" of w1 and "r3" of w2.
func approvalModel(width, height int, approvals map[string][]core.Approval) (model, *testClock) {
	clock := &testClock{now: inboxStart}
	m := testModel(width, height)
	m.clock = clock.time
	for requestID, list := range approvals {
		request := m.data.Requests[requestID]
		request.Approvals = list
		m.data.Requests[requestID] = request
		for index := range m.data.Workers {
			if slices.Contains(m.data.Workers[index].RequestIDs, requestID) {
				m.data.Workers[index].Status = "awaiting approval"
			}
		}
	}

	return m, clock
}

// openInbox opens the Inbox with its key, a second after the model's start.
func openInbox(t *testing.T, m model, clock *testClock) model {
	t.Helper()
	clock.advance(time.Second)
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlL})
	m = next.(model)
	if !m.inboxOpen {
		t.Fatal("Ctrl+L did not open the Inbox")
	}

	return m
}

// run sends the key and delivers what its command returns.
func run(m model, msg tea.Msg) (model, bool) {
	next, cmd := m.Update(msg)
	if cmd == nil {
		return next.(model), false
	}

	next, _ = next.Update(cmd())
	return next.(model), true
}

func letter(key string) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
}

func withoutSettings(t *testing.T) {
	t.Helper()
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", filepath.Join(t.TempDir(), "state"))
}

func TestF4OnTheInboxOpensTheReviewWhoseKeysDecide(t *testing.T) {
	withoutSettings(t)
	m, clock := approvalModel(120, 60, map[string][]core.Approval{"r2": {shortApproval("approval_1", 1)}})
	client, service := recordingClient(t)
	m.client = client
	m = openInbox(t, m, clock)
	find(t, m, "F4 review")
	if text := strings.Join(screen(m), "\n"); strings.Contains(text, "Allow once") {
		t.Fatalf("the card offers a decision:\n%s", text)
	}

	m, _ = run(m, tea.KeyMsg{Type: tea.KeyF4})
	find(t, m, "Review approval")
	if _, sent := run(m, letter("d")); !sent || !slices.Equal(service.sent(), []string{"POST /workers/w1/requests/r2/approvals/approval_1/deny"}) {
		t.Fatalf("d in the review sent %q", service.sent())
	}
}

func maps(requests map[string]core.Request) map[string]core.Request {
	copied := make(map[string]core.Request, len(requests))
	for id, request := range requests {
		copied[id] = request
	}
	return copied
}

func TestInboxCardThatDoesNotShowTheWholeStepOffersTheReview(t *testing.T) {
	withoutSettings(t)
	long := shortApproval("approval_1", 1)
	long.Command = strings.Repeat("go test ./internal/... -run TestSomethingLong ", 60)
	m, clock := approvalModel(80, 24, map[string][]core.Approval{"r2": {long}})
	client, service := recordingClient(t)
	m.client = client
	m = openInbox(t, m, clock)

	_, hint := find(t, m, "more lines")
	if _, y := find(t, m, "F4 review"); y != hint {
		t.Fatal("the cut card does not offer the review next to the missing lines")
	}
	for _, key := range []string{"a", "d", "w"} {
		m, _ = run(m, letter(key))
	}
	noDecision(t, m, service, "keys on a cut card")

	m, _ = run(m, tea.KeyMsg{Type: tea.KeyF4})
	if m.review == nil || m.review.approval.ID != long.ID {
		t.Fatal("F4 did not open the review dialog")
	}
	find(t, m, "Review approval")
}

func TestInboxCardQuotesControlCharactersLikeTheReview(t *testing.T) {
	withoutSettings(t)
	hostile := shortApproval("approval_1", 1)
	hostile.Command = "printf '\x1b[2J\x1b]0;owned\x07' \u202eexe.hs"
	hostile.Purpose = "Clean\rthe screen"
	m, clock := approvalModel(80, 50, map[string][]core.Approval{"r2": {hostile}})
	m = openInbox(t, m, clock)

	text := strings.Join(screen(m), "\n")
	for _, line := range m.approvalLines(hostile, "w1", 76) {
		if !strings.Contains(text, ansi.Strip(line)) {
			t.Errorf("the card lacks the review's line %q:\n%s", ansi.Strip(line), text)
		}
	}
	for _, want := range []string{`\x1b[2J`, `\u202e`, `\r`, "F4 review"} {
		if !strings.Contains(text, want) {
			t.Errorf("the card lacks %q:\n%s", want, text)
		}
	}
	if strings.ContainsAny(m.View(), "\u202e\x07\r") {
		t.Fatal("a control or bidirectional character reached the terminal")
	}

	// With fewer rows the card shows less of the step and still the review.
	m, _ = run(m, tea.WindowSizeMsg{Width: 80, Height: 16})
	if text := strings.Join(screen(m), "\n"); !strings.Contains(text, "F4 review") {
		t.Fatalf("the cut card does not offer the review:\n%s", text)
	}
	fitsTheTerminal(t, m)
}

func TestInboxClicksPastesAndChordsNeverAnswer(t *testing.T) {
	withoutSettings(t)
	m, clock := approvalModel(120, 40, map[string][]core.Approval{"r2": {shortApproval("approval_1", 1)}})
	client, service := recordingClient(t)
	m.client = client
	m = openInbox(t, m, clock)

	m, _ = run(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a"), Paste: true})
	m, _ = run(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("ad")})
	m, _ = run(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a"), Alt: true})
	noDecision(t, m, service, "a paste, a burst or a chord")
	if got := string(m.drafts["w1"].text); got != "aad" {
		t.Fatalf("the message reads %q", got)
	}

	// A click on the card opens its review and decides nothing.
	x, y := find(t, m, "go test ./...")
	m = click(m, x, y)
	if m.review == nil || m.review.approval.ID != "approval_1" || len(service.sent()) != 0 {
		t.Fatalf("a click on the card sent %q", service.sent())
	}
}
func questionRequest(m *model, requestID, question string, asked time.Time) {
	request := m.data.Requests[requestID]
	request.Questions = []core.Question{{ID: "question_" + requestID, State: "pending", RequestedAt: asked,
		Prompts: []worker.QuestionPrompt{{ID: "p", Question: question}}}}
	m.data.Requests[requestID] = request
}

func TestInboxCardsComeOldestFirstAndShowOnlyWhileThereAreAny(t *testing.T) {
	withoutSettings(t)
	m, clock := approvalModel(80, 30, map[string][]core.Approval{"r2": {shortApproval("approval_1", 5)}})
	questionRequest(&m, "r3", "Which database should I use?", inboxStart.Add(-20*time.Minute))
	m = openInbox(t, m, clock)

	_, question := find(t, m, "1 of 2 · ◉ docs · question · 20:01")
	_, approval := find(t, m, "2 of 2 · next · ◉ api · approval · 5:01")
	if question > approval {
		t.Fatal("the older question is not the first card")
	}
	find(t, m, "Which database should I use?")
	find(t, m, "F4 answer")

	m, _ = run(m, tea.KeyMsg{Type: tea.KeyF4})
	if m.question == nil || m.question.question.ID != "question_r3" {
		t.Fatal("F4 did not open the first card's question")
	}

	empty := testModel(80, 24)
	empty.inboxOpen = true
	if _, y := find(t, empty, "WORKERS · all 2"); y != 1 {
		t.Fatalf("the table starts on row %d, not right below the header", y)
	}
	if strings.Contains(strings.Join(screen(empty), "\n"), "NEEDS YOU") {
		t.Fatal("the Inbox shows cards without any")
	}
}

func TestInboxTableShowsTheColumnsOfTheWidth(t *testing.T) {
	for _, tc := range []struct {
		width   int
		want    []string
		missing []string
	}{
		{50, []string{"NAME", "STATE", "TIME"}, []string{"BRANCH", "MODEL"}},
		{80, []string{"NAME", "STATE", "TIME", "CHANGES", "MODEL", "ROLE"}, []string{"BRANCH", "CONTEXT"}},
		{150, []string{"NAME", "STATE", "TIME", "BRANCH", "CHANGES", "MODEL", "ROLE", "RUNTIME", "CONTEXT"}, nil},
	} {
		t.Run(strconv.Itoa(tc.width), func(t *testing.T) {
			m := testModel(tc.width, 24)
			m.inboxOpen = true
			m.changeCounts = map[string]changeCount{"w1": {changed: 1, untracked: 2, known: true}}
			m.data.Workers[0].Worktree = &core.Worktree{Path: "/wt", Branch: "better-orchestrator/worker_X3UH"}
			percent := 42.0
			m.data.Workers[0].Usage = &core.WorkerUsage{ContextPercent: &percent}
			m.data.Workers[1].Name = "Documentation reviewer"

			_, y := find(t, m, "NAME")
			heading := screen(m)[y]
			for _, want := range tc.want {
				if !strings.Contains(heading, want) {
					t.Errorf("the table lacks %s: %q", want, heading)
				}
			}
			for _, missing := range tc.missing {
				if strings.Contains(heading, missing) {
					t.Errorf("the table shows %s: %q", missing, heading)
				}
			}

			find(t, m, "Documentation reviewer")
			if tc.width >= 80 {
				find(t, m, "+2 ~1")
			}
			if tc.width >= 150 {
				find(t, m, "worker_X3UH")
			}
			if tc.width >= 150 {
				find(t, m, "42%")
			}
			fitsTheTerminal(t, m)
		})
	}
}

func fitsTheTerminal(t *testing.T, m model) {
	t.Helper()
	lines := strings.Split(m.View(), "\n")
	if len(lines) != m.height {
		t.Errorf("%dx%d: %d rows", m.width, m.height, len(lines))
	}
	for _, line := range lines {
		if width := lipgloss.Width(line); width > m.width {
			t.Errorf("%dx%d: a row is %d cells wide: %q", m.width, m.height, width, ansi.Strip(line))
		}
	}
}

func TestInboxTableCutsANameOnlyWhenNoOtherColumnHasRoom(t *testing.T) {
	m := testModel(80, 24)
	m.inboxOpen = true
	name := "A worker whose name is long on purpose"
	m.data.Workers[0].Name = name
	m.data.Workers[0].Worktree = &core.Worktree{Path: "/wt", Branch: "better-orchestrator/a-very-long-branch-name-for-the-table"}
	m.data.Workers[0].ModelSettings = codex.ModelSettings{Model: "gpt-6.2-sol-with-a-long-variant", Effort: "medium"}

	// The branch and the model give their room, so the name stays whole.
	find(t, m, name)
	find(t, m, "…")
	fitsTheTerminal(t, m)

	columns := fitColumns(m.workerColumns(), 30)
	for _, c := range columns[2:] {
		if c.yields > 0 && c.width > c.least {
			t.Errorf("%s keeps %d cells while the name is cut", c.title, c.width)
		}
	}
}

func TestInboxUntrustedTextStaysInsideItsCard(t *testing.T) {
	withoutSettings(t)
	hostile := shortApproval("approval_1", 1)
	hostile.Command = "echo " + strings.Repeat("宽", 30)
	for _, width := range []int{50, 80, 150} {
		m, clock := approvalModel(width, 30, map[string][]core.Approval{"r2": {hostile}, "r3": {shortApproval("approval_2", 2)}})
		m.data.Workers[0].Name = "\x1b[31mevil\x1b[0m " + strings.Repeat("名前", 30)
		m.data.Workers[1].Name = "\u202eright to left"
		m.data.Workers[0].Worktree = &core.Worktree{Path: "/wt", Branch: "\x1b]8;;http://x\x07" + strings.Repeat("ブ", 40)}
		questionRequest(&m, "r1", "\x1b[2J"+strings.Repeat("Why? ", 40), inboxStart)
		m = openInbox(t, m, clock)

		view := m.View()
		if strings.Contains(view, "\x1b[2J") || strings.Contains(view, "\x1b]8") || strings.ContainsRune(view, '\u202e') {
			t.Fatalf("%d columns: untrusted control sequences reached the terminal", width)
		}
		fitsTheTerminal(t, m)
	}
}

func TestRawKeyTogglesTheInboxConversation(t *testing.T) {
	withoutSettings(t)
	m := testModel(120, 30)
	request := m.data.Requests["r3"]
	request.Reply = "See [the parser](https://example.com/parse) and `durations.py`."
	m.data.Requests["r3"] = request
	m, _ = run(m, tea.KeyMsg{Type: tea.KeyCtrlL})
	m, _ = run(m, tea.KeyMsg{Type: tea.KeyDown})
	find(t, m, "See the parser and durations.py.")

	m, _ = run(m, tea.KeyMsg{Type: tea.KeyCtrlT})
	if !m.inboxOpen {
		t.Fatal("Ctrl+T left the Inbox")
	}
	find(t, m, "See [the parser](https://example.com/parse) and `durations.py`.")

	m, _ = run(m, tea.KeyMsg{Type: tea.KeyCtrlT})
	find(t, m, "See the parser and durations.py.")
}

func TestInboxRowClickSelectsAndHeaderSwitchesScreens(t *testing.T) {
	withoutSettings(t)
	m := testModel(120, 30)
	x, y := find(t, m, "inbox")
	m, _ = run(m, tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if !m.inboxOpen {
		t.Fatal("a click on the header's inbox did not open it")
	}

	x, y = find(t, m, "docs")
	m = click(m, x, y)
	if m.selected != 1 {
		t.Fatal("a click on a row did not select its worker")
	}

	x, y = find(t, m, "inbox")
	m, _ = run(m, tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.inboxOpen {
		t.Fatal("a second click did not return to the main screen")
	}
}

func TestTheScreenSurvivesARestartAndTheMainScreenIsTheDefault(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", filepath.Join(t.TempDir(), "state"))
	first := startModel(t.Context(), "", nil)
	if first.inboxOpen {
		t.Fatal("the TUI starts on the Inbox without a saved choice")
	}

	// Another TUI on the main screen reads the settings again every second;
	// the choice of this one never switches it.
	other := startModel(t.Context(), "", nil)

	first = applySettingsInput(first, tea.KeyMsg{Type: tea.KeyCtrlL})
	if !first.inboxOpen {
		t.Fatal("Ctrl+L did not open the Inbox")
	}
	if !startModel(t.Context(), "", nil).inboxOpen {
		t.Fatal("a restart forgot the Inbox")
	}

	other = applySettingsInput(other, discoverMessage{})
	if other.inboxOpen {
		t.Fatal("another TUI's choice switched a running TUI to the Inbox")
	}

	first = applySettingsInput(first, tea.KeyMsg{Type: tea.KeyCtrlL})
	if first.inboxOpen || startModel(t.Context(), "", nil).inboxOpen {
		t.Fatal("Ctrl+L did not return to the main screen for good")
	}
}

func TestInboxWorksInEveryThemeAndWidth(t *testing.T) {
	withoutSettings(t)
	for _, option := range themes {
		for _, width := range []int{50, 80, 150} {
			m, clock := approvalModel(width, 24, map[string][]core.Approval{"r2": {shortApproval("approval_1", 1)}})
			m.settings = &local.TUISettings{Theme: option.id, ContextWarningThreshold: 80}
			m = openInbox(t, m, clock)
			find(t, m, "NEEDS YOU · 1")
			find(t, m, "WORKERS · all 2")
			find(t, m, "F4")
			fitsTheTerminal(t, m)
		}
	}
}

func TestInboxFollowsTheScope(t *testing.T) {
	withoutSettings(t)
	m := scopedModel(t)
	shared := m.allTabs[0].data
	shared.Workers = slices.Clone(shared.Workers)
	shared.Requests = map[string]core.Request{"ra": {Approvals: []core.Approval{shortApproval("approval_a", 1)}},
		"rb": {Approvals: []core.Approval{shortApproval("approval_b", 2)}}}
	shared.Workers[0].Status, shared.Workers[0].RequestIDs = "awaiting approval", []string{"ra"}
	shared.Workers[1].Status, shared.Workers[1].RequestIDs = "awaiting approval", []string{"rb"}
	m.allTabs[0].data = shared
	m = discoverScoped(t, m)
	m.inboxOpen = true

	find(t, m, "NEEDS YOU · 1")
	find(t, m, "alpha")
	m, _ = run(m, tea.KeyMsg{Type: tea.KeyF12})
	find(t, m, "NEEDS YOU · 2")
	find(t, m, "beta")
}

func TestHelpListsEveryKeyTheInboxAccepts(t *testing.T) {
	listed := map[string]bool{}
	for _, group := range helpGroups() {
		for _, entry := range group.entries {
			for _, key := range entry.keys {
				listed[key] = true
			}
		}
	}

	for key := range inboxKeyActions {
		if !listed[key] {
			t.Errorf("the help does not list %q", key)
		}
	}
}

func TestInboxFooterHoldsNoDecision(t *testing.T) {
	withoutSettings(t)
	m, clock := approvalModel(120, 30, map[string][]core.Approval{"r2": {shortApproval("approval_1", 1)}})
	m = openInbox(t, m, clock)
	for _, b := range m.footerPlaced() {
		if strings.HasPrefix(b.action, "card:") || b.action == core.DecisionAllow || b.action == core.DecisionDeny {
			t.Fatalf("the footer offers %q", b.action)
		}
	}
	for _, want := range []string{"F4 review", "Ctrl+F active & unread", "F1 close", "Ctrl+L main", "all keys"} {
		if !strings.Contains(footerText(m), want) {
			t.Errorf("the footer lacks %q: %s", want, footerText(m))
		}
	}
}

// TestShowInbox prints the Inbox for the review with SHOW_SCREEN=1.
func TestShowInbox(t *testing.T) {
	if os.Getenv("SHOW_SCREEN") == "" {
		t.Skip("set SHOW_SCREEN to print the Inbox")
	}
	withoutSettings(t)

	long := shortApproval("approval_2", 1)
	long.Command = strings.Repeat("go test ./internal/... -run TestSomethingLong ", 30)
	for _, width := range []int{80, 50} {
		m, clock := approvalModel(width, 30, map[string][]core.Approval{"r2": {shortApproval("approval_1", 3)}, "r1": {long}})
		questionRequest(&m, "r3", "Which database should I use for the cache?", inboxStart.Add(-2*time.Minute))
		m = openInbox(t, m, clock)
		t.Log("\n" + strings.Join(screen(m), "\n"))
	}

	short, clock := approvalModel(80, 30, map[string][]core.Approval{"r2": {shortApproval("approval_1", 1)}})
	t.Log("\n" + strings.Join(screen(openInbox(t, short, clock)), "\n"))

	empty := testModel(80, 24)
	empty.inboxOpen = true
	t.Log("\n" + strings.Join(screen(empty), "\n"))
}

func TestShortInboxKeepsApprovalTargetWithWrappedUsage(t *testing.T) {
	withoutSettings(t)
	m, clock := approvalModel(44, 15, map[string][]core.Approval{"r3": {shortApproval("approval_other", 1)}})
	now := time.Now()
	m.data.PlanLimits = &core.PlanLimits{
		PlanLimits: codex.PlanLimits{PlanType: "pro",
			Primary:   &codex.RateLimitWindow{UsedPercent: 31, DurationMins: 300, ResetsAt: now.Add(2 * time.Hour).Unix()},
			Secondary: &codex.RateLimitWindow{UsedPercent: 46, DurationMins: 10080, ResetsAt: now.Add(24 * time.Hour).Unix()}},
		ReceivedAt: now,
	}
	m = openInbox(t, m, clock)
	lines := screen(m)
	if row := yOf(m, "NEEDS YOU"); row < 0 || !strings.Contains(lines[row], "docs") || !strings.Contains(lines[row], "F4") {
		t.Fatalf("missing approval target:\n%s", strings.Join(lines, "\n"))
	}
}
