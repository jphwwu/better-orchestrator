package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/muesli/termenv"
)

// headerRow is the text of the top border of the conversation box.
func headerRow(m model) string {
	g := m.geometry()
	line := screen(m)[g.history.y]
	return ansi.Truncate(ansi.TruncateLeft(line, g.history.x, ""), g.history.w, "")
}

func headerTestModel(t *testing.T, width int) model {
	t.Helper()
	m := flatTestModel(width, 30)
	m.clock = func() time.Time { return time.Unix(1_000_000, 0) }
	m.data.Workers[0].Usage = exampleWorkerUsage()
	request := m.data.Requests["r1"]
	request.Status, request.StartedAt = "working", time.Unix(1_000_000-41, 0)
	m.data.Requests["r1"] = request

	return m
}

func TestConversationHeaderIsOneLineAtFiftyEightyAndOneFifty(t *testing.T) {
	for _, tc := range []struct {
		width int
		want  string
	}{
		{150, "api · writing · astra 6.2 medium · ! ▓▓▓▓▓░ 84% · 0:41"},
		{80, "api · writing · astra 6.2 medium · ! ▓▓▓▓▓░ 84%"},
		{50, "api · astra 6.2 medium · ! ▓▓▓▓▓░ 84%"},
	} {
		m := headerTestModel(t, tc.width)
		row := headerRow(m)
		if !strings.Contains(row, "╭─ "+tc.want+" ") {
			t.Errorf("%d columns: header is %q, want it to hold %q", tc.width, row, tc.want)
		}

		// The numbers of the old five-line header are gone from the conversation.
		text := strings.Join(screen(m), "\n")
		for _, gone := range []string{"Latest ", "Lifetime ", "Reasoning medium", "Context "} {
			if strings.Contains(text, gone) {
				t.Errorf("%d columns: screen still shows %q:\n%s", tc.width, gone, text)
			}
		}
		if lines := screen(m); len(lines) != 30 {
			t.Errorf("%d columns: got %d rows, want 30", tc.width, len(lines))
		}
	}
}

func TestConversationHeaderTakesTheRowsOfTheOldNumbersForTheConversation(t *testing.T) {
	m := headerTestModel(t, 80)
	if rows := m.historyArea().h; rows < 17 {
		t.Fatalf("conversation area is %d rows high, want the five lines of numbers gone", rows)
	}
}

func TestConversationHeaderDropsPartsInAFixedOrderAndKeepsTheMeterLast(t *testing.T) {
	m := headerTestModel(t, 150)
	worker := m.data.Workers[0]

	var previous []string
	order := []string{"0:41", "writing", "medium", "6.2", "astra", "▓▓▓▓▓░"}
	for room := 80; room >= 12; room-- {
		header := ansi.Strip(m.conversationHeader(worker, room))
		if got := lipgloss.Width(header); got > room {
			t.Fatalf("room %d: header is %d cells wide: %q", room, got, header)
		}

		var present []string
		for _, part := range order {
			if strings.Contains(header, part) {
				present = append(present, part)
			}
		}

		// The parts go in the fixed order: what is left is always the end of the list,
		// and a part that went never comes back.
		if len(present) > 0 {
			first := slices.Index(order, present[0])
			if !slices.Equal(present, order[first:]) {
				t.Fatalf("room %d: parts %v are not the end of %v", room, present, order)
			}
		}
		if previous != nil && len(present) > len(previous) {
			t.Fatalf("room %d: a part came back (before %v, now %v)", room, previous, present)
		}
		previous = present
		if !strings.Contains(header, "api") && room >= 12 {
			t.Fatalf("room %d: the name is gone: %q", room, header)
		}
	}

	if got := ansi.Strip(m.conversationHeader(worker, 80)); !strings.Contains(got, "0:41") || !strings.Contains(got, "writing") {
		t.Fatalf("a wide header lacks parts: %q", got)
	}

	// Without the time, the role, the effort and the model, the meter is what is left,
	// first as a bar with a percentage, then as the percentage alone.
	for room, want := range map[int]string{20: "api · ! ▓▓▓▓▓░ 84%", 14: "api · ! 84%"} {
		if got := strings.TrimSpace(ansi.Strip(m.conversationHeader(worker, room))); got != want {
			t.Errorf("room %d: header = %q, want %q", room, got, want)
		}
	}
}

func TestConversationHeaderKeepsLongNamesInsideTheirRoom(t *testing.T) {
	m := headerTestModel(t, 50)
	worker := m.data.Workers[0]
	worker.Name = "A very long name\x1b[31m with 日本語日本語日本語 and an escape"
	for room := 4; room <= 70; room++ {
		header := m.conversationHeader(worker, room)
		if got := lipgloss.Width(header); got > room {
			t.Fatalf("room %d: header is %d cells wide: %q", room, got, ansi.Strip(header))
		}
		if strings.Contains(header, "\x1b[31m") {
			t.Fatalf("room %d: header passed an escape sequence on: %q", room, header)
		}
	}
}

func TestConversationHeaderMeterKeepsTheWarningColorAndMark(t *testing.T) {
	previous := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(previous) })

	m := headerTestModel(t, 150)
	s := m.theme()
	warningColor := lipgloss.NewStyle().Foreground(s.palette.warning).Bold(true).Render("x")
	warningColor, _, _ = strings.Cut(warningColor, "x")

	warned := m.conversationHeader(m.data.Workers[0], 100)
	if !strings.Contains(warned, warningColor) || !strings.Contains(ansi.Strip(warned), "! ▓") {
		t.Fatalf("a meter above the threshold lost its color or its mark: %q", warned)
	}

	for _, threshold := range []int{85, 0} {
		m.settings = &local.TUISettings{ContextWarningThreshold: threshold, WorkerGrouping: local.GroupFlat}
		calm := m.conversationHeader(m.data.Workers[0], 100)
		if strings.Contains(calm, warningColor) || strings.Contains(ansi.Strip(calm), "!") {
			t.Fatalf("threshold %d: a meter below it is still warned: %q", threshold, calm)
		}
	}
}

func TestHeaderOpensTheDetailViewByKeyAndByClick(t *testing.T) {
	m := headerTestModel(t, 150)
	conversation := strings.Join(screen(m), "\n")
	if !strings.Contains(conversation, "Implement the feature.") {
		t.Fatalf("the conversation is missing:\n%s", conversation)
	}

	opened := shortcut(m, tea.KeyCtrlE)
	text := strings.Join(screen(opened), "\n")
	if !strings.Contains(text, "Lifetime 480000 tokens") || strings.Contains(text, "Implement the feature.") {
		t.Fatalf("Ctrl+E did not swap the conversation for the details:\n%s", text)
	}
	if !strings.Contains(headerRow(opened), "api · writing") {
		t.Fatalf("the header disappeared in the detail view: %q", headerRow(opened))
	}
	if closed := shortcut(opened, tea.KeyCtrlE); strings.Contains(strings.Join(screen(closed), "\n"), "Lifetime") {
		t.Fatal("Ctrl+E did not close the detail view")
	}
	if closed := shortcut(opened, tea.KeyEsc); strings.Contains(strings.Join(screen(closed), "\n"), "Lifetime") {
		t.Fatal("Esc did not close the detail view")
	}

	g := m.geometry()
	clicked := click(m, g.history.x+6, g.history.y)
	if !strings.Contains(strings.Join(screen(clicked), "\n"), "Lifetime 480000 tokens") {
		t.Fatal("a click on the header did not open the detail view")
	}
	if again := click(clicked, g.history.x+6, g.history.y); strings.Contains(strings.Join(screen(again), "\n"), "Lifetime") {
		t.Fatal("a second click on the header did not close the detail view")
	}

	// The detail view belongs to one worker.
	next := shortcut(opened, tea.KeyDown)
	if strings.Contains(strings.Join(screen(next), "\n"), "Lifetime") {
		t.Fatal("the detail view stayed open on another worker")
	}
}

func TestPlanLimitLinesStayAboveTheHeaderAndTheDetailView(t *testing.T) {
	for _, width := range []int{150, 80, 50} {
		m := headerTestModel(t, width)
		m.data.PlanLimits = &core.PlanLimits{
			PlanLimits: codex.PlanLimits{PlanType: "plus", Primary: &codex.RateLimitWindow{UsedPercent: 5}},
			ReceivedAt: time.Unix(1_000_000, 0),
		}

		for _, opened := range []bool{false, true} {
			if opened {
				m = shortcut(m, tea.KeyCtrlE)
			}

			lines := screen(m)
			if !strings.Contains(lines[1], "Codex plus") {
				t.Errorf("%d columns, detail %t: plan limits are not the second row: %q", width, opened, lines[1])
			}
			if !strings.Contains(headerRow(m), "api") {
				t.Errorf("%d columns, detail %t: the header is gone: %q", width, opened, headerRow(m))
			}
		}
	}
}

func TestDetailViewScrollsWhenItDoesNotFit(t *testing.T) {
	m := headerTestModel(t, 80)
	m.height = 14
	m = shortcut(m, tea.KeyCtrlE)
	if text := strings.Join(screen(m), "\n"); strings.Contains(text, "Lifetime ·") {
		t.Fatalf("a short terminal shows the whole detail view:\n%s", text)
	}

	for range 5 {
		m = shortcut(m, tea.KeyPgDown)
	}
	if text := strings.Join(screen(m), "\n"); !strings.Contains(text, "Lifetime ·") {
		t.Fatalf("scrolling does not reach the end of the detail view:\n%s", text)
	}
}

// TestWorkerHeaderStaysVisibleWhenConversationScrolls is the one-line
// header's version of the old status block test: scrolling the conversation
// never moves or hides the worker's name, model and context meter.
func TestWorkerHeaderStaysVisibleWhenConversationScrolls(t *testing.T) {
	for _, width := range []int{150, 80, 50} {
		m := headerTestModel(t, width)
		m.height = 24
		request := m.data.Requests["r2"]
		request.Reply = strings.Repeat("Output from the worker.\n", 40)
		m.data.Requests["r2"] = request
		m.historySections = map[historySectionKey]historySectionMode{m.historyKey("w1", "r2", historyReply): historyFull}

		want := headerRow(m)
		if !strings.Contains(want, "astra 6.2 medium · ! ▓▓▓▓▓░ 84%") {
			t.Fatalf("%d columns: header is %q", width, want)
		}
		for _, key := range []tea.KeyType{tea.KeyPgUp, tea.KeyPgUp, tea.KeyPgDown} {
			next, _ := m.Update(tea.KeyMsg{Type: key})
			m = next.(model)
			if got := headerRow(m); got != want {
				t.Errorf("%d columns: after %s the header is %q, was %q", width, tea.KeyMsg{Type: key}, got, want)
			}

			lines := screen(m)
			if len(lines) != 24 {
				t.Errorf("%d columns: got %d rows, want 24", width, len(lines))
			}
			for _, line := range lines {
				if lipgloss.Width(line) > width {
					t.Errorf("%d columns: a row is %d cells wide: %q", width, lipgloss.Width(line), line)
				}
			}
		}
		if m.offset == 0 {
			t.Errorf("%d columns: the conversation did not scroll", width)
		}
	}
}

func TestContextUsageReadsTheSameOnEveryScreen(t *testing.T) {
	withoutSettings(t)
	m := headerTestModel(t, 150)
	percent := 42.5
	m.data.Workers[0].Usage.ContextPercent = &percent

	if row := headerRow(m); !strings.Contains(row, " 43%") {
		t.Errorf("the header reads %q", row)
	}
	if card := workerModelSummary(m.data.Workers[0], 40); !strings.HasSuffix(card, " 43%") {
		t.Errorf("the card reads %q", card)
	}
	if cell := m.contextCell(m.data.Workers[0]); cell != "43%" {
		t.Errorf("the Inbox table reads %q", cell)
	}

	m = shortcut(m, tea.KeyCtrlE)
	text := strings.Join(screen(m), "\n")
	if !strings.Contains(text, "Context 43%") {
		t.Errorf("the details lack %q:\n%s", "Context 43%", text)
	}
	m = shortcut(m, tea.KeyCtrlE)
	m.inboxOpen = true
	if text := strings.Join(screen(m), "\n"); !strings.Contains(text, "43%") || strings.Contains(text, "42%") {
		t.Errorf("the Inbox reads the usage differently:\n%s", text)
	}
}
