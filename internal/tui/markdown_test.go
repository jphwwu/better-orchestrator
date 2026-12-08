package tui

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/muesli/termenv"
)

const testWorktree = "/tmp/ws/bo/worktrees/worker_X"

// rendered renders Markdown in the Midnight theme and strips the styles.
func rendered(text string, width int, roots ...string) []string {
	var lines []string
	for _, line := range renderMarkdown(&themes[1], text, width, roots) {
		lines = append(lines, ansi.Strip(line))
	}

	return lines
}

func renderedText(text string, width int, roots ...string) string {
	return strings.Join(rendered(text, width, roots...), "\n")
}

func TestMarkdownShowsInlineStylesWithoutTheirMarkers(t *testing.T) {
	got := renderedText("**bold** *slanted* ***both*** `code` ~~gone~~ __strong__ _soft_", 80)
	if want := "bold slanted both code gone strong soft"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestMarkdownAppliesInlineStyles(t *testing.T) {
	withColor(t)
	s := &themes[1]
	lines := renderMarkdown(s, "plain **bold** *slanted* `code` ~~gone~~", 80, nil)
	if len(lines) != 1 {
		t.Fatalf("got %d lines", len(lines))
	}

	for name, run := range map[string]mdRun{
		"bold":    {text: "bold", flags: flagBold},
		"slanted": {text: "slanted", flags: flagItalic},
		"code":    {text: "code", flags: flagCode},
		"gone":    {text: "gone", flags: flagStrike},
	} {
		want := markdownRenderer{s: s}.runStyle(run, s.text).Render(run.text)
		if !strings.Contains(lines[0], want) {
			t.Errorf("%s is not styled as %q in %q", name, want, lines[0])
		}
	}
}

func TestMarkdownKeepsDelimitersThatAreNotEmphasis(t *testing.T) {
	for _, text := range []string{
		"parse_duration and test_durations.py stay as written",
		"2 * 3 * 4 is 24",
		"*unclosed emphasis",
		"find **/ and 5*3 files",
		"snake_case_name and my_var_ and _private names",
		"~one tilde~ stays",
		"5 > 3 and a < b",
		"[not a link] and [also](not closed",
		"trailing backtick ` stays",
	} {
		if got := renderedText(text, 100); got != text {
			t.Errorf("got %q, want %q", got, text)
		}
	}
}

func TestMarkdownBackslashEscapesPunctuationAndCodeKeepsItsContent(t *testing.T) {
	got := renderedText("\\*literal\\* \\`tick\\` `` a`b `` `*not emphasis*` `a  b`", 80)
	if want := "*literal* `tick` a`b *not emphasis* a b"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestMarkdownLinksShowTheirTextOrTheRelativePath(t *testing.T) {
	for _, test := range []struct {
		name, text, want string
	}{
		{"web link shows its text", "[the docs](https://example.com/docs)", "the docs"},
		{"file in the worktree shows its relative path",
			"[durations.py](/tmp/ws/bo/worktrees/worker_X/durations.py)", "durations.py"},
		{"file in a directory keeps the directory",
			"[durations.py](/tmp/ws/bo/worktrees/worker_X/src/pkg/durations.py)", "src/pkg/durations.py"},
		{"macOS /private prefix still counts as inside",
			"[a.py](/private/tmp/ws/bo/worktrees/worker_X/a.py)", "a.py"},
		{"code in the label does not matter",
			"[`a.py`](/tmp/ws/bo/worktrees/worker_X/lib/a.py)", "lib/a.py"},
		{"GitHub line anchor", "[a.py](/tmp/ws/bo/worktrees/worker_X/a.py#L12-L20)", "a.py:12"},
		{"colon line number", "[a.py:12](/tmp/ws/bo/worktrees/worker_X/a.py:12:3)", "a.py:12:3"},
		{"file URL", "[a.py](file:///tmp/ws/bo/worktrees/worker_X/a.py)", "a.py"},
		{"percent escape", "[a b.py](/tmp/ws/bo/worktrees/worker_X/a%20b.py)", "a b.py"},
		{"file in the repository", "[x.go](/src/repo/internal/x.go)", "internal/x.go"},
		{"a descriptive label keeps the path next to it",
			"[the parser](/tmp/ws/bo/worktrees/worker_X/src/parse.py)", "the parser (src/parse.py)"},
		{"relative target", "[a.py](./src/a.py)", "src/a.py"},
		{"file outside every checkout shows only the text", "[passwd](/etc/passwd)", "passwd"},
		{"relative target that leaves the checkout shows only the text", "[x](../../etc/passwd)", "x"},
		{"a path that climbs out of the worktree is not inside",
			"[x](/tmp/ws/bo/worktrees/worker_X/../worker_Y/a.py)", "x"},
		{"a sibling directory with the same prefix is not inside",
			"[x](/tmp/ws/bo/worktrees/worker_X2/a.py)", "x"},
		{"a control character from a percent escape is dropped",
			"[x](/tmp/ws/bo/worktrees/worker_X/a%1B%5B2Jb.py)", "x"},
		{"autolink", "<https://example.com/a>", "https://example.com/a"},
		{"image is shown like a link", "![diagram](/tmp/ws/bo/worktrees/worker_X/docs/a.png)", "diagram (docs/a.png)"},
		{"title is ignored", `[docs](https://example.com "Title")`, "docs"},
		{"parentheses in the target", "[w](https://en.wikipedia.org/wiki/A_(b))", "w"},
		{"link text keeps its emphasis markers out", "[**bold** link](https://example.com)", "bold link"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := renderedText(test.text, 100, testWorktree, "/src/repo")
			if got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}

func TestMarkdownLinkTextCannotHideAnotherAddress(t *testing.T) {
	for _, test := range []struct{ name, text, want string }{
		{"host as text", "[github.com](https://evil.example/x)", "github.com (https://evil.example/x)"},
		{"address as text", "[https://github.com/a/b](https://evil.example/x)", "https://github.com/a/b (https://evil.example/x)"},
		{"www as text", "[www.bank.test](http://phish.test)", "www.bank.test (http://phish.test)"},
		{"same address", "[https://example.com/a](https://example.com/a)", "https://example.com/a"},
		{"scheme and slash do not matter", "[example.com](https://www.example.com/)", "example.com"},
		{"text names a prefix of the target", "[example.com/docs](https://example.com/docs/page?x=1)", "example.com/docs"},
		{"a look-alike prefix is not the same", "[example.com](https://example.com.evil.test/)", "example.com (https://example.com.evil.test/)"},
		{"ordinary words keep only their text", "[read this](https://evil.example/x)", "read this"},
		{"mailto", "[security.org](mailto:a@evil.test)", "security.org (mailto:a@evil.test)"},
		{"javascript", "[docs.test](javascript:alert)", "docs.test (javascript:alert)"},
		{"protocol-relative target", "[github.com](//evil.com)", "github.com (//evil.com)"},
		{"protocol-relative target that is the text", "[evil.com](//evil.com/)", "evil.com"},
		{"file path as text, web target", "[internal/tui/tui.go](https://evil.example/x)", "internal/tui/tui.go (https://evil.example/x)"},
		{"file name as text, file outside every checkout", "[durations.py](/etc/passwd)", "durations.py (/etc/passwd)"},
		{"file name as text, the same name outside every checkout", "[a.py](/other/a.py)", "a.py (/other/a.py)"},
		{"the full path outside every checkout as text", "[/etc/hosts](/etc/hosts)", "/etc/hosts"},
		{"directory as text, relative target out of the checkout", "[src/](../../secret)", "src/ (../../secret)"},
		{"ordinary words to a file outside keep only their text", "[the config](/etc/passwd)", "the config"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := renderedText(test.text, 120, testWorktree); got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}

func TestUntrustedTextLosesSeparatorsAndZeroWidthCharacters(t *testing.T) {
	invisible := []rune{0x2028, 0x2029, 0x200B, 0x200C, 0x200D, 0x2060, 0xFEFF}
	text := "pay\u2028ee\u2029 rm\u200b -rf\u200c x\u200dy\u2060z \ufeffend"

	for name, cleaned := range map[string]string{
		"markdown": strings.Join(renderMarkdown(&themes[1], text, 80, nil), "\n"),
		"clean":    clean(text),
		"one line": oneLine(text),
	} {
		for _, character := range invisible {
			if strings.ContainsRune(cleaned, character) {
				t.Errorf("%s: %U survived in %q", name, character, cleaned)
			}
		}
	}

	if got := renderedText(text, 120); got != "payee rm -rf xyz end" {
		t.Errorf("got %q", got)
	}
	if got := markdownSource("a\tb"); got != "a   b" {
		t.Errorf("markdownSource no longer expands tabs: %q", got)
	}
	if got := clean("a\tb\nc"); got != "a b\nc" {
		t.Errorf("clean changed tabs or line breaks: %q", got)
	}
}

func TestMarkdownRendersParagraphsHeadingsRulesAndQuotes(t *testing.T) {
	got := renderedText("# Title\nfirst line\nsecond line\n\nnext paragraph\n---\n> quoted *text*\n> more\n\n### Small", 40)
	want := strings.Join([]string{
		"Title",
		"",
		"first line",
		"second line",
		"",
		"next paragraph",
		strings.Repeat("─", 40),
		"│ quoted text",
		"│ more",
		"",
		"Small",
	}, "\n")
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestMarkdownListsAlignNumbersAndNestItems(t *testing.T) {
	got := renderedText(strings.Join([]string{
		"- one",
		"  - nested",
		"    1. deep",
		"    2. deeper",
		"- two continues",
		"  on a second line",
		"",
		"  and a second paragraph",
		"- [ ] open task",
		"- [x] done task",
		"",
		"9. nine",
		"10. ten",
	}, "\n"), 40)
	want := strings.Join([]string{
		"• one",
		"  • nested",
		"    1. deep",
		"    2. deeper",
		"• two continues",
		"  on a second line",
		"",
		"  and a second paragraph",
		"☐ open task",
		"☑ done task",
		"",
		"9.  nine",
		"10. ten",
	}, "\n")
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestMarkdownListHangingIndentFollowsTheMarker(t *testing.T) {
	got := rendered("1. alpha beta gamma delta epsilon zeta\n   - eta theta iota kappa lambda mu nu", 22)
	want := []string{
		"1. alpha beta gamma",
		"   delta epsilon zeta",
		"   • eta theta iota",
		"     kappa lambda mu",
		"     nu",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestMarkdownNumberedListsNestUnderTwoSpaceIndentedBullets(t *testing.T) {
	got := rendered("1. first\n  - sloppy nested\n2. second", 40)
	want := []string{"1. first", "   • sloppy nested", "2. second"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestMarkdownOnlyOneCanInterruptAParagraphAsANumber(t *testing.T) {
	got := rendered("Changed in\n2024. Ship it\nand then\n1. a list", 40)
	want := []string{"Changed in", "2024. Ship it", "and then", "1. a list"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestMarkdownAlignsTablesThatFit(t *testing.T) {
	got := rendered("| Name | Count |\n|---|--:|\n| a | 10 |\n| bb | `2` |", 40)
	want := []string{
		"Name │ Count",
		"─────┼──────",
		"a    │ 10",
		"bb   │ 2",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestMarkdownShowsTheSourceOfTablesThatDoNotFit(t *testing.T) {
	got := rendered("| Name | A long description |\n|---|---|\n| a | something quite long |", 20)
	text := strings.Join(got, "")
	for _, cell := range []string{"Name", "Alongdescription", "something"} {
		if !strings.Contains(strings.ReplaceAll(text, " ", ""), strings.ReplaceAll(cell, " ", "")) {
			t.Errorf("table lost %q: %q", cell, got)
		}
	}
	for _, line := range got {
		if ansi.StringWidth(line) > 20 {
			t.Errorf("line is %d cells wide: %q", ansi.StringWidth(line), line)
		}
	}
}

func TestMarkdownCodeBlocksKeepLinesIndentationAndBlankLines(t *testing.T) {
	got := rendered("Run:\n\n```python\ndef f(x):\n    if x:\n\n        return 1\n\treturn 2\n```\nDone", 40)

	// The block fills the whole width, on every row, blank ones included.
	for _, line := range got[2:7] {
		if ansi.StringWidth(line) != 40 {
			t.Errorf("code row is %d cells wide, want 40: %q", ansi.StringWidth(line), line)
		}
	}

	var trimmed []string
	for _, line := range got {
		trimmed = append(trimmed, strings.TrimRight(line, " "))
	}
	want := []string{"Run:", "", " def f(x):", "     if x:", "", "         return 1", "     return 2", "Done"}
	if strings.Join(trimmed, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(trimmed, "\n"), strings.Join(want, "\n"))
	}
}

func TestMarkdownCodeBlocksAreDrawnOnTheInkBackground(t *testing.T) {
	withColor(t)
	for index := range themes {
		s := &themes[index]
		lines := renderMarkdown(s, "text\n\n```\ncode\n```\n\n`inline` text", 30, nil)
		ink := backgroundOf(s.palette.ink)
		tab := backgroundOf(s.palette.tab)
		if ink == tab || ink == backgroundOf(s.palette.base) {
			t.Errorf("%s: code block background %q is not distinct", s.name, ink)
		}

		if strings.Contains(lines[0], ink) || !strings.Contains(lines[2], ink) {
			t.Errorf("%s: only the code block belongs on the ink background:\n%q\n%q", s.name, lines[0], lines[2])
		}
		if !strings.Contains(lines[4], tab) || strings.Contains(lines[4], ink) {
			t.Errorf("%s: inline code belongs on the tab background: %q", s.name, lines[4])
		}
	}
}

func TestMarkdownContinuesLongCodeLinesOnTheNextRow(t *testing.T) {
	got := rendered("```\n"+strings.Repeat("0123456789", 5)+"\n```", 22)
	var joined strings.Builder
	for _, line := range got {
		if ansi.StringWidth(line) != 22 {
			t.Errorf("code row is %d cells wide, want 22: %q", ansi.StringWidth(line), line)
		}

		joined.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "↪")))
	}
	if joined.String() != strings.Repeat("0123456789", 5) {
		t.Errorf("code was cut: %q", got)
	}
	if !strings.HasPrefix(got[1], "↪") || strings.HasPrefix(got[0], "↪") {
		t.Errorf("only the continuation rows carry the arrow: %q", got)
	}
}

func TestMarkdownIndentedCodeAndUnclosedFences(t *testing.T) {
	for _, test := range []struct{ name, text string }{
		{"unclosed backtick fence", "Intro\n\n```go\nfunc main() {\n    run()\n\nlast line"},
		{"unclosed tilde fence", "~~~\nopen\n   indented"},
		{"closing fence too short", "````\ncode\n```\nstill code\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			lines := rendered(test.text, 30)
			for _, line := range lines {
				if ansi.StringWidth(line) > 30 {
					t.Errorf("line is %d cells wide: %q", ansi.StringWidth(line), line)
				}
			}

			joined := strings.Join(lines, "\n")
			for _, want := range []string{"last line", "open", "indented", "still code"} {
				if strings.Contains(test.text, want) && !strings.Contains(joined, want) {
					t.Errorf("lost %q:\n%s", want, joined)
				}
			}
			if strings.Contains(joined, "```") && !strings.Contains(test.text, "````") {
				t.Errorf("fence marker leaked into the output:\n%s", joined)
			}
		})
	}

	got := rendered("Paragraph\n\n    indented code\n      deeper\n\nafter", 30)
	if strings.TrimRight(got[2], " ") != " indented code" || strings.TrimRight(got[3], " ") != "   deeper" || got[5] != "after" {
		t.Errorf("indented code: %q", got)
	}
}

func TestMarkdownFenceInfoStringsAreNotShown(t *testing.T) {
	got := renderedText("```go title=\"x\"\nfmt.Println()\n```\n\n```inline``` is code", 40)
	if strings.Contains(got, "title") || strings.Contains(got, "```") || !strings.Contains(got, "fmt.Println()") || !strings.Contains(got, "inline is code") {
		t.Errorf("got:\n%s", got)
	}
}

func TestMarkdownWrapsOnlyAtSpacesUnlessAWordIsLongerThanTheLine(t *testing.T) {
	text := "alpha beta gamma delta epsilon zeta eta theta iota kappa lambda `code span with words` and [a link](https://example.com) end"
	for width := 8; width <= 60; width++ {
		var words []string
		for _, line := range rendered(text, width) {
			if ansi.StringWidth(line) > width {
				t.Fatalf("width %d: line is %d cells wide: %q", width, ansi.StringWidth(line), line)
			}

			words = append(words, strings.Fields(line)...)
		}

		want := "alpha beta gamma delta epsilon zeta eta theta iota kappa lambda code span with words and a link end"
		if got := strings.Join(words, " "); got != want {
			t.Fatalf("width %d: words changed:\n%s\n%s", width, got, want)
		}
	}
}

func TestMarkdownBreaksAWordOnlyWhenItIsLongerThanTheLine(t *testing.T) {
	long := strings.Repeat("abcdefghij", 5)
	got := rendered("see "+long+" and short words", 20)
	want := []string{"see", "abcdefghijabcdefghij", "abcdefghijabcdefghij", "abcdefghij and short", "words"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestMarkdownKeepsWideCharactersWithinTheWidth(t *testing.T) {
	text := "日本語のテキストは空白なしで続きます `コード` 👨‍👩‍👧 e\u0301e\u0301e\u0301 " + strings.Repeat("界", 30)
	for _, width := range []int{1, 2, 3, 5, 10, 21} {
		for _, line := range rendered(text, width) {
			if ansi.StringWidth(line) > width && width > 1 {
				t.Errorf("width %d: line is %d cells wide: %q", width, ansi.StringWidth(line), line)
			}
		}
	}

	var chars []string
	for _, line := range rendered(text, 10) {
		chars = append(chars, strings.TrimSpace(line))
	}
	if joined := strings.Join(chars, ""); !strings.Contains(joined, strings.Repeat("界", 30)) {
		t.Errorf("wide characters were lost: %q", joined)
	}
}

func TestMarkdownHardLineBreaksKeepTheLinesOfTheSource(t *testing.T) {
	got := rendered("first line\nsecond line  \nthird\\\nfourth", 40)
	want := []string{"first line", "second line", "third", "fourth"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestMarkdownDropsEscapeSequencesControlCharactersAndBidirectionalControls(t *testing.T) {
	text := "\x1b[31mred\x1b[0m \x1b]8;;http://evil.example\x07click\x1b]8;;\x07 \x1b[2J\x1b[1;1Hhome \x1b]52;c;ZXZpbA==\x07clip " +
		"\x9b31mc1 bell\x07 cr\rlf nul\x00 del\x7f \u202egpj.exe\u202c \u2066iso\u2069 tab\there"
	for _, line := range renderMarkdown(&themes[1], text, 80, nil) {
		for _, character := range ansi.Strip(line) {
			if character < ' ' || (character >= 0x7f && character <= 0x9f) || isBidiControl(character) {
				t.Errorf("control character %U survived in %q", character, line)
			}
		}
	}

	got := renderedText(text, 120)
	for _, want := range []string{"red", "click", "home", "clip", "c1 bell", "crlf", "gpj.exe", "tab here"} {
		if !strings.Contains(got, want) {
			t.Errorf("rendering lost %q: %q", want, got)
		}
	}
	if strings.Contains(got, "evil.example") || strings.Contains(got, "ZXZpbA") {
		t.Errorf("escape sequence payload leaked: %q", got)
	}
}

func TestMarkdownNestingIsBounded(t *testing.T) {
	for name, text := range map[string]string{
		"quotes":        strings.Repeat("> ", 500) + "deep",
		"bullets":       strings.Repeat("- ", 500) + "deep",
		"indented":      deepIndentedList(200),
		"emphasis":      strings.Repeat("*a _b ", 300) + "x" + strings.Repeat(" b_ a*", 300),
		"links":         strings.Repeat("[a ", 300) + "x" + strings.Repeat("](u)", 300),
		"numbered":      strings.Repeat("1. ", 500) + "deep",
		"quote in list": strings.Repeat("- > ", 300) + "deep",
	} {
		t.Run(name, func(t *testing.T) {
			for _, line := range rendered(text, 30) {
				if ansi.StringWidth(line) > 30 {
					t.Fatalf("line is %d cells wide: %q", ansi.StringWidth(line), line)
				}
			}
		})
	}
}

func deepIndentedList(levels int) string {
	var lines []string
	for level := range levels {
		lines = append(lines, strings.Repeat("  ", level)+"- item")
	}

	return strings.Join(lines, "\n")
}

func TestMarkdownPathologicalInputStaysFast(t *testing.T) {
	for name, text := range map[string]string{
		"backticks":     strings.Repeat("` `` ``` ", 20000),
		"stars":         strings.Repeat("*a ", 60000),
		"mixed":         strings.Repeat("**a_ ~~b ", 20000),
		"brackets":      strings.Repeat("[", 100000),
		"link openings": strings.Repeat("[a](", 40000),
		"one long word": strings.Repeat("a", 400000),
		"many lines":    strings.Repeat("- item with `code` and [link](x)\n", 20000),
		"table rows":    "| a | b |\n|---|---|\n" + strings.Repeat("| 1 | 2 |\n", 20000),
		"escapes":       strings.Repeat("\\", 100000),
		"fences":        strings.Repeat("```\n", 20000),
	} {
		t.Run(name, func(t *testing.T) {
			done := make(chan []string, 1)
			go func() { done <- rendered(text, 60) }()
			select {
			case lines := <-done:
				for _, line := range lines {
					if ansi.StringWidth(line) > 60 {
						t.Fatalf("line is %d cells wide", ansi.StringWidth(line))
					}
				}
			case <-time.After(10 * time.Second):
				t.Fatal("rendering did not finish in 10 seconds")
			}
		})
	}
}

func TestMarkdownShowsVeryLargeTextAsPlainWrappedText(t *testing.T) {
	text := "**not bold** " + strings.Repeat("word ", maxMarkdownBytes/4)
	lines := rendered(text, 40)
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "**not bold**") {
		t.Fatalf("a text above %d bytes was parsed as Markdown: %q", maxMarkdownBytes, lines[0])
	}
	for _, line := range lines {
		if ansi.StringWidth(line) > 40 {
			t.Fatalf("line is %d cells wide", ansi.StringWidth(line))
		}
	}
}

func TestMarkdownCacheReturnsTheSameLinesAndStaysBounded(t *testing.T) {
	m := testModel(100, 30)
	m.markdown = newMarkdownCache()
	without := testModel(100, 30)

	first := m.markdownLines("some `code` and **bold**", 40, nil)
	again := m.markdownLines("some `code` and **bold**", 40, nil)
	if strings.Join(first, "\n") != strings.Join(again, "\n") || strings.Join(first, "\n") != strings.Join(without.markdownLines("some `code` and **bold**", 40, nil), "\n") {
		t.Errorf("cached lines differ: %q %q", first, again)
	}
	if len(m.markdown.entries) != 1 {
		t.Errorf("the cache holds %d entries after one text, want 1", len(m.markdown.entries))
	}

	for index := range 2 * maxMarkdownCacheEntries {
		m.markdownLines(fmt.Sprintf("reply %d", index), 40, nil)
	}
	if len(m.markdown.entries) > maxMarkdownCacheEntries {
		t.Errorf("the cache grew to %d entries, limit %d", len(m.markdown.entries), maxMarkdownCacheEntries)
	}
}

func TestMarkdownCacheDistinguishesWidthAndTheme(t *testing.T) {
	m := testModel(100, 30)
	m.markdown = newMarkdownCache()

	narrow := m.markdownLines("one two three four five six", 10, nil)
	wide := m.markdownLines("one two three four five six", 40, nil)
	if len(narrow) == len(wide) {
		t.Errorf("width is not part of the cache key: %q %q", narrow, wide)
	}

	m.settings = themeSettings(themes[3].id)
	if len(m.markdown.entries) != 2 {
		t.Fatalf("entries = %d", len(m.markdown.entries))
	}
	m.markdownLines("one two three four five six", 40, nil)
	if len(m.markdown.entries) != 3 {
		t.Errorf("theme is not part of the cache key: %d entries", len(m.markdown.entries))
	}
}

func TestMarkdownColorsStayReadableInEveryTheme(t *testing.T) {
	type pair struct {
		name          string
		front, ground func(palette) lipgloss.TerminalColor
	}
	pairs := []pair{
		{"text on the base", func(p palette) lipgloss.TerminalColor { return p.text }, func(p palette) lipgloss.TerminalColor { return p.base }},
		{"inline code on its tint", func(p palette) lipgloss.TerminalColor { return p.text }, func(p palette) lipgloss.TerminalColor { return p.tab }},
		{"code block on the ink", func(p palette) lipgloss.TerminalColor { return p.text }, func(p palette) lipgloss.TerminalColor { return p.ink }},
		{"link and heading on the base", func(p palette) lipgloss.TerminalColor { return p.accent }, func(p palette) lipgloss.TerminalColor { return p.base }},
		{"continuation arrow on the ink", func(p palette) lipgloss.TerminalColor { return p.text }, func(p palette) lipgloss.TerminalColor { return p.ink }},
	}
	const minimum = 4.5 // WCAG AA for normal text

	for _, s := range themes {
		for _, pair := range pairs {
			fronts, grounds := colorVariants(pair.front(s.palette)), colorVariants(pair.ground(s.palette))
			for variant := range fronts {
				if ratio := contrastRatio(fronts[variant], grounds[variant]); ratio < minimum {
					t.Errorf("%s (variant %d), %s: contrast %.2f is below %.1f", s.name, variant, pair.name, ratio, minimum)
				}
			}
		}
	}
}

// withColor switches on colors for a test, so that styles show up in the output.
func withColor(t *testing.T) {
	t.Helper()
	profile, dark := lipgloss.ColorProfile(), lipgloss.HasDarkBackground()
	lipgloss.SetColorProfile(termenv.TrueColor)
	lipgloss.SetHasDarkBackground(true)
	t.Cleanup(func() {
		lipgloss.SetColorProfile(profile)
		lipgloss.SetHasDarkBackground(dark)
	})
}

// backgroundOf is the SGR parameter that selects a background color. Other
// parameters can share one escape sequence with it.
func backgroundOf(color lipgloss.TerminalColor) string {
	prefix, _, _ := strings.Cut(lipgloss.NewStyle().Background(color).Render("x"), "x")
	return strings.TrimSuffix(strings.TrimPrefix(prefix, "\x1b["), "m")
}

func themeSettings(id local.TUITheme) *local.TUISettings {
	return &local.TUISettings{Theme: id, ContextWarningThreshold: local.DefaultContextWarningThreshold}
}

// colorVariants lists the concrete colors of a theme color: one, or the light
// and the dark one of an adaptive color.
func colorVariants(color lipgloss.TerminalColor) []string {
	switch color := color.(type) {
	case lipgloss.AdaptiveColor:
		return []string{color.Light, color.Dark}
	case lipgloss.Color:
		return []string{string(color)}
	default:
		return nil
	}
}

func luminance(hex string) float64 {
	var red, green, blue int
	fmt.Sscanf(strings.TrimPrefix(hex, "#"), "%02x%02x%02x", &red, &green, &blue)

	linear := func(value int) float64 {
		channel := float64(value) / 255
		if channel <= 0.03928 {
			return channel / 12.92
		}

		return math.Pow((channel+0.055)/1.055, 2.4)
	}

	return 0.2126*linear(red) + 0.7152*linear(green) + 0.0722*linear(blue)
}

// contrastRatio is the WCAG contrast between two colors.
func contrastRatio(first, second string) float64 {
	light, dark := luminance(first), luminance(second)
	if light < dark {
		light, dark = dark, light
	}

	return (light + 0.05) / (dark + 0.05)
}
