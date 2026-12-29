package tui

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/worker"
	"github.com/muesli/termenv"
)

var cardNow = time.Unix(1_000_000, 0)

// cardModel has a working writer with a branch and a reviewer that waits for
// an approval, on a fixed clock.
func cardModel(width, height int, grouping local.WorkerGrouping) model {
	m := testModel(width, height)
	m.sessions[0].info.Shared = true
	m.settings = &local.TUISettings{WorkerGrouping: grouping, ContextWarningThreshold: local.DefaultContextWarningThreshold}
	m.clock = func() time.Time { return cardNow }
	m.markdown = newMarkdownCache()
	m.changeCounts = map[string]changeCount{"w1": {changed: 1, untracked: 2, known: true}}

	writer := &m.data.Workers[0]
	writer.Worktree = &core.Worktree{Path: "/worktrees/api", Branch: "better-orchestrator/worker_X3UH"}
	started := m.data.Requests["r1"]
	started.Status, started.StartedAt = "working", cardNow.Add(-41*time.Second)
	m.data.Requests["r1"] = started

	m.data.Workers[1].Status = "awaiting approval"
	waiting := m.data.Requests["r3"]
	waiting.Approvals = []core.Approval{{ID: "approval", State: "pending", RequestedAt: cardNow.Add(-125 * time.Second)}}
	m.data.Requests["r3"] = waiting

	return m
}

// cardStateModel puts one worker in each of the five states: w1 needs the
// user, w2 works, and three more are failed, unread and ready.
func cardStateModel() model {
	m := testModel(150, 40)
	m.clock = func() time.Time { return cardNow }
	add := func(id, status string, request core.Request) {
		request.Receipt = core.Receipt{WorkerID: id, RequestID: "request-" + id}
		m.data.Requests[request.RequestID] = request
		m.data.Workers = append(m.data.Workers, core.Worker{ID: id, Status: status, WorkerIdentity: core.WorkerIdentity{Name: id},
			LatestRequestID: request.RequestID, RequestIDs: []string{request.RequestID}})
	}

	m.data.Workers = nil
	add("needs", "awaiting approval", core.Request{Status: "working", Approvals: []core.Approval{{ID: "approval", State: "pending"}}})
	add("works", "working", core.Request{Status: "working", StartedAt: cardNow.Add(-time.Minute)})
	add("failed", "ready", core.Request{Status: "failed", Error: "boom", ResultRead: true})
	add("unread", "ready", core.Request{Status: "completed", Reply: "Done."})
	add("ready", "ready", core.Request{Status: "completed", Reply: "Done.", ResultRead: true})

	return m
}

func TestWorkerStateFollowsApprovalsQuestionsFailuresAndUnreadReplies(t *testing.T) {
	m := cardStateModel()
	want := map[string]workerState{"needs": stateNeedsYou, "works": stateWorking, "failed": stateFailed, "unread": stateReplyUnread, "ready": stateReady}
	for _, worker := range m.data.Workers {
		if got := m.workerState(worker); got != want[worker.ID] {
			t.Errorf("%s: state = %v, want %v", worker.ID, got, want[worker.ID])
		}
	}

	question := m.data.Requests["request-ready"]
	question.Questions = []core.Question{{ID: "question", State: "pending"}}
	m.data.Requests["request-ready"] = question
	if got := m.workerState(m.data.Workers[4]); got != stateNeedsYou {
		t.Errorf("a pending worker question leaves the state at %v, want needs you", got)
	}

	unreadFailure := m.data.Requests["request-failed"]
	unreadFailure.ResultRead = false
	m.data.Requests["request-failed"] = unreadFailure
	if got := m.workerState(m.data.Workers[2]); got != stateFailed {
		t.Errorf("an unread failure has state %v, want failed", got)
	}
}

func TestFiveStatesHaveDifferentGlyphsAndColorsInEveryTheme(t *testing.T) {
	var glyphs []string
	for _, state := range workerStates {
		if slices.Contains(glyphs, state.glyph()) {
			t.Errorf("glyph %q is used twice", state.glyph())
		}
		glyphs = append(glyphs, state.glyph())
	}

	for index := range themes {
		s := &themes[index]
		colors := map[string]workerState{}
		for _, state := range workerStates {
			key := fmt.Sprintf("%#v", state.color(s))
			if other, taken := colors[key]; taken {
				t.Errorf("%s: states %v and %v share the color %s", s.name, other, state, key)
			}
			colors[key] = state
		}
	}
}

func TestWorkerCardsColorTheStateGlyphFromTheTheme(t *testing.T) {
	previous := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(previous) })

	for _, grouping := range []local.WorkerGrouping{local.GroupFlat, local.GroupByConversation} {
		for index := range themes {
			s := &themes[index]
			m := cardStateModel()
			m.width = 150
			m.settings = &local.TUISettings{WorkerGrouping: grouping, Theme: s.id}
			g := m.geometry()
			text := strings.Join(m.workerList(g.workers.w-4, g), "\n")
			for index, worker := range m.data.Workers {
				if grouping != local.GroupFlat && index == m.selected {
					// A selected row adds its background to the same escape sequence.
					continue
				}

				state := m.workerState(worker)
				colored, _, _ := strings.Cut(lipgloss.NewStyle().Foreground(state.color(s)).Render("x"), "x")
				if !strings.Contains(text, colored+state.glyph()) {
					t.Errorf("%s, %s: the card of %q lacks its colored glyph %q", s.name, grouping, worker.ID, state.glyph())
				}
			}
		}
	}
}

func TestWorkingCardShowsTheRunningTimeAndTicksWithoutParsingTheConversationAgain(t *testing.T) {
	if refreshInterval > time.Second {
		t.Fatalf("the screen refreshes every %v, so a time could stand still for a second", refreshInterval)
	}

	for _, grouping := range []local.WorkerGrouping{local.GroupFlat, local.GroupByConversation} {
		m := cardModel(120, 30, grouping)
		m = markdownConversation(m)
		before := strings.Join(screen(m), "\n")
		if !strings.Contains(before, "working · 0:41") || !strings.Contains(before, "awaiting approval · 2:05") {
			t.Fatalf("%s: cards lack the running time or the waiting time:\n%s", grouping, before)
		}

		parsed := len(m.markdown.entries)
		if parsed == 0 {
			t.Fatal("the conversation was not rendered through the cache")
		}

		m.clock = func() time.Time { return cardNow.Add(time.Second) }
		after := strings.Join(screen(m), "\n")
		if !strings.Contains(after, "working · 0:42") || !strings.Contains(after, "awaiting approval · 2:06") {
			t.Fatalf("%s: the times did not advance by a second:\n%s", grouping, after)
		}
		if len(m.markdown.entries) != parsed {
			t.Fatalf("%s: a tick of the clock parsed the conversation again (%d entries, was %d)", grouping, len(m.markdown.entries), parsed)
		}
	}
}

// markdownConversation renders the conversation once, which fills the cache.
func markdownConversation(m model) model {
	_ = m.View()
	return m
}

func TestFormatElapsed(t *testing.T) {
	for duration, want := range map[time.Duration]string{
		-time.Second: "0:00", 41 * time.Second: "0:41", 125 * time.Second: "2:05",
		time.Hour + 2*time.Minute + 3*time.Second: "1:02:03", 49*time.Hour + 5*time.Minute: "2d 1h",
	} {
		if got := formatElapsed(duration); got != want {
			t.Errorf("formatElapsed(%v) = %q, want %q", duration, got, want)
		}
	}
}

func TestWritingWorkersShowBranchAndChangesInEveryGroupingView(t *testing.T) {
	for _, grouping := range []local.WorkerGrouping{local.GroupByConversation, local.GroupByRun, local.GroupByState, local.GroupFlat} {
		for _, width := range []int{150, 80} {
			m := cardModel(width, 30, grouping)
			text := strings.Join(screen(m), "\n")
			// The counts show everywhere. The 23 cells of a card at 80 columns
			// shorten the branch. Grouped rows give space to the runtime
			// and model first. The state view also shows the conversation.
			branch := "⎇ worker_X3UH  +2 ~1"
			switch {
			case grouping == local.GroupFlat && width == 80:
				branch = "rker_X3UH  +2 ~1"
			case grouping == local.GroupByState || width == 80:
				branch = "⎇ +2 ~1 · "
			case grouping != local.GroupFlat:
				branch = "⎇ …er_X3UH  +2 ~1"
			}
			for _, want := range []string{branch, "◉ docs", "● api", "working · 0:41"} {
				if !strings.Contains(text, want) {
					t.Errorf("%s at %d columns: screen lacks %q:\n%s", grouping, width, want, text)
				}
			}
			if strings.Contains(text, "better-orchestrator/worker_X3UH") {
				t.Errorf("%s at %d columns: the branch kept its directory:\n%s", grouping, width, text)
			}
		}
	}
}

// realBranch is a worker's own branch as the service names it: 33 cells after
// the directory part.
const realBranch = "better-orchestrator/worker_5S2OSWONZYPCFQ543BX2KALHON"

func TestAWorkersOwnBranchLeavesTheRowToTheCountsTheRuntimeAndTheModel(t *testing.T) {
	for _, grouping := range []local.WorkerGrouping{local.GroupByConversation, local.GroupByRun} {
		for width, want := range map[int]string{
			80:  "⎇ +2 ~1 · Codex · sol ",
			92:  "⎇ +2 ~1 · Codex · sol ",
			150: "⎇ …2KALHON  +2 ~1 · Codex · sol 6.2 · medium ",
		} {
			m := cardModel(width, 30, grouping)
			m.data.Workers[0].Worktree.Branch = realBranch
			text := strings.Join(screen(m), "\n")
			if !strings.Contains(text, want) {
				t.Errorf("%s at %d columns: screen lacks %q:\n%s", grouping, width, want, text)
			}
		}
	}

	// The bordered card has a row for the branch alone, and caps the name too.
	m := cardModel(150, 30, local.GroupFlat)
	m.data.Workers[0].Worktree.Branch = realBranch
	find(t, m, "│ ⎇ …43BX2KALHON  +2 ~1 ")
}

func TestABranchWithoutCountsOrRoomForItsNameLeavesNoGlyphBehind(t *testing.T) {
	m := cardModel(80, 30, local.GroupByRun)
	m.data.Workers[0].Worktree.Branch = realBranch
	m.changeCounts = nil
	text := strings.Join(screen(m), "\n")
	if strings.Contains(text, "⎇") || !strings.Contains(text, "Codex · sol 6.2 · medium") {
		t.Errorf("the row without counts is not the plain row:\n%s", text)
	}
}

func TestJoinFittingDropsWhatDoesNotFitInsteadOfLeavingAStub(t *testing.T) {
	parts := textParts("Codex", "", "sol", "17%", "Running go test ./...")
	for width, want := range map[int]string{
		80: "Codex · sol · 17% · Running go test ./...",
		30: "Codex · sol · 17% · Running g…",
		27: "Codex · sol · 17%",
		16: "Codex · sol",
		8:  "Codex",
		3:  "Co…",
	} {
		if got := joinFitting(parts, width); got != want {
			t.Errorf("joinFitting at %d cells = %q, want %q", width, got, want)
		}
	}
	if got := joinFitting(parts, 0); got != "" {
		t.Errorf("joinFitting without room = %q, want nothing", got)
	}
}

func TestBranchRowGivesWayInAFixedOrder(t *testing.T) {
	s := testModel(80, 30).theme()
	plain := lipgloss.NewStyle()
	info := cardInfo{branch: realBranch, counts: changeCount{untracked: 0, changed: 15, known: true}}
	parts := textParts("Codex", "sol", "17%")

	// "⎇ +0 ~15 · Codex · sol · 17%" is 28 cells. The name needs two cells of
	// gap and seven of its own; the activity is cut in eight cells or more.
	for width, want := range map[int]string{
		19: "⎇ +0 ~15 · Codex",
		22: "⎇ +0 ~15 · Codex · sol",
		28: "⎇ +0 ~15 · Codex · sol · 17%",
		36: "⎇ +0 ~15 · Codex · sol · 17%",
		37: "⎇ …KALHON  +0 ~15 · Codex · sol · 17%",
		42: "⎇ …43BX2KALHON  +0 ~15 · Codex · sol · 17%",
		52: "⎇ …43BX2KALHON  +0 ~15 · Codex · sol · 17%",
		53: "⎇ …43BX2KALHON  +0 ~15 · Codex · sol · 17% · Running…",
		80: "⎇ …43BX2KALHON  +0 ~15 · Codex · sol · 17% · Running go test",
	} {
		got := ansi.Strip(s.branchThen(info, width, parts, "Running go test", plain, plain))
		if got != want {
			t.Errorf("row at %d cells = %q, want %q", width, got, want)
		}
		if lipgloss.Width(got) > width {
			t.Errorf("row at %d cells is %d cells wide", width, lipgloss.Width(got))
		}
	}

	// Without counts the glyph never stands alone, and without parts no
	// separator is left behind.
	info.counts = changeCount{}
	for width, want := range map[int]string{
		19: "Codex · sol · 17%",
		28: "Codex · sol · 17% · Running…",
		29: "⎇ …KALHON · Codex · sol · 17%",
	} {
		if got := ansi.Strip(s.branchThen(info, width, parts, "Running go test", plain, plain)); got != want {
			t.Errorf("row without counts at %d cells = %q, want %q", width, got, want)
		}
	}
	if got := ansi.Strip(s.branchThen(info, 40, nil, "", plain, plain)); got != "⎇ …43BX2KALHON" {
		t.Errorf("row of a branch alone = %q", got)
	}

	// The bordered card gives the branch a row of its own, with the same cap
	// and least room for the name, and no row for a glyph alone.
	info.counts = changeCount{untracked: 123, changed: 4567, known: true}
	for width, want := range map[int]string{
		50: "⎇ …43BX2KALHON  +123 ~4567",
		26: "⎇ …43BX2KALHON  +123 ~4567",
		25: "⎇ …3BX2KALHON  +123 ~4567",
		21: "⎇ …KALHON  +123 ~4567",
		20: "⎇ +123 ~4567",
	} {
		if got := ansi.Strip(s.branchRow(info, width, plain)); got != want {
			t.Errorf("branch row at %d cells = %q, want %q", width, got, want)
		}
	}
	info.counts = changeCount{}
	if got := s.branchRow(info, 8, plain); got != "" {
		t.Errorf("branch row without counts or room = %q, want none", got)
	}
}

func TestStateViewKeepsTheConversationBeforeTheRuntime(t *testing.T) {
	m := cardModel(92, 30, local.GroupByState)
	m.data.Workers[0].Worktree.Branch = realBranch
	find(t, m, "⎇ +2 ~1 · No conv… · Codex ")
}

func TestShortFlatListCutsTheModelFromItsEffort(t *testing.T) {
	m := cardModel(92, 8, local.GroupFlat)
	m.data.Workers[0].Worktree.Branch = realBranch
	m.changeCounts["w1"] = changeCount{changed: 15, known: true}
	find(t, m, "⎇ +0 ~15 · Codex · sol ")
}

func TestConversationShowsTheStateOfTheWorkersCardAboveTheComposer(t *testing.T) {
	m := cardStateModel()
	m.data.Workers = append(m.data.Workers, core.Worker{ID: "gone", Status: "interrupted", WorkerIdentity: core.WorkerIdentity{Name: "gone"}})
	assertStatus := func(want string) {
		t.Helper()
		body := m.historyBody()
		status := body[len(body)-m.composerRows()-1]
		if !strings.HasPrefix(ansi.Strip(status), want) {
			t.Errorf("conversation status = %q, want prefix %q", ansi.Strip(status), want)
		}
	}
	for index, want := range []string{"◉ awaiting approval", "● working", "✕ failed", "◐ ready, unread", "○ ready, read", "○ interrupted"} {
		m.selected = index
		assertStatus(want)
	}

	// A status the states do not tell apart keeps its word next to the glyph.
	m.selected = 3
	m.data.Workers[3].Status = "interrupted"
	assertStatus("◐ interrupted")
}

func TestWorktreePathWrapsAfterASlash(t *testing.T) {
	path := "Worktree /Users/someone/.better-orchestrator/worktrees/worker_YS22PS4SNJUDNKXNOOABCDEFGH"
	got := wrapPath(path, 59, lipgloss.NewStyle())
	want := []string{"Worktree /Users/someone/.better-orchestrator/worktrees/", "worker_YS22PS4SNJUDNKXNOOABCDEFGH"}
	if !slices.Equal(got, want) {
		t.Errorf("wrapPath = %q, want %q", got, want)
	}

	// A name longer than a line still wraps inside, and nothing is lost.
	narrow := wrapPath(path, 20, lipgloss.NewStyle())
	for _, line := range narrow {
		if lipgloss.Width(line) > 20 {
			t.Errorf("line %q is wider than 20 cells", line)
		}
	}
	if strings.Join(narrow, "") != path {
		t.Errorf("wrapPath lost text: %q", narrow)
	}
}

func TestSecondRowDropsTheBranchAtNarrowWidthsBeforeTheNameGivesWay(t *testing.T) {
	for _, grouping := range []local.WorkerGrouping{local.GroupByConversation, local.GroupFlat} {
		for _, width := range []int{64, 50} {
			m := cardModel(width, 30, grouping)
			m.data.Workers[0].Name = "durations-bo"
			text := strings.Join(screen(m), "\n")
			if strings.Contains(text, "⎇") {
				t.Errorf("%s at %d columns: the branch is still shown:\n%s", grouping, width, text)
			}
			if !strings.Contains(text, "● durations-bo") || !strings.Contains(text, "working · 0:41") {
				t.Errorf("%s at %d columns: the name, the state or the time is gone:\n%s", grouping, width, text)
			}
		}
	}

	if !strings.Contains(strings.Join(screen(cardModel(65, 30, local.GroupFlat)), "\n"), "⎇ …") {
		t.Error("at 65 columns the branch is not shown yet")
	}
}

func TestCardsStayInsideTheirPaneWithUntrustedNamesAndBranches(t *testing.T) {
	hostile := "\x1b[31mred\x1b[0m 日本語日本語日本語日本語 " + strings.Repeat("long-", 20) + "\u202e"
	for _, grouping := range []local.WorkerGrouping{local.GroupByConversation, local.GroupByRun, local.GroupByState, local.GroupFlat} {
		for _, width := range []int{150, 80, 65, 64, 50, 36} {
			m := cardModel(width, 30, grouping)
			m.data.Workers[0].Name = hostile
			m.data.Workers[0].Worktree.Branch = "feature/" + hostile
			m.data.Workers[1].Name = hostile
			m.data.Workers[1].Kind, m.data.Workers[1].LatestActivity = hostile, hostile

			g := m.geometry()
			for row, line := range m.workerList(g.workers.w-4, g) {
				if got := lipgloss.Width(line); got > g.workers.w-4 {
					t.Errorf("%s at %d columns: list row %d is %d cells wide, pane is %d", grouping, width, row, got, g.workers.w-4)
				}
			}
			for row, line := range strings.Split(m.View(), "\n") {
				if got := lipgloss.Width(line); got > width {
					t.Errorf("%s at %d columns: screen row %d is %d cells wide", grouping, width, row, got)
				}
				if strings.Contains(ansi.Strip(line), "\x1b") || strings.ContainsRune(line, '\u202e') {
					t.Errorf("%s at %d columns: row %d passes a control sequence on: %q", grouping, width, row, line)
				}
			}
		}
	}
}

func TestCardsKeepTheirHeight(t *testing.T) {
	for _, width := range []int{150, 80} {
		m := cardModel(width, 30, local.GroupFlat)
		g := m.geometry()
		lines := m.workerList(g.workers.w-4, g)
		if len(lines) != 2*workerCardRows {
			t.Errorf("%d columns: two cards take %d rows, want %d", width, len(lines), 2*workerCardRows)
		}
	}
}

func TestChangeCountsCountEachChangedFileOnce(t *testing.T) {
	got := countChanges(core.WorktreeChanges{
		Committed: core.ChangeSet{Files: []string{"a.go", "b.go"}},
		Staged:    core.ChangeSet{Files: []string{"b.go"}},
		Unstaged:  core.ChangeSet{Files: []string{"b.go", "c.go"}},
		Untracked: []string{"new.txt", "other.txt"},
	})
	if want := (changeCount{changed: 3, untracked: 2, known: true}); got != want {
		t.Errorf("countChanges = %+v, want %+v", got, want)
	}
	if got := countChanges(core.WorktreeChanges{Unavailable: "Worktree has been removed"}); got.known {
		t.Errorf("an unavailable worktree counts as known: %+v", got)
	}
}

func TestChangeCountsLoadOffTheUpdateLoopAndAppearOnTheCard(t *testing.T) {
	m := cardModel(150, 30, local.GroupFlat)
	m.changeCounts = nil
	m.client = &local.Client{}
	find(t, m, "⎇ worker_X3UH")
	if strings.Contains(strings.Join(screen(m), "\n"), "+2 ~1") {
		t.Fatal("counts show before anything was counted")
	}

	next, cmd := m.Update(snapshotMessage{sessionID: m.current, client: m.client, data: m.data})
	m = next.(model)
	if cmd == nil || !m.countLoads["w1"] {
		t.Fatal("the first snapshot did not start a count as a command")
	}
	if m.countLoads["w2"] {
		t.Fatal("a worker without a worktree was counted")
	}

	// The rendering never waits for a count.
	find(t, m, "⎇ worker_X3UH")

	// A second snapshot while the count runs starts no second one.
	_, again := m.refreshChangeCountsCopy()
	if again {
		t.Fatal("a second count started while the first one runs")
	}

	next, _ = m.Update(changeCountMessage{workerID: "w1", data: core.WorktreeChanges{
		Unstaged: core.ChangeSet{Files: []string{"a.go"}}, Untracked: []string{"b", "c"},
	}})
	m = next.(model)
	find(t, m, "⎇ worker_X3UH  +2 ~1")

	next, _ = m.Update(changeCountMessage{workerID: "w1", err: fmt.Errorf("timeout")})
	m = next.(model)
	text := strings.Join(screen(m), "\n")
	if !strings.Contains(text, "⎇ worker_X3UH") || strings.Contains(text, "+2 ~1") || m.countLoads["w1"] {
		t.Fatalf("a failed count should leave the branch alone and the counts out:\n%s", text)
	}

	next, _ = m.Update(changeCountMessage{workerID: "w1", data: core.WorktreeChanges{}})
	find(t, next.(model), "⎇ worker_X3UH  clean")
}

// refreshChangeCountsCopy runs the refresh on a copy and reports whether it
// started any command.
func (m model) refreshChangeCountsCopy() (model, bool) {
	cmd := m.refreshChangeCounts()
	return m, cmd != nil
}

func TestChangeCountsRefreshWhenARequestEnds(t *testing.T) {
	m := cardModel(150, 30, local.GroupFlat)
	m.client = &local.Client{}

	// The writer works: it is counted once, then left alone.
	next, _ := m.Update(snapshotMessage{sessionID: m.current, client: m.client, data: m.data})
	m = next.(model)
	m.countLoads = nil
	next, cmd := m.Update(snapshotMessage{sessionID: m.current, client: m.client, data: m.data})
	m = next.(model)
	if m.countLoads["w1"] {
		t.Fatal("a running request was counted again")
	}
	_ = cmd

	// The request ends: the worker is ready and its files are counted again.
	ended := m.data
	ended.Workers = slices.Clone(ended.Workers)
	ended.Workers[0].Status = "ready"
	next, cmd = m.Update(snapshotMessage{sessionID: m.current, client: m.client, data: ended})
	m = next.(model)
	if cmd == nil || !m.countLoads["w1"] {
		t.Fatal("the end of a request did not start a count")
	}

	// Another snapshot of the idle worker does not.
	m.countLoads = nil
	next, _ = m.Update(snapshotMessage{sessionID: m.current, client: m.client, data: ended})
	if next.(model).countLoads["w1"] {
		t.Fatal("an idle worker was counted again")
	}
}

func TestRefreshInTheChangesViewUpdatesTheCardCounts(t *testing.T) {
	m := cardModel(150, 30, local.GroupFlat)
	m.client = &local.Client{}
	m.data.Workers[0].Status = "ready"

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyF10})
	m = next.(model)
	load := m.changes.load
	next, _ = m.Update(worktreeChangesMessage{load: load, data: core.WorktreeChanges{Untracked: []string{"a", "b", "c"}}})
	m = next.(model)
	if got := m.changeCounts["w1"]; got != (changeCount{untracked: 3, known: true}) {
		t.Fatalf("opening F10 left the counts at %+v", got)
	}

	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("R")})
	m = next.(model)
	if cmd == nil || m.changes.load == nil || m.changes.load == load {
		t.Fatal("R did not inspect the worktree again")
	}
	next, _ = m.Update(worktreeChangesMessage{load: m.changes.load, data: core.WorktreeChanges{
		Staged: core.ChangeSet{Files: []string{"a"}}, Untracked: []string{"a", "b", "c", "d"},
	}})
	if got := next.(model).changeCounts["w1"]; got != (changeCount{changed: 1, untracked: 4, known: true}) {
		t.Fatalf("R left the counts at %+v", got)
	}
}

func TestTabHeaderCountsWorkersThatNeedYouAndWorkersThatWork(t *testing.T) {
	m := cardModel(150, 30, local.GroupFlat)
	m.sessions[0].data = m.data
	header := screen(m)[0]
	if !strings.Contains(header, "better-orchestrator ◉1 ●1") {
		t.Fatalf("the current tab does not count its workers: %q", header)
	}

	// A worker with a question counts like one with an approval, and so does a second one.
	m.data.Workers = append(m.data.Workers, core.Worker{ID: "w3", Status: "awaiting answer", RequestIDs: []string{"r4"}})
	m.data.Requests["r4"] = core.Request{Receipt: core.Receipt{WorkerID: "w3", RequestID: "r4"},
		Questions: []core.Question{{ID: "q", State: "pending"}}}
	if header := screen(m)[0]; !strings.Contains(header, "better-orchestrator ◉2 ●1") {
		t.Fatalf("a worker question is not counted: %q", header)
	}

	// Other sessions count from their last discovery.
	m.sessions[1].data = core.Snapshot{
		Workers:  []core.Worker{{ID: "x", Status: "working"}, {ID: "y", Status: "working"}},
		Requests: map[string]core.Request{},
	}
	if header := screen(m)[0]; !strings.Contains(header, "website ●2") {
		t.Fatalf("another tab does not count its working workers: %q", header)
	}
}

func TestALongBranchLeavesRoomForTheRuntimeAndTheNameKeepsItsWidth(t *testing.T) {
	m := cardModel(120, 30, local.GroupByConversation)
	m.data.Workers[0].Worktree.Branch = "better-orchestrator/worker_VASOHCS2U3QJCNWATM6RTNYFSS"
	m.data.Workers[0].Runtime = core.RuntimeOpenCode
	if text := strings.Join(screen(m), "\n"); !strings.Contains(text, "OpenCode") {
		t.Errorf("a long branch pushed the runtime out:\n%s", text)
	}

	m = cardModel(120, 30, local.GroupByConversation)
	m.data.Workers[1].Name = "project-two-worker"
	if text := strings.Join(screen(m), "\n"); !strings.Contains(text, "project-two-worker") {
		t.Errorf("the state word cut the worker's name:\n%s", text)
	}
}

func TestFinishedWriterCardsMarkOnlyKnownZeroCommitsInAutoMode(t *testing.T) {
	for _, tc := range []struct {
		name, role, commit, fields string
		marked                     bool
	}{
		{"auto", "writing", "auto", `"commits":0,"uncommitted":true`, true},
		{"never", "writing", "never", `"commits":0,"uncommitted":true`, false},
		{"read-only", "read-only", "auto", `"commits":0,"uncommitted":true`, false},
		{"committed", "writing", "auto", `"commits":1,"uncommitted":false`, false},
		{"unknown", "writing", "auto", `"worktree_outcome":"unknown"`, false},
		{"old history", "writing", "auto", `"finished_revision":{"head":"older"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := cardStateModel()
			m.data.Workers = m.data.Workers[4:]
			w := &m.data.Workers[0]
			w.Role, w.Commit = tc.role, worker.CommitMode(tc.commit)
			request := m.data.Requests[w.LatestRequestID]
			if err := json.Unmarshal([]byte(`{`+tc.fields+`}`), &request); err != nil {
				t.Fatal(err)
			}
			m.data.Requests[w.LatestRequestID] = request
			if got := strings.Contains(strings.Join(screen(m), "\n"), "no commit"); got != tc.marked {
				t.Fatalf("no commit marker = %t, want %t", got, tc.marked)
			}
			if got := strings.Contains(strings.Join(screen(m), "\n"), "commit unknown"); got != (tc.name == "unknown") {
				t.Fatalf("commit unknown marker = %t", got)
			}
		})
	}
}
