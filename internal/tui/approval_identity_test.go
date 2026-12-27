package tui

import (
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

const (
	firstWorkerID    = "worker_01KDQ4Y3S8G2E7H1MNP0QRSTUV"
	secondWorkerID   = "worker_01KDQ4Y3S8G2E7H1MNP0WXYZAB"
	firstApprovalID  = "approval_01KDQ4ZJ7R5N3W8XGQ2M6TBV9F"
	secondApprovalID = "approval_01KDQ4ZK2C4D6E8F0G1H3J5K7M"
)

// twinApprovals is the Inbox with two writers of the same name in two
// projects, each waiting for an approval with long technical IDs. The first
// writer's approval is the older one.
func twinApprovals(t *testing.T, width, height int) (model, *testClock, *serviceRecorder) {
	t.Helper()
	withoutSettings(t)

	first := shortApproval(firstApprovalID, 1)
	first.Purpose = "Run the unit tests of the API package"
	first.Rights = "Run once with elevated permissions outside the sandbox"
	second := shortApproval(secondApprovalID, 2)
	second.Cwd = "/other/api"
	second.Purpose = "Delete the build cache"
	m, clock := approvalModel(width, height, map[string][]core.Approval{"r2": {first}, "r3": {second}})

	m.data.Workers[0].ID = firstWorkerID
	m.data.Workers[1].ID, m.data.Workers[1].Repository, m.data.Workers[1].Role = secondWorkerID, "/other/api", "writing"
	for id, request := range m.data.Requests {
		request.WorkerID = map[string]string{"r1": firstWorkerID, "r2": firstWorkerID, "r3": secondWorkerID}[id]
		m.data.Requests[id] = request
	}
	client, service := recordingClient(t)
	m.client = client

	return openInbox(t, m, clock), clock, service
}

func TestApprovalCardAt80x24ShowsProjectPurposeAndRightsBeforeIDs(t *testing.T) {
	m, _, _ := twinApprovals(t, 80, 24)

	_, title := find(t, m, "1 of 2 · ◉ api · approval · 9:01 · /src/api")
	_, purpose := find(t, m, `Purpose "Run the unit tests of the API package"`)
	_, rights := find(t, m, `Rights "Run once with elevated permissions`)
	if !(title < purpose && purpose < rights) {
		t.Fatalf("title %d, purpose %d, rights %d are out of order", title, purpose, rights)
	}
	find(t, m, "F4 review")
	text := strings.Join(screen(m), "\n")
	for _, id := range []string{firstApprovalID, firstWorkerID} {
		if strings.Contains(text, id) {
			t.Errorf("the card shows the technical ID %s before purpose and rights:\n%s", id, text)
		}
	}
	fitsTheTerminal(t, m)
}

func TestReviewNamesWorkerAndProjectFirstAndDecidesOnlyItsApproval(t *testing.T) {
	m, _, service := twinApprovals(t, 80, 24)
	long := m.data.Requests["r2"]
	long.Approvals[0].Command = strings.Repeat("go test ./internal/... -run TestSomethingLong ", 30)
	m.data.Requests["r2"] = long

	// The other writer's row is marked; F4 still opens the first card.
	m = shortcut(m, tea.KeyDown)
	if m.data.Workers[m.selected].ID != secondWorkerID {
		t.Fatal("the second writer is not marked")
	}
	m, _ = run(m, tea.KeyMsg{Type: tea.KeyF4})
	if m.review == nil || m.review.approval.ID != firstApprovalID || m.review.workerID != firstWorkerID {
		t.Fatalf("F4 opened %+v", m.review)
	}

	// Worker, project, purpose and rights come first, in this order.
	var rows []int
	for _, want := range []string{"Worker api", `Project "/src/api"`, `Purpose "Run the unit tests`, `Rights "Run once with elevated`} {
		_, y := find(t, m, want)
		rows = append(rows, y)
	}
	if !slices.IsSorted(rows) {
		t.Fatalf("worker, project, purpose and rights are on rows %v", rows)
	}

	// The long command keeps the allowance behind the end of the review.
	if text := strings.Join(screen(m), "\n"); strings.Contains(text, "Allow once") || strings.Contains(text, firstApprovalID) {
		t.Fatalf("the cut review offers the allowance or its IDs first:\n%s", text)
	}
	m, _ = run(m, letter("a"))
	noDecisionSent(t, service, "a before the end of the review")

	m = scrollReviewToEnd(t, m)
	find(t, m, "Approval "+firstApprovalID)
	find(t, m, "Worker ID "+firstWorkerID)
	find(t, m, "Allow once")
	fitsTheTerminal(t, m)

	// A smaller window hides the end again, and with it the allowance.
	m, _ = run(m, tea.WindowSizeMsg{Width: 80, Height: 16})
	if text := strings.Join(screen(m), "\n"); strings.Contains(text, "Allow once") {
		t.Fatalf("the resized review offers the allowance before its end:\n%s", text)
	}
	m, _ = run(m, letter("a"))
	noDecisionSent(t, service, "a after the resize")
	fitsTheTerminal(t, m)

	// Esc leaves the approval pending.
	m, _ = run(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.review != nil {
		t.Fatal("Esc kept the review open")
	}
	noDecisionSent(t, service, "Esc")

	// Allowing once decides the first approval and nothing else.
	m, _ = run(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	m, _ = run(m, tea.KeyMsg{Type: tea.KeyF4})
	m = scrollReviewToEnd(t, m)
	m, _ = run(m, letter("a"))
	want := []string{"POST /workers/" + firstWorkerID + "/requests/r2/approvals/" + firstApprovalID + "/allow"}
	if !slices.Equal(service.sent(), want) {
		t.Fatalf("allow once sent %q", service.sent())
	}

	// The decided approval cannot be confirmed again; the next card is the
	// other project's writer, and denying it decides only that approval.
	decided := maps(m.data.Requests)
	request := decided["r2"]
	request.Approvals = []core.Approval{request.Approvals[0]}
	request.Approvals[0].State = "allowed"
	decided["r2"] = request
	data := m.data
	data.Requests = decided
	m.applySnapshot(data)
	if m.review != nil {
		t.Fatal("the decided approval is still under review")
	}
	m, _ = run(m, letter("a"))
	if len(service.sent()) != 1 {
		t.Fatalf("a after the decision sent %q", service.sent())
	}

	find(t, m, "NEEDS YOU · 1")
	find(t, m, "◉ api · approval · 8:01 · /other/api")
	m, _ = run(m, tea.KeyMsg{Type: tea.KeyF4})
	if m.review == nil || m.review.approval.ID != secondApprovalID {
		t.Fatalf("F4 opened %+v", m.review)
	}
	find(t, m, `Project "/other/api"`)
	m, _ = run(m, letter("d"))
	want = append(want, "POST /workers/"+secondWorkerID+"/requests/r3/approvals/"+secondApprovalID+"/deny")
	if !slices.Equal(service.sent(), want) {
		t.Fatalf("deny sent %q", service.sent())
	}
}

// scrollReviewToEnd pages the review down until it offers the allowance.
func scrollReviewToEnd(t *testing.T, m model) model {
	t.Helper()
	for range 20 {
		if strings.Contains(strings.Join(screen(m), "\n"), "Allow once") {
			return m
		}
		m, _ = run(m, tea.KeyMsg{Type: tea.KeyCtrlD})
	}
	t.Fatalf("the review never reaches its end:\n%s", strings.Join(screen(m), "\n"))
	return m
}

func noDecisionSent(t *testing.T, service *serviceRecorder, what string) {
	t.Helper()
	if sent := service.sent(); len(sent) != 0 {
		t.Fatalf("%s sent %q", what, sent)
	}
}

func TestApprovalProjectWritesHomeAsTildeAndQuotesControlCharacters(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	m, _, _ := twinApprovals(t, 80, 24)
	m.data.Workers[0].Repository = home + "/IdeaProjects/api"
	m.data.Workers[1].Repository = home + "/other/\x1b[2Japi\u202e"

	find(t, m, "1 of 2 · ◉ api · approval · 9:01 · ~/IdeaProjects/api")
	if view := m.View(); strings.Contains(view, "\u202e") || strings.Contains(view, "\x1b[2J") {
		t.Fatal("a control sequence of a project reached the terminal")
	}

	m, _ = run(m, tea.KeyMsg{Type: tea.KeyF4})
	find(t, m, `Project "~/IdeaProjects/api"`)
	m.review.workerID, m.review.approval = secondWorkerID, m.data.Requests["r3"].Approvals[0]
	find(t, m, `Project "~/other/\x1b[2Japi\u202e"`)
	if view := m.View(); strings.Contains(view, "\u202e") || strings.Contains(view, "\x1b[2J") {
		t.Fatal("a control sequence of a project reached the terminal")
	}
}

func TestApprovalCardTitlesKeepTheProjectOfLongSameNamedWriters(t *testing.T) {
	m, _, _ := twinApprovals(t, 80, 24)
	const long = "implement-approval-view-for-ticket-80"
	for index := range m.data.Workers[:2] {
		m.data.Workers[index].Name = long
	}

	first, second := "", ""
	for _, line := range screen(m) {
		switch {
		case strings.Contains(line, "1 of 2 · ◉ "):
			first = line
		case strings.Contains(line, "2 of 2 · next · ◉ "):
			second = line
		}
	}
	if !strings.Contains(first, " · approval · 9:01 · /src/api ") {
		t.Errorf("the first card's title lacks its project: %q", first)
	}
	if !strings.Contains(second, " · approval · 8:01 · /other/api ") {
		t.Errorf("the second card's title lacks its project: %q", second)
	}
	for _, title := range []string{first, second} {
		if !strings.Contains(title, "implement") || strings.Contains(title, long) {
			t.Errorf("the title does not shorten the long name first: %q", title)
		}
	}
	fitsTheTerminal(t, m)

	// With one card left, the project still follows the long name.
	decided := m.data.Requests["r2"]
	decided.Approvals = nil
	m.data.Requests["r2"] = decided
	find(t, m, " · approval · 8:01 · /other/api ")
	fitsTheTerminal(t, m)
}

func TestCutApprovalCardShowsRightsBelowALongPurpose(t *testing.T) {
	m, _, _ := twinApprovals(t, 80, 24)
	request := m.data.Requests["r2"]
	operation := runtime.HostSandboxDenial(request.Approvals[0].Operation, "Codex's workspace-write sandbox",
		sandbox.CommandRun{}, nil, 1)
	request.Approvals[0].Operation = operation
	m.data.Requests["r2"] = request

	_, purpose := find(t, m, `Purpose "It ran once in Better Orchestrator's host sandbox`)
	_, rights := find(t, m, `Rights "Run it once more in Codex's workspace-write sandbox`)
	if rights != purpose+1 {
		t.Fatalf("purpose on row %d, rights on row %d", purpose, rights)
	}
	find(t, m, "more lines")
	fitsTheTerminal(t, m)

	// The review keeps the whole purpose.
	m, _ = run(m, tea.KeyMsg{Type: tea.KeyF4})
	_, start := find(t, m, `Purpose "It ran once in Better Orchestrator's host sandbox`)
	_, end := find(t, m, ` API package"`)
	if end != start+2 {
		t.Fatalf("the review's purpose runs from row %d to row %d", start, end)
	}
}
