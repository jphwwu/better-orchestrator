package tui

import (
	"regexp"
	"strings"
	"testing"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// A reply as a worker writes it: Markdown, with links to files in its worktree.
const durationsReply = "Added `parse_duration` in " +
	"[durations.py](/private/tmp/ws/bo/worktrees/worker_X/durations.py) and unit tests in " +
	"[test_durations.py](/private/tmp/ws/bo/worktrees/worker_X/test_durations.py). " +
	"It rejects negative values and an empty string, so callers reach the network never."

// markdownModel is a flat view of two workers whose first request carries the reply.
func markdownModel(width, height int, reply string) model {
	m := flatTestModel(width, height)
	m.data.Workers[0].Worktree = &core.Worktree{Path: "/tmp/ws/bo/worktrees/worker_X"}
	request := m.data.Requests["r1"]
	request.Reply = reply
	m.data.Requests["r1"] = request
	// Markdown assertions inspect the complete source, including lines past
	// the default conversation preview.
	m.historySections = map[historySectionKey]historySectionMode{
		m.historyKey("w1", "r1", historyPrompt): historyFull,
		m.historyKey("w1", "r1", historyReply):  historyFull,
	}

	return m
}

// conversation is the text of the selected worker's history, without styles.
func conversation(m model) []string {
	var lines []string
	for _, line := range m.historyLines(m.historyArea().w).text {
		lines = append(lines, ansi.Strip(line))
	}

	return lines
}

// words are the whitespace separated words of the history lines, without the
// bars that mark who wrote them.
func words(lines []string) map[string]bool {
	found := make(map[string]bool)
	for _, line := range lines {
		for _, word := range strings.Fields(strings.TrimPrefix(line, "│")) {
			found[word] = true
		}
	}

	return found
}

func TestReplyRendersWithoutLinkTargetsOrBackticksAndWithoutBrokenWords(t *testing.T) {
	for _, width := range []int{50, 64, 80, 120} {
		m := markdownModel(width, 30, durationsReply)
		lines := conversation(m)
		// The line above the reply names the worktree, as it always did.
		lines = lines[indexOfLine(lines, "Worker reply"):]
		text := strings.Join(lines, "\n")

		for _, unwanted := range []string{"](", "`", "/private", "/tmp/ws", "worker_X"} {
			if strings.Contains(text, unwanted) {
				t.Errorf("%d columns: reply still shows %q:\n%s", width, unwanted, text)
			}
		}

		found := words(lines)
		for _, word := range strings.Fields("Added parse_duration in durations.py and unit tests in test_durations.py. " +
			"It rejects negative values and an empty string, so callers reach the network never.") {
			if !found[word] {
				t.Errorf("%d columns: %q was broken or lost:\n%s", width, word, text)
			}
		}
	}
}

func TestReplyShowsRelativePathsForFilesInTheWorktreeAndTheRepository(t *testing.T) {
	m := markdownModel(120, 30, "See [a.py](/tmp/ws/bo/worktrees/worker_X/pkg/a.py) and [b.go](/src/api/cmd/b.go), not [c](/etc/c).")
	if text := strings.Join(conversation(m), "\n"); !strings.Contains(text, "See pkg/a.py and cmd/b.go, not c.") {
		t.Errorf("links in the conversation:\n%s", text)
	}

	// Without the worktree, a.py names a file outside every root, so the
	// target shows next to it.
	m.data.Workers[0].Worktree = nil
	if text := strings.Join(conversation(m), "\n"); !strings.Contains(text, "See a.py (/tmp/ws/bo/worktrees/worker_X/pkg/a.py) and cmd/b.go, not c.") {
		t.Errorf("without a worktree only the repository counts:\n%s", text)
	}
}

func TestTaskIsRenderedAsMarkdownToo(t *testing.T) {
	m := markdownModel(100, 30, "Done.")
	request := m.data.Requests["r1"]
	request.Task = "Fix **the parser** in `durations.py`:\n\n- handle `1h30m`\n- reject negatives"
	m.data.Requests["r1"] = request

	text := strings.Join(conversation(m), "\n")
	for _, want := range []string{"Fix the parser in durations.py:", "• handle 1h30m", "• reject negatives"} {
		if !strings.Contains(text, want) {
			t.Errorf("task lacks %q:\n%s", want, text)
		}
	}
}

func TestFencedCodeInAReplyKeepsItsLayoutAndIsSetApart(t *testing.T) {
	withColor(t)
	m := markdownModel(100, 40, "Run it:\n\n```python\ndef parse(text):\n    if not text:\n\n        raise ValueError(text)\n```\nThen commit.")
	m.settings = themeSettings(local.ThemeMidnight)

	plain := conversation(m)
	start := indexOfLine(plain, "def parse(text):")
	if start < 0 {
		t.Fatalf("code is missing:\n%s", strings.Join(plain, "\n"))
	}

	want := []string{"def parse(text):", "    if not text:", "", "        raise ValueError(text)"}
	for offset, line := range want {
		// The bar, a space and the block's own padding come first.
		got := strings.TrimRight(strings.TrimPrefix(plain[start+offset], "│  "), " ")
		if got != line {
			t.Errorf("code line %d = %q, want %q", offset, got, line)
		}
	}

	ink := backgroundOf(themes[1].palette.ink)
	colored := m.historyLines(m.historyArea().w).text
	for offset := range want {
		if !strings.Contains(colored[start+offset], ink) {
			t.Errorf("code line %d is not on the ink background: %q", offset, colored[start+offset])
		}
	}
	for _, index := range []int{start - 1, start + len(want) + 1} {
		if strings.Contains(colored[index], ink) {
			t.Errorf("line %d is outside the code block but on the ink background: %q", index, colored[index])
		}
	}
}

func indexOfLine(lines []string, needle string) int {
	for index, line := range lines {
		if strings.Contains(line, needle) {
			return index
		}
	}

	return -1
}

func TestRawKeyShowsTheTextAsWrittenAndReturnsToTheRenderedOne(t *testing.T) {
	m := markdownModel(240, 30, durationsReply)

	text := strings.Join(screen(m), "\n")
	if strings.Contains(text, "`parse_duration`") || !strings.Contains(text, "Added parse_duration in durations.py") {
		t.Fatalf("the conversation starts rendered:\n%s", text)
	}
	m = shortcut(m, tea.KeyCtrlT)
	raw := strings.Join(screen(m), "\n")
	for _, want := range []string{"`parse_duration`", "[durations.py](/private/tmp/ws/bo/worktrees/worker_X/durations.py)", "raw text · ", "renders"} {
		if !strings.Contains(strings.ReplaceAll(raw, "\n│ ", ""), want) && !strings.Contains(raw, want) {
			t.Errorf("raw conversation lacks %q:\n%s", want, raw)
		}
	}
	other := m
	other.selected = 1
	if strings.Contains(strings.Join(screen(other), "\n"), "raw text · ") {
		t.Error("the raw view of one worker leaked into another worker")
	}

	m = shortcut(m, tea.KeyCtrlT)
	if text := strings.Join(screen(m), "\n"); strings.Contains(text, "`parse_duration`") || strings.Contains(text, "raw text · ") {
		t.Errorf("a second press did not return to the rendered text:\n%s", text)
	}
}

func TestRawEntryInTheKeyHelpTogglesTheConversation(t *testing.T) {
	m := markdownModel(240, 40, durationsReply)

	for _, rawAfter := range []bool{true, false} {
		x, y := find(t, m, "all keys")
		m = click(m, x, y)
		x, y = find(t, m, "Rendered or raw text")
		m = click(m, x, y)
		if m.help != nil || m.rawConversations["w1"] != rawAfter {
			t.Fatalf("click on the help entry left raw = %v, want %v (help open: %v)", m.rawConversations["w1"], rawAfter, m.help != nil)
		}
	}
}

func TestRawTextKeepsTheEscapeSequencesOutOfTheScreen(t *testing.T) {
	m := markdownModel(100, 30, "\x1b[2Jhidden \x1b]0;title\x07 visible")
	m = shortcut(m, tea.KeyCtrlT)
	text := m.View()
	if strings.Contains(text, "\x1b[2J") || strings.Contains(text, "\x1b]0;") {
		t.Errorf("an escape sequence of the reply reached the screen: %q", text)
	}
}

var sgr = regexp.MustCompile("\x1b\\[[0-9;:]*m")

// assertPaneIntact checks that every row of the screen has the width of the
// terminal and that the right border of each body row is where it belongs, so
// that nothing of a reply drew outside the conversation pane.
func assertPaneIntact(t *testing.T, m model, label string) {
	t.Helper()

	lines := strings.Split(m.View(), "\n")
	if len(lines) != m.height {
		t.Errorf("%s: %d rows, want %d", label, len(lines), m.height)
	}

	headerRows := 1 + len(m.headerStatusLines())
	for index, line := range lines {
		if width := lipgloss.Width(line); width > m.width {
			t.Errorf("%s: row %d is %d cells wide: %q", label, index, width, ansi.Strip(line))
		}

		// Only the styling of Better Orchestrator may remain.
		for _, character := range sgr.ReplaceAllString(line, "") {
			if unicode.IsControl(character) && character != '\n' {
				t.Errorf("%s: row %d holds the control character %U", label, index, character)
			}
		}

		if index >= headerRows && index < m.height-m.footerHeight() {
			plain := []rune(ansi.Strip(line))
			if last := plain[len(plain)-1]; !strings.ContainsRune("│╮╯┤", last) {
				t.Errorf("%s: row %d lost its right border: %q", label, index, string(plain))
			}
		}
	}
}

func TestReplyWithEscapeSequencesRendersWithoutBreakingTheLayout(t *testing.T) {
	withColor(t)
	reply := "\x1b[31mred\x1b[0m \x1b]8;;http://evil.example\x07click\x1b]8;;\x07 \x1b[2J\x1b[1;1Hhome " +
		"\x1b]52;c;ZXZpbA==\x07clipboard \x9b31mc1 bell\x07 carriage\rreturn \u202egpj.exe\u202c\n" +
		"\x1b[999;999H\x1b[?1049hafter the cursor jump"
	for _, width := range []int{50, 80, 120} {
		m := markdownModel(width, 24, reply)
		assertPaneIntact(t, m, "markdown")

		text := strings.Join(screen(m), "\n")
		for _, want := range []string{"red", "click", "home", "clipboard", "after the cursor jump"} {
			if !strings.Contains(text, want) {
				t.Errorf("%d columns: %q is missing:\n%s", width, want, text)
			}
		}
		if strings.Contains(m.View(), "\x1b[2J") || strings.Contains(m.View(), "\x1b]") || strings.Contains(m.View(), "\x1b[?") {
			t.Errorf("%d columns: an escape sequence of the reply reached the terminal", width)
		}

		raw := shortcut(m, tea.KeyCtrlT)
		assertPaneIntact(t, raw, "raw")
	}
}

func TestReplyWithVeryLongWordsRendersWithoutBreakingTheLayout(t *testing.T) {
	long := strings.Repeat("0123456789", 40)
	reply := "A path " + long + " and a URL [link](https://example.com/" + long + ") and `" + long + "` and **" + long + "**\n\n" +
		"- " + long + "\n- 日本語" + strings.Repeat("界", 80) + "\n\n```\n" + long + "\n```\n\n| " + long + " | b |\n|---|---|\n| 1 | 2 |"
	for _, width := range []int{50, 64, 80, 120} {
		m := markdownModel(width, 30, reply)
		assertPaneIntact(t, m, "long words")

		var joined strings.Builder
		for _, line := range conversation(m) {
			joined.WriteString(strings.Trim(strings.TrimPrefix(line, "│"), " ↪"))
		}
		if !strings.Contains(joined.String(), long) {
			t.Errorf("%d columns: a long word lost characters", width)
		}
	}
}

func TestReplyWithNestedListsRendersWithoutBreakingTheLayout(t *testing.T) {
	reply := "Plan:\n" +
		"1. First step\n" +
		"   - detail with `code` and a very long explanation that needs to wrap around the narrow pane more than once\n" +
		"     1. deeper numbered item\n" +
		"        - deepest bullet that also wraps around when the pane is narrow enough to need it\n" +
		"           > a quote inside the list\n" +
		"2. Second step\n" +
		"   ```sh\n" +
		"   make test\n" +
		"   ```\n" +
		"3. Third\n"
	for _, width := range []int{50, 80, 120} {
		m := markdownModel(width, 30, reply)
		assertPaneIntact(t, m, "nested lists")

		text := strings.Join(conversation(m), "\n")
		for _, want := range []string{"1. First step", "2. Second step", "3. Third", "make test", "deeper numbered item"} {
			if !strings.Contains(text, want) {
				t.Errorf("%d columns: %q is missing:\n%s", width, want, text)
			}
		}
		if strings.Contains(text, "```") || strings.Contains(text, "  - ") {
			t.Errorf("%d columns: list or fence markers leaked:\n%s", width, text)
		}
	}
}

func TestReplyWithAnUnclosedCodeFenceRendersWithoutBreakingTheLayout(t *testing.T) {
	reply := "Output follows.\n\n```text\nline one\n    indented line\n" + strings.Repeat("x", 200) + "\nlast line without a closing fence"
	for _, width := range []int{50, 80, 120} {
		m := markdownModel(width, 30, reply)
		assertPaneIntact(t, m, "unclosed fence")

		text := strings.Join(conversation(m), "\n")
		for _, want := range []string{"Output follows.", "line one", "    indented line", "last line without a closing fence"} {
			if !strings.Contains(text, want) {
				t.Errorf("%d columns: %q is missing:\n%s", width, want, text)
			}
		}
		if strings.Contains(text, "```") {
			t.Errorf("%d columns: the fence marker leaked:\n%s", width, text)
		}
	}
}

func TestMarkdownStaysReadableInEveryThemeAndWidth(t *testing.T) {
	withColor(t)
	reply := durationsReply + "\n\n## Changes\n\n- `90s` and **15m** parse\n  - nested *item*\n\n> quote\n\n```go\nfunc main() {}\n```\n\n| a | b |\n|---|---|\n| 1 | 2 |"
	for _, s := range themes {
		for _, width := range []int{50, 65, 80, 120, 160} {
			m := markdownModel(width, 36, reply)
			m.settings = themeSettings(s.id)
			assertPaneIntact(t, m, s.name)

			text := strings.Join(screen(m), "\n")
			for _, want := range []string{"parse_duration", "durations.py", "func main() {}"} {
				if !strings.Contains(text, want) {
					t.Errorf("%s at %d columns lacks %q:\n%s", s.name, width, want, text)
				}
			}
		}
	}
}

func TestArchiveShowsConversationsAsMarkdownToo(t *testing.T) {
	m := testModel(120, 30)
	m.archive = &archiveView{reading: true, workers: []local.ArchivedWorker{{
		SessionLabel: "saved session",
		ArchivedConversation: core.ArchivedConversation{
			Worker: core.Worker{ID: "archived", WorkerIdentity: core.WorkerIdentity{Name: "Earlier worker"},
				Worktree: &core.Worktree{Path: "/tmp/ws/bo/worktrees/worker_X"}, WorktreeRemoved: false,
				Closed: true, RequestIDs: []string{"saved"}},
			Requests: map[string]core.Request{"saved": {Task: "Do **it**", Reply: durationsReply + "\n\n```\ncode block\n```"}},
		},
	}}}

	text := strings.Join(screen(m), "\n")
	for _, unwanted := range []string{"](", "`", "/private", "**"} {
		if strings.Contains(text, unwanted) {
			t.Errorf("archive shows %q:\n%s", unwanted, text)
		}
	}
	for _, want := range []string{"Do it", "Added parse_duration in durations.py and unit tests in test_durations.py", "code block"} {
		if !strings.Contains(text, want) {
			t.Errorf("archive lacks %q:\n%s", want, text)
		}
	}

	m = shortcut(m, tea.KeyCtrlT)
	text = strings.Join(screen(m), "\n")
	for _, want := range []string{"Do **it**", "`parse_duration`", "```"} {
		if !strings.Contains(text, want) {
			t.Errorf("raw archive lacks %q:\n%s", want, text)
		}
	}

	x, y := find(t, m, "Ctrl+T rendered")
	m = click(m, x, y)
	if strings.Contains(strings.Join(screen(m), "\n"), "`parse_duration`") {
		t.Error("the footer button did not return the archive to the rendered text")
	}
}

func TestArchiveFitsEveryThemeAndWidth(t *testing.T) {
	for _, s := range themes {
		for _, width := range []int{50, 80, 120} {
			m := testModel(width, 28)
			m.settings = themeSettings(s.id)
			m.archive = &archiveView{reading: true, workers: []local.ArchivedWorker{{
				SessionLabel: "saved",
				ArchivedConversation: core.ArchivedConversation{
					Worker:   core.Worker{ID: "a", Closed: true, RequestIDs: []string{"r"}},
					Requests: map[string]core.Request{"r": {Reply: durationsReply + "\n\n```\n" + strings.Repeat("x", 100) + "\n```"}},
				},
			}}}
			assertPaneIntact(t, m, s.name)
		}
	}
}

func TestConversationRendersFromTheCacheAfterTheFirstFrame(t *testing.T) {
	m := markdownModel(100, 30, durationsReply)
	m.markdown = newMarkdownCache()

	first := strings.Join(screen(m), "\n")
	cached := len(m.markdown.entries)
	if cached == 0 {
		t.Fatal("rendering stored nothing in the cache")
	}
	if second := strings.Join(screen(m), "\n"); second != first || len(m.markdown.entries) != cached {
		t.Errorf("a second frame changed the screen or the cache (%d entries, was %d)", len(m.markdown.entries), cached)
	}
}
