package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestTypingOnTheInboxGoesToTheMessageInputAndAnswersNothing(t *testing.T) {
	withoutSettings(t)
	approval := shortApproval("approval_1", 1)
	approval.TrustedCommands = &core.TrustedCommandsOffer{Repository: "/src/api", Path: ".better-orchestrator/trusted-commands",
		Digest: "abc", Patterns: []string{"go test *"}}
	m, clock := approvalModel(120, 40, map[string][]core.Approval{"r2": {approval}})
	client, service := recordingClient(t)
	m.client = client
	m = openInbox(t, m, clock)
	m, _ = run(m, tea.KeyMsg{Type: tea.KeyDown})
	m, _ = run(m, tea.KeyMsg{Type: tea.KeyUp})

	// Slow single keys, long after the card came into sight, answer nothing
	// either.
	m = typeTimed(m, clock, "adwr please read", 5*time.Second)
	noDecision(t, m, service, "typing on the Inbox")
	if got := string(m.drafts["w1"].text); got != "adwr please read" {
		t.Fatalf("the message input holds %q", got)
	}
	find(t, m, "adwr please read")

	m, _ = run(m, tea.KeyMsg{Type: tea.KeyEnter})
	if got := service.sent(); !slices.Equal(got, []string{"POST /requests"}) {
		t.Fatalf("Enter sent %q", got)
	}
	if body := service.sentBodies()[0]; !strings.Contains(body, `"w1"`) || !strings.Contains(body, "adwr please read") {
		t.Fatalf("the message went out as %s", body)
	}

	m, _ = run(m, tea.KeyMsg{Type: tea.KeyF4})
	if m.review == nil || m.review.approval.ID != approval.ID {
		t.Fatal("F4 did not open the review dialog")
	}
	find(t, m, "Review approval")
}

// manyWorkers is the test model with workers added until it has count, each
// with a reply of lines lines.
func manyWorkers(m model, count, lines int) model {
	reply := make([]string, lines)
	for index := range reply {
		reply[index] = "Line " + strconv.Itoa(index+1) + " of the reply."
	}
	for index := len(m.data.Workers); index < count; index++ {
		id, requestID := "w"+strconv.Itoa(index+1), "rx"+strconv.Itoa(index+1)
		worker := core.Worker{ID: id, Repository: "/src/x", Role: "read-only", Status: "ready", RequestIDs: []string{requestID}}
		worker.Name = "worker " + strconv.Itoa(index+1)
		m.data.Workers = append(m.data.Workers, worker)
		m.data.Requests[requestID] = core.Request{Receipt: core.Receipt{WorkerID: id, RequestID: requestID}, Task: "Explain.",
			Sender: core.Coordinator, Status: "completed", Reply: strings.Join(reply, "\n\n"), ResultRead: true}
	}

	return m
}

func TestInboxShowsTheTableAboveTheFullWidthConversation(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {80, 50}, {150, 24}, {150, 50}} {
		t.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(t *testing.T) {
			withoutSettings(t)
			m := manyWorkers(testModel(size[0], size[1]), 30, 40)
			m, _ = run(m, tea.KeyMsg{Type: tea.KeyCtrlL})
			for range 9 {
				m, _ = run(m, tea.KeyMsg{Type: tea.KeyDown})
			}
			if m.data.Workers[m.selected].ID != "w10" {
				t.Fatalf("↓ selected %s", m.data.Workers[m.selected].ID)
			}

			_, title := find(t, m, "WORKERS · all 30")
			_, row := find(t, m, "▌")
			x, frame := find(t, m, "╭─ worker 10 · read-only")
			if x != 0 || title > row || row > frame {
				t.Fatalf("title on %d, selected row on %d, conversation at %d,%d", title, row, x, frame)
			}
			if rows := frame - title; rows > size[1]/3+1 {
				t.Errorf("the table takes %d of %d rows", rows, size[1])
			}
			lines := screen(m)
			if top := lines[frame]; lipgloss.Width(strings.TrimRight(top, " ")) != size[0] || !strings.HasSuffix(strings.TrimRight(top, " "), "╮") {
				t.Errorf("the conversation does not span the width: %q", top)
			}
			_, input := find(t, m, "Message this worker")
			if input <= frame || input >= size[1]-2 {
				t.Errorf("the message input is on row %d", input)
			}
			find(t, m, "Line 40 of the reply.")
			fitsTheTerminal(t, m)

			// The conversation scrolls as on the main screen.
			m, _ = run(m, tea.KeyMsg{Type: tea.KeyPgUp})
			if m.offset == 0 {
				t.Fatal("PgUp did not scroll the conversation")
			}
			if text := strings.Join(screen(m), "\n"); strings.Contains(text, "Line 40 of the reply.") {
				t.Fatal("the conversation still shows its end after PgUp")
			}
		})
	}
}

func TestArrowsMoveTheRowAndTheConversationFollows(t *testing.T) {
	withoutSettings(t)
	m := testModel(120, 30)
	client, service := recordingClient(t)
	m.client = client
	m, _ = run(m, tea.KeyMsg{Type: tea.KeyCtrlL})
	find(t, m, "Which files changed?")

	m, _ = run(m, tea.KeyMsg{Type: tea.KeyDown})
	if m.selected != 1 {
		t.Fatalf("↓ selected row %d", m.selected)
	}
	find(t, m, "╭─ docs · read-only")
	find(t, m, "Summary.")
	m, _ = run(m, tea.KeyMsg{Type: tea.KeyDown})
	if m.selected != 1 {
		t.Fatal("↓ on the last row moved past it")
	}

	m = typeTimed(m, &testClock{now: inboxStart}, "go on", 0)
	m, _ = run(m, tea.KeyMsg{Type: tea.KeyEnter})
	if bodies := service.sentBodies(); len(bodies) != 1 || !strings.Contains(bodies[0], `"w2"`) {
		t.Fatalf("the message went out as %q", bodies)
	}

	m, _ = run(m, tea.KeyMsg{Type: tea.KeyUp})
	if m.selected != 0 {
		t.Fatalf("↑ selected row %d", m.selected)
	}
	find(t, m, "Which files changed?")
}

func TestTheFilterTitleSaysWhenItKeepsTheSelectedWorker(t *testing.T) {
	m := testModel(120, 30)
	m.inboxOpen, m.inboxNeedsReading = true, true
	// w1 works; w2's result was read while it was selected, so it needs
	// nothing any more but stays in the table under the conversation.
	r3 := m.data.Requests["r3"]
	r3.ResultRead = true
	m.data.Requests["r3"] = r3
	m.selected = 1

	find(t, m, "WORKERS · active & unread 1 + selected")
	find(t, m, "Summarize.")

	m.selected = 0
	find(t, m, "WORKERS · active & unread 1 ·")
}

func TestTheFilterShowsTheWorkersThatNeedReadingAndSurvivesARestart(t *testing.T) {
	withoutSettings(t)
	m := startModel(t.Context(), "", nil)
	m.data = manyWorkers(testModel(120, 30), 6, 1).data
	m.width, m.height, m.discovered, m.current = 120, 30, true, "a"
	m.sessions = []sessionTab{{info: local.SessionInfo{ID: "a", Label: "repo"}}}
	m.data.Workers[0] = core.Worker{ID: "w1", Status: "working", RequestIDs: []string{"rb"}}
	m.data.Workers[0].Name = "busy"
	m.data.Requests["rb"] = core.Request{Task: "Build.", Status: "active"}
	m.data.Workers[1] = core.Worker{ID: "w2", Status: "ready", RequestIDs: []string{"rf"}}
	m.data.Workers[1].Name = "fresh"
	m.data.Requests["rf"] = core.Request{Task: "Read.", Status: "completed", Reply: "New."}
	m.data.Workers[2].Name = "asking"
	m.data.Requests["rx3"] = core.Request{Task: "Ask.", Status: "active", Approvals: []core.Approval{shortApproval("approval_1", 1)}}
	m.data.Workers[2].Status = "awaiting approval"
	m.selected = 3

	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyCtrlL})
	find(t, m, "WORKERS · all 6")
	find(t, m, "worker 6")

	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyCtrlF})
	find(t, m, "WORKERS · active & unread 3")
	// The table lists the section's rows in the main list's order: the unread
	// result and the approval before the work under way.
	if m.data.Workers[m.selected].ID != "w2" {
		t.Fatalf("the filter kept %s selected, not the first row that needs reading", m.data.Workers[m.selected].ID)
	}
	for _, name := range []string{"busy", "fresh", "asking"} {
		find(t, m, name)
	}
	if text := strings.Join(screen(m), "\n"); strings.Contains(text, "worker 4") || strings.Contains(text, "worker 6") {
		t.Fatalf("the filter lists a worker that needs nothing:\n%s", text)
	}
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyDown})
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyDown})
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyDown})
	if m.data.Workers[m.selected].ID != "w1" {
		t.Fatalf("↓ moved to %s, not within the filter", m.data.Workers[m.selected].ID)
	}

	restarted := startModel(t.Context(), "", nil)
	if !restarted.inboxNeedsReading || !restarted.inboxOpen {
		t.Fatal("a restart forgot the filter")
	}

	// A click on the title switches back.
	x, y := find(t, m, "WORKERS · active & unread 3")
	m = applySettingsInput(m, tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	find(t, m, "WORKERS · all 6")
	if startModel(t.Context(), "", nil).inboxNeedsReading {
		t.Fatal("the click on the title did not save the filter")
	}
}
