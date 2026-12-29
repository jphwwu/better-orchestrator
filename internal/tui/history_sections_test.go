package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func sectionConversation(width, height int) model {
	m := testModel(width, height)
	worker := &m.data.Workers[0]
	worker.Runtime, worker.Role, worker.Effort, worker.Status = core.RuntimeCodex, "read-only", "high", "ready"
	worker.Name = "Duplicate imports"
	worker.RequestIDs = []string{"r1"}
	worker.LatestRequestID = "r1"
	at := time.Date(2026, 12, 29, 14, 19, 4, 0, time.Local)
	request := m.data.Requests["r1"]
	request.Task, request.ResultRead, request.Sequence = "Find why the second import creates duplicate appointments.", true, 1
	request.SubmittedAt, request.StartedAt, request.FinishedAt = at, at.Add(time.Second), at.Add(15*time.Second)
	request.ToolGroups = []core.ToolGroup{
		{TurnID: "t", ItemID: "file", Kind: "read", Call: "Importer.swift", Status: "completed", StartedAt: at.Add(2 * time.Second), Output: "Available file details."},
		{ItemID: "sent-now-1", Kind: "message sent now", Call: "Compare the external ID.", Status: "completed", StartedAt: at.Add(6 * time.Second)},
	}
	request.SentNow = []core.SentNowMessage{{Sender: core.User, Text: "Compare the external ID.", SentAt: at.Add(5 * time.Second)}}
	request.Reply = "Importer.swift compares the title."
	m.data.Requests["r1"] = request
	m.data.Thinking = map[string][]core.ThinkingBlock{"r1": {
		{TurnID: "t", ItemID: "progress", Message: true, AfterToolGroups: 1, Text: "I found the comparison.", StartedAt: at.Add(4 * time.Second)},
		{TurnID: "t", ItemID: "summary", Summary: true, AfterToolGroups: 2, Text: "The external ID stays stable.", StartedAt: at.Add(8 * time.Second)},
	}}
	return m
}

func TestAgentChatFoldsTheVisibleReplyAfterAttention(t *testing.T) {
	m := sectionConversation(120, 32)
	key := m.historyKey("w1", "r1", historyReply)
	r := m.data.Requests["r1"]
	r.Reply = strings.Repeat("Long answer.\n\n", 12)
	m.data.Requests["r1"] = r
	m.historySections = map[historySectionKey]historySectionMode{key: historyFolded}
	m.focusedResult = "r1"
	history := m.historyLines(68)
	if !strings.Contains(strings.Join(history.text, "\n"), "Long answer.") {
		t.Fatal("F3 did not reveal the reply")
	}
	m.toggleHistorySection(key, false)
	if strings.Contains(strings.Join(m.historyLines(68).text, "\n"), "Long answer.") {
		t.Fatal("one reply toggle did not fold the result shown by F3")
	}
}

func TestAgentChatDoesNotRepeatReasoningInTheTimeline(t *testing.T) {
	m := sectionConversation(120, 32)
	m.historySections = map[historySectionKey]historySectionMode{m.historyKey("w1", "r1", historyTimeline): historyFull}
	m.expandedGroups[summaryKey("w1", "r1")] = true
	for _, mode := range []historySectionMode{historyFull, historyFolded} {
		m.historySections[m.historyKey("w1", "r1", historyReasoning)] = mode
		lines := strings.Join(m.historyLines(68).text, "\n")
		want := 1
		if mode == historyFolded {
			want = 0
		}
		if strings.Count(lines, "The external ID stays stable.") != want {
			t.Fatalf("reasoning mode %v: %s", mode, lines)
		}
	}
}

func TestMainConversationShowsTheFourSectionsAndComposerAtBothSizes(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {120, 32}} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			m := sectionConversation(size[0], size[1])
			assertPaneIntact(t, m, "conversation")
			for _, text := range []string{"Duplicate imports", "Codex", "Effort high", "read-only",
				"▾ Prompt", "Coordinating agent", "14:19:04", "second import", "▾ History",
				"Message · I found the comparison.", "User · sent now", "▾ Reasoning summary",
				"The external ID stays stable.", "Worker reply · final", "compares the title."} {
				find(t, m, text)
			}
			typed := deliver(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("local draft")})
			find(t, typed, "local draft")
			if got := string(typed.drafts["w1"].text); got != "local draft" {
				t.Fatalf("composer targeted another worker: %q", got)
			}
		})
	}
}

func TestConversationSectionsExposeFullTextWithoutReadingTheResult(t *testing.T) {
	m := sectionConversation(80, 24)
	request := m.data.Requests["r1"]
	request.ResultRead = false
	request.Task = "First prompt line.\n\n" + strings.Repeat("More prompt.\n\n", 8) + "Prompt ending."
	request.Reply = "First reply line.\n\n" + strings.Repeat("More reply.\n\n", 8) + "Reply ending."
	m.data.Requests["r1"] = request

	assertContents := func(contains bool, values ...string) {
		t.Helper()
		text := strings.Join(conversation(m), "\n")
		for _, value := range values {
			if strings.Contains(text, value) != contains {
				t.Fatalf("want present=%t for %q:\n%s", contains, value, text)
			}
		}
	}
	assertContents(false, "Prompt ending.", "Reply ending.", "Available file details.")
	preview := m.historyLines(m.historyArea().w)
	for _, section := range []historySection{historyPrompt, historyReply} {
		index := preview.sectionIndex(m.historyKey("w1", "r1", section))
		if index < 0 || !strings.Contains(preview.text[index], "…") {
			t.Fatalf("the %s heading gives no indication that more text is available", section)
		}
	}
	x, y := find(t, m, "▾ Prompt")
	m = click(m, x, y)
	assertContents(true, "Prompt ending.")
	m = deliver(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}, Alt: true})
	assertContents(false, "First prompt line.", "Prompt ending.")

	m = deliver(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}, Alt: true})
	assertContents(true, "read Importer.swift", "I found the comparison.", "User · sent now")
	m.focusedGroups["w1"] = groupKey("w1", "r1", request.ToolGroups[1])
	m.toggleGroup()
	assertContents(true, "Compare the external ID.")
	m = deliver(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}, Alt: true})
	assertContents(false, "The external ID stays stable.")
	m = deliver(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}, Alt: true})
	assertContents(true, "The external ID stays stable.")
	m = deliver(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'4'}, Alt: true})
	assertContents(true, "Reply ending.")
	if m.readResults["r1"] || m.readingResults["r1"] || len(m.drafts["w1"].text) > 0 {
		t.Fatal("reading controls marked a result read or edited the draft")
	}
}

func TestConversationMaintainsTheReadingAnchorAcrossLatePartsAndWorkerChanges(t *testing.T) {
	m := sectionConversation(80, 24)
	key := m.historyKey("w1", "r1", historyReply)
	m.historySections = map[historySectionKey]historySectionMode{
		key: historyFull, m.historyKey("w1", "r1", historyReasoning): historyFull,
	}
	request := m.data.Requests["r1"]
	request.Status, request.FinishedAt = "working", time.Time{}
	request.Reply = strings.Repeat("Before the anchor.\n\n", 8) + "Reading anchor.\n\n" + strings.Repeat("More output.\n\n", 32)
	m.data.Requests["r1"] = request
	lines := m.historyLines(m.historyArea().w)
	index := indexOfLine(lines.text, "Reading anchor.")
	m.scrollLines(index - m.historyStart(lines))
	assertAnchor := func(stage string) {
		t.Helper()
		lines := m.historyLines(m.historyArea().w)
		if got := lines.text[m.historyStart(lines)]; !strings.Contains(got, "Reading anchor.") {
			t.Fatalf("%s moved the reading anchor to %q", stage, ansi.Strip(got))
		}
	}
	assertAnchor("scrolling")
	request.Reply += "End of the stream."
	m.data.Requests["r1"] = request
	assertAnchor("appending reply text")
	m.data.Thinking["r1"] = append(m.data.Thinking["r1"], core.ThinkingBlock{
		TurnID: "t", ItemID: "late", Summary: true, AfterToolGroups: 2, Text: "A late provider summary.",
	})
	request.Status = "interrupted"
	m.data.Requests["r1"] = request
	assertAnchor("recording a late summary and interruption")
	find(t, m, "Reading anchor.")
	if text := strings.Join(conversation(m), "\n"); !strings.Contains(text, "Worker reply · partial · interrupted") || strings.Contains(text, "Worker reply · final") {
		t.Fatalf("an interrupted reply was mislabelled:\n%s", text)
	}

	m.selectWorker(1)
	m.data.Workers[1].Name = "Duplicate imports"
	m.data.Workers[1].RequestIDs = append(m.data.Workers[1].RequestIDs, "r1")
	if text := strings.Join(conversation(m), "\n"); strings.Contains(text, "Reading anchor.") || !strings.Contains(text, "Summary.") {
		t.Fatalf("selection exposed another worker's history:\n%s", text)
	}
}

func TestConversationKeepsAnEarlierStepWhenLiveHistoryWouldBecomeAPreview(t *testing.T) {
	for _, top := range []string{"step", "prompt"} {
		t.Run(top, func(t *testing.T) {
			m := sectionConversation(80, 24)
			m.data.Workers[0].Status = "working"
			r := m.data.Requests["r1"]
			r.Status = "working"
			r.Reply = strings.Repeat("More response text.\n\n", 30)
			m.historySections = map[historySectionKey]historySectionMode{m.historyKey("w1", "r1", historyReply): historyFull}
			delete(m.data.Thinking, "r1")
			r.ToolGroups = []core.ToolGroup{{TurnID: "t", ItemID: "first", Kind: "exec", Call: "inspect report", Status: "failed"}}
			limit := max(4, m.historyHeight()-11)
			for step := 1; step < limit; step++ {
				r.ToolGroups = append(r.ToolGroups, core.ToolGroup{TurnID: "t", ItemID: fmt.Sprint(step), Kind: "read", Status: "completed"})
			}
			m.data.Requests["r1"] = r

			lines := m.historyLines(m.historyArea().w)
			index := indexOfLine(lines.text, "exec inspect report")
			if index < 0 {
				t.Fatal("the earlier step is missing before scrolling")
			}
			start := index
			if top == "prompt" {
				start = 0
			}
			m.scrollLines(start - m.historyStart(lines))
			if index >= m.historyStart(lines)+m.historyHeight() || index < m.historyStart(lines) {
				t.Fatal("the test must start with the earlier step visible")
			}
			row := index - m.historyStart(lines)
			r.ToolGroups = append(r.ToolGroups, core.ToolGroup{TurnID: "t", ItemID: "next", Kind: "exec", Call: "continue", Status: "running"})
			m.data.Requests["r1"] = r
			lines = m.historyLines(m.historyArea().w)
			if got := lines.text[m.historyStart(lines)+row]; !strings.Contains(got, "exec inspect report") {
				t.Fatalf("the new step moved the reading anchor to %q", ansi.Strip(got))
			}
		})
	}
}

func TestConversationLabelsLegacyMissingAndProtectedReasoning(t *testing.T) {
	m := sectionConversation(120, 32)
	request := m.data.Requests["r1"]
	request.Status, request.Reply, request.SubmittedAt = "working", "", time.Time{}
	request.Questions = []core.Question{{
		ID: "protected", State: "answered", Secret: true,
		Prompts: []worker.QuestionPrompt{{ID: "token", IsSecret: true}},
		Answers: worker.QuestionAnswers{"token": {"secret answer sentinel"}},
	}}
	m.data.Requests["r1"] = request
	m.data.Thinking["r1"] = []core.ThinkingBlock{
		{TurnID: "t", ItemID: "provider-text", Text: "Provider text without summary metadata.", FinishedAt: time.Now()},
		{TurnID: "t", ItemID: "progress", Text: "Intermediate update.", Message: true, FinishedAt: time.Now()},
	}
	m.data.Workers[0].RequestIDs = append(m.data.Workers[0].RequestIDs, "missing")
	for _, text := range []string{"started · 14:19:05", "Reasoning summary · unavailable", "Worker reply · pending", "Request details unavailable"} {
		find(t, m, text)
	}
	m.data.Thinking["r1"] = append(m.data.Thinking["r1"], core.ThinkingBlock{ItemID: "redacted", Withheld: true})
	find(t, m, "Reasoning summary · withheld")
	request.Reply = "A live reply fragment."
	m.data.Requests["r1"] = request
	find(t, m, "Worker reply · in progress")
	find(t, m, "A live reply fragment.")
	for _, raw := range []bool{false, true} {
		m.rawConversations = map[string]bool{"w1": raw}
		if text := strings.Join(conversation(m), "\n"); strings.Contains(text, "secret answer sentinel") {
			t.Fatalf("secret answer leaked in raw=%t mode:\n%s", raw, text)
		}
	}

	worker := m.data.Workers[0]
	worker.RequestIDs = []string{"r1"}
	worker.Closed = true
	m.archive = &archiveView{reading: true, workers: []local.ArchivedWorker{{
		Session: local.SessionInfo{ID: "archived"},
		ArchivedConversation: core.ArchivedConversation{
			Worker: worker, Requests: m.data.Requests, Thinking: m.data.Thinking,
		},
	}}}
	find(t, m, "Archived conversation")
	find(t, m, "Reasoning summary · withheld")
	x, y := find(t, m, "▾ Prompt")
	m = click(m, x, y)
	find(t, m, "▸ Prompt")
	if m.readResults["r1"] || m.readingResults["r1"] {
		t.Fatal("viewing the archive marked the result read")
	}
}

func TestConversationKeepsConfirmedMessagesAndFollowUpInRequestOrder(t *testing.T) {
	m := sectionConversation(120, 32)
	first, next := m.data.Requests["r1"], m.data.Requests["r2"]
	first.SentNow = append(first.SentNow, core.SentNowMessage{
		Sender: core.Coordinator, SentAt: first.SubmittedAt.Add(3 * time.Second),
		Text: "Check renamed appointments as well.", ConfirmedLate: true,
	})
	first.ToolGroups = append(first.ToolGroups, core.ToolGroup{
		Kind: "message sent now", ItemID: "sent-now-2", Call: first.SentNow[1].Text, Status: "completed",
	})
	next.Task, next.Sequence, next.Status = "Show the comparison in context.", 2, "completed"
	next.Reply, next.ResultRead = "The title comparison is on line 87.", true
	m.data.Workers[0].RequestIDs = []string{"r1", "r2"}
	m.data.Requests["r1"], m.data.Requests["r2"] = first, next
	m.toggleHistorySection(m.historyKey("w1", "r1", historyTimeline), true)
	lines := conversation(m)
	last := -1
	for _, want := range []string{"Find why the second import", "read Importer.swift", "I found the comparison.",
		"User · sent now", "Coordinator · sent now · confirmed late", "Importer.swift compares the title.",
		"Follow-up prompt · User · completed", "Show the comparison in context.", "The title comparison is on line 87."} {
		index := indexOfLine(lines, want)
		if index <= last {
			t.Fatalf("expected %q after row %d:\n%s", want, last, strings.Join(lines, "\n"))
		}
		last = index
	}
}
