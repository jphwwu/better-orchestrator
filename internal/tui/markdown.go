package tui

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// This file parses the Markdown subset that workers and coordinating agents
// write: paragraphs, headings, lists, block quotes, fenced and indented code,
// tables, rules, inline code, emphasis, strikethrough and links. It never
// fails: text that is not understood stays visible as plain text. Its input is
// untrusted, so every loop is linear (or bounded) in the input size and
// nesting is capped.

const (
	maxBlockDepth  = 6
	maxInlineDepth = 8
	// maxTargetLength bounds the work spent on one link destination.
	maxTargetLength = 2048
	// maxMarkdownBytes is the size above which a reply is shown as raw text.
	maxMarkdownBytes = 1 << 20
)

type mdFlags uint8

const (
	flagBold mdFlags = 1 << iota
	flagItalic
	flagStrike
	flagCode
	// flagHint marks text that Better Orchestrator added next to a link, such
	// as the target it shows.
	flagHint
)

// mdLink is shared by all runs of one link, so that the renderer can see the
// link's text as a whole.
type mdLink struct {
	target string
}

// mdRun is a piece of inline text in one style.
type mdRun struct {
	text  string
	flags mdFlags
	link  *mdLink
	// hardBreak forces a line break; text is empty then.
	hardBreak bool
}

type mdBlockKind int

const (
	blockParagraph mdBlockKind = iota
	blockHeading
	blockList
	blockCode
	blockQuote
	blockRule
	blockTable
)

type mdBlock struct {
	kind mdBlockKind
	// blankBefore reports that the source had a blank line before the block.
	blankBefore bool

	runs  []mdRun
	level int

	ordered bool
	start   int
	items   []mdItem

	// lines holds the lines of a code block, or the source of a table.
	lines    []string
	children []mdBlock

	header [][]mdRun
	rows   [][][]mdRun
}

type taskState int

const (
	noTask taskState = iota
	openTask
	doneTask
)

type mdItem struct {
	task   taskState
	blocks []mdBlock
}

// markdownSource is untrusted text cleaned for the Markdown renderer: like
// clean, but tabs expand to the next multiple of four columns, so that
// indentation survives.
func markdownSource(text string) string {
	return cleanUntrusted(text, true)
}

// cleanUntrusted is the one place that cleans untrusted text for the
// terminal. It drops escape sequences, C0 and C1 control characters, the
// bidirectional controls that can reorder visible text, and the invisible
// characters that can hide or join text (line and paragraph separators,
// zero-width characters, the byte order mark). Line breaks stay. A tab
// becomes one space, or with expandTabs the spaces to the next tab stop.
func cleanUntrusted(text string, expandTabs bool) string {
	text = ansi.Strip(text)

	var out strings.Builder
	out.Grow(len(text))
	column := 0
	for _, character := range text {
		switch {
		case character == '\n':
			out.WriteRune(character)
			column = 0
		case character == '\t' && expandTabs:
			spaces := 4 - column%4
			out.WriteString(strings.Repeat(" ", spaces))
			column += spaces
		case character == '\t':
			out.WriteRune(' ')
			column++
		case unicode.IsControl(character) || isBidiControl(character) || isInvisibleCharacter(character):
		default:
			out.WriteRune(character)
			column++
		}
	}

	return out.String()
}

// isInvisibleCharacter reports the characters that draw nothing but break,
// join or hide text: the line and paragraph separators, the zero-width space,
// joiner and non-joiner, the word joiner and the byte order mark.
func isInvisibleCharacter(character rune) bool {
	switch character {
	case 0x2028, 0x2029, 0x200B, 0x200C, 0x200D, 0x2060, 0xFEFF:
		return true
	default:
		return false
	}
}

func isBidiControl(character rune) bool {
	switch {
	case character >= 0x202A && character <= 0x202E:
		return true
	case character >= 0x2066 && character <= 0x2069:
		return true
	case character == 0x200E || character == 0x200F || character == 0x061C:
		return true
	default:
		return false
	}
}

func parseMarkdown(text string) []mdBlock {
	return parseBlocks(strings.Split(text, "\n"), 0)
}

func isBlankLine(line string) bool {
	return strings.TrimSpace(line) == ""
}

func indentOf(line string) int {
	return len(line) - len(strings.TrimLeft(line, " "))
}

func parseBlocks(lines []string, depth int) []mdBlock {
	if depth >= maxBlockDepth {
		return []mdBlock{{kind: blockParagraph, runs: plainRuns(lines)}}
	}

	var blocks []mdBlock
	var paragraph []string
	blank := false

	add := func(block mdBlock) {
		block.blankBefore = blank && len(blocks) > 0
		blocks = append(blocks, block)
		blank = false
	}
	flush := func() {
		if len(paragraph) == 0 {
			return
		}

		trimmed := make([]string, len(paragraph))
		for index, line := range paragraph {
			trimmed[index] = strings.TrimLeft(line, " ")
		}
		add(mdBlock{kind: blockParagraph, runs: parseInline(strings.Join(trimmed, "\n"))})
		paragraph = nil
	}

	for index := 0; index < len(lines); {
		line := lines[index]
		inParagraph := len(paragraph) > 0

		switch {
		case isBlankLine(line):
			flush()
			if len(blocks) > 0 {
				blank = true
			}
			index++
		case isFenceOpen(line):
			flush()
			code, next := collectFence(lines, index)
			add(mdBlock{kind: blockCode, lines: code})
			index = next
		case !inParagraph && indentOf(line) >= 4:
			code, next := collectIndentedCode(lines, index)
			add(mdBlock{kind: blockCode, lines: code})
			index = next
		case isHeading(line):
			flush()
			level, content := splitHeading(line)
			add(mdBlock{kind: blockHeading, level: level, runs: parseInline(content)})
			index++
		case isRule(line):
			flush()
			add(mdBlock{kind: blockRule})
			index++
		case isQuoteLine(line):
			flush()
			quoted, next := collectQuote(lines, index)
			add(mdBlock{kind: blockQuote, children: parseBlocks(quoted, depth+1)})
			index = next
		case isListStart(line, inParagraph):
			flush()
			list, next := collectList(lines, index, depth)
			add(list)
			index = next
		case isTableStart(lines, index):
			flush()
			table, next := collectTable(lines, index)
			add(table)
			index = next
		default:
			paragraph = append(paragraph, line)
			index++
		}
	}
	flush()

	return blocks
}

// plainRuns keeps text that is nested too deeply as plain text with its line
// breaks.
func plainRuns(lines []string) []mdRun {
	var runs []mdRun
	for index, line := range lines {
		if index > 0 {
			runs = append(runs, mdRun{hardBreak: true})
		}
		if text := strings.TrimSpace(line); text != "" {
			runs = append(runs, mdRun{text: text})
		}
	}

	return runs
}

// fence is the opening line of a fenced code block.
type fence struct {
	indent    int
	character byte
	length    int
}

func parseFence(line string) (fence, bool) {
	indent := indentOf(line)
	rest := line[indent:]
	if indent > 3 || len(rest) < 3 || (rest[0] != '`' && rest[0] != '~') {
		return fence{}, false
	}

	length := runLength(rest, 0, rest[0])
	if length < 3 {
		return fence{}, false
	}
	// An opening backtick fence cannot have backticks in its info string,
	// which keeps ```code``` on one line an inline code span.
	if rest[0] == '`' && strings.Contains(rest[length:], "`") {
		return fence{}, false
	}

	return fence{indent: indent, character: rest[0], length: length}, true
}

func isFenceOpen(line string) bool {
	_, ok := parseFence(line)
	return ok
}

// collectFence returns the lines of a fenced block. A fence that is never
// closed runs to the end of the text.
func collectFence(lines []string, start int) ([]string, int) {
	open, _ := parseFence(lines[start])
	var code []string
	for index := start + 1; index < len(lines); index++ {
		line := lines[index]
		indent := indentOf(line)
		rest := line[indent:]
		if indent <= 3 && len(rest) >= open.length && rest[0] == open.character &&
			runLength(rest, 0, open.character) >= open.length && isBlankLine(rest[runLength(rest, 0, open.character):]) {
			return code, index + 1
		}

		code = append(code, line[min(indent, open.indent):])
	}

	return code, len(lines)
}

func collectIndentedCode(lines []string, start int) ([]string, int) {
	var code []string
	index := start
	for ; index < len(lines); index++ {
		line := lines[index]
		if isBlankLine(line) {
			code = append(code, "")
			continue
		}
		if indentOf(line) < 4 {
			break
		}

		code = append(code, line[4:])
	}

	// Blank lines at the end belong to the text after the block.
	for len(code) > 0 && code[len(code)-1] == "" {
		code = code[:len(code)-1]
		index--
	}

	return code, index
}

func isHeading(line string) bool {
	level, _ := splitHeading(line)
	return level > 0
}

func splitHeading(line string) (int, string) {
	indent := indentOf(line)
	rest := line[indent:]
	level := runLength(rest, 0, '#')
	if indent > 3 || level < 1 || level > 6 || (len(rest) > level && rest[level] != ' ') {
		return 0, ""
	}

	content := strings.TrimSpace(rest[level:])
	if closing := strings.TrimRight(content, "#"); closing != content && (closing == "" || strings.HasSuffix(closing, " ")) {
		content = strings.TrimSpace(closing)
	}

	return level, content
}

func isRule(line string) bool {
	if indentOf(line) > 3 {
		return false
	}

	stripped := strings.ReplaceAll(strings.TrimSpace(line), " ", "")
	if len(stripped) < 3 || (stripped[0] != '-' && stripped[0] != '*' && stripped[0] != '_') {
		return false
	}

	return runLength(stripped, 0, stripped[0]) == len(stripped)
}

func isQuoteLine(line string) bool {
	return indentOf(line) <= 3 && strings.HasPrefix(strings.TrimLeft(line, " "), ">")
}

func collectQuote(lines []string, start int) ([]string, int) {
	var quoted []string
	index := start
	for ; index < len(lines) && isQuoteLine(lines[index]); index++ {
		content := strings.TrimPrefix(strings.TrimLeft(lines[index], " "), ">")
		quoted = append(quoted, strings.TrimPrefix(content, " "))
	}

	return quoted, index
}

// listMarker is the bullet or number that starts a list item.
type listMarker struct {
	indent int
	// kind separates lists: the bullet character, or the delimiter after a number.
	kind    byte
	ordered bool
	number  int
	// content is the column where the item's text starts.
	content int
	// first is the text after the marker on the marker's line.
	first string
}

func parseListMarker(line string) (listMarker, bool) {
	indent := indentOf(line)
	rest := line[indent:]
	if indent > 3 || rest == "" {
		return listMarker{}, false
	}

	marker := listMarker{indent: indent}
	width := 0
	switch {
	case rest[0] == '-' || rest[0] == '+' || rest[0] == '*':
		marker.kind, width = rest[0], 1
	case rest[0] >= '0' && rest[0] <= '9':
		digits := 0
		for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
			digits++
		}
		if digits > 9 || digits >= len(rest) || (rest[digits] != '.' && rest[digits] != ')') {
			return listMarker{}, false
		}

		number, _ := strconv.Atoi(rest[:digits])
		marker.kind, marker.ordered, marker.number, width = rest[digits], true, number, digits+1
	default:
		return listMarker{}, false
	}

	after := rest[width:]
	switch {
	case after == "":
	case after[0] != ' ':
		return listMarker{}, false
	}

	spaces := len(after) - len(strings.TrimLeft(after, " "))
	if spaces > 4 || after == "" || isBlankLine(after) {
		// Five or more spaces start an indented code block after a single space.
		spaces = 1
	}

	marker.content = indent + width + spaces
	marker.first = strings.TrimPrefix(after, strings.Repeat(" ", min(spaces, len(after))))
	if isBlankLine(marker.first) {
		marker.first = ""
	}

	return marker, true
}

// isListStart reports whether the line starts a list. Inside a paragraph only
// a bullet or the number 1 with text can interrupt it, as in CommonMark.
func isListStart(line string, inParagraph bool) bool {
	marker, ok := parseListMarker(line)
	if !ok || isRule(line) {
		return false
	}

	if inParagraph {
		return marker.first != "" && (!marker.ordered || marker.number == 1)
	}

	return true
}

func collectList(lines []string, start, depth int) (mdBlock, int) {
	first, _ := parseListMarker(lines[start])
	list := mdBlock{kind: blockList, ordered: first.ordered, start: first.number}

	index := start
	for index < len(lines) {
		marker, ok := parseListMarker(lines[index])
		if !ok || marker.kind != first.kind || marker.indent > first.indent+1 {
			break
		}

		item, next := collectItem(lines, index, marker, depth)
		list.items = append(list.items, item)
		index = next

		// Blank lines between items keep the list together.
		following := index
		for following < len(lines) && isBlankLine(lines[following]) {
			following++
		}
		if following == index || following >= len(lines) {
			continue
		}
		if next, ok := parseListMarker(lines[following]); ok && next.kind == first.kind && next.indent <= first.indent+1 {
			index = following
		}
	}

	return list, index
}

// collectItem gathers the lines that belong to one list item and parses them
// as blocks. Lines indented to the item's text belong to it, and so does a
// nested marker that is indented by at least two columns, even when that is
// less than the text column. A line indented less continues a paragraph.
func collectItem(lines []string, start int, marker listMarker, depth int) (mdItem, int) {
	var content []string
	first := marker.first
	item := mdItem{}
	if task, rest, ok := splitTask(first); ok {
		item.task, first = task, rest
	}
	content = append(content, first)

	index := start + 1
	for index < len(lines) {
		line := lines[index]
		if isBlankLine(line) {
			next := index
			for next < len(lines) && isBlankLine(lines[next]) {
				next++
			}
			if next >= len(lines) || !belongsToItem(lines[next], marker) {
				break
			}

			for ; index < next; index++ {
				content = append(content, "")
			}
			continue
		}

		indent := indentOf(line)
		switch {
		case indent >= marker.content:
			content = append(content, line[marker.content:])
		case isNestedMarker(line, marker):
			content = append(content, strings.TrimLeft(line, " "))
		case isListLine(line) || content[len(content)-1] == "" || startsBlock(line):
			item.blocks = parseBlocks(content, depth+1)
			return item, index
		default:
			content = append(content, strings.TrimLeft(line, " "))
		}
		index++
	}

	item.blocks = parseBlocks(content, depth+1)
	return item, index
}

func isListLine(line string) bool {
	_, ok := parseListMarker(line)
	return ok
}

func belongsToItem(line string, marker listMarker) bool {
	return indentOf(line) >= marker.content || isNestedMarker(line, marker)
}

func isNestedMarker(line string, marker listMarker) bool {
	if indentOf(line) < marker.indent+2 {
		return false
	}

	_, ok := parseListMarker(strings.TrimLeft(line, " "))
	return ok
}

// startsBlock reports whether the line starts something that cannot continue
// a paragraph.
func startsBlock(line string) bool {
	return isFenceOpen(line) || isHeading(line) || isRule(line) || isQuoteLine(line) || isListStart(line, true)
}

func splitTask(text string) (taskState, string, bool) {
	switch {
	case strings.HasPrefix(text, "[ ] "):
		return openTask, text[4:], true
	case strings.HasPrefix(text, "[x] "), strings.HasPrefix(text, "[X] "):
		return doneTask, text[4:], true
	default:
		return noTask, text, false
	}
}

// splitRow splits a table row at the pipes that are not escaped.
func splitRow(line string) []string {
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(line, "|")

	var cells []string
	var cell strings.Builder
	for index := 0; index < len(line); index++ {
		switch {
		case line[index] == '\\' && index+1 < len(line) && line[index+1] == '|':
			cell.WriteByte('|')
			index++
		case line[index] == '|':
			cells = append(cells, strings.TrimSpace(cell.String()))
			cell.Reset()
		default:
			cell.WriteByte(line[index])
		}
	}

	if rest := strings.TrimSpace(cell.String()); rest != "" || len(cells) == 0 {
		cells = append(cells, rest)
	}

	return cells
}

func isDelimiterRow(line string) bool {
	if !strings.Contains(line, "-") {
		return false
	}

	for _, cell := range splitRow(line) {
		cell = strings.TrimSuffix(strings.TrimPrefix(cell, ":"), ":")
		if cell == "" || strings.Trim(cell, "-") != "" {
			return false
		}
	}

	return true
}

func isTableStart(lines []string, index int) bool {
	if index+1 >= len(lines) || !strings.Contains(lines[index], "|") || !isDelimiterRow(lines[index+1]) {
		return false
	}

	return len(splitRow(lines[index])) == len(splitRow(lines[index+1]))
}

func collectTable(lines []string, start int) (mdBlock, int) {
	header := splitRow(lines[start])
	table := mdBlock{kind: blockTable, lines: []string{lines[start], lines[start+1]}}
	for _, cell := range header {
		table.header = append(table.header, parseInline(cell))
	}

	index := start + 2
	for ; index < len(lines) && !isBlankLine(lines[index]) && !startsBlock(lines[index]); index++ {
		table.lines = append(table.lines, lines[index])

		cells := splitRow(lines[index])
		row := make([][]mdRun, len(header))
		for column := range header {
			if column < len(cells) {
				row[column] = parseInline(cells[column])
			}
		}
		table.rows = append(table.rows, row)
	}

	return table, index
}

// parseInline parses inline Markdown. It flattens nested styles into runs
// that carry their combined flags.
func parseInline(text string) []mdRun {
	var runs []mdRun
	parseInlineSpan(text, 0, 0, nil, &runs)

	merged := runs[:0]
	for _, run := range runs {
		if last := len(merged) - 1; last >= 0 && !run.hardBreak && !merged[last].hardBreak &&
			merged[last].flags == run.flags && merged[last].link == run.link {
			merged[last].text += run.text
			continue
		}

		merged = append(merged, run)
	}

	return merged
}

// inlineSpecial marks the bytes that parseInlineSpan handles itself.
var inlineSpecial = func() (special [256]bool) {
	for _, character := range []byte("\\\n`*_~[!<") {
		special[character] = true
	}

	return special
}()

type delimiter struct {
	character byte
	length    int
}

// inlineMemo remembers searches that found nothing. A search from a position
// that fails fails from every later position of the same text, which keeps
// input such as thousands of unmatched backticks or brackets linear.
type inlineMemo struct {
	noBackticks map[int]bool
	noCloser    map[delimiter]bool
	brackets    []int
}

func parseInlineSpan(text string, depth int, flags mdFlags, link *mdLink, out *[]mdRun) {
	memo := &inlineMemo{}

	var pending strings.Builder
	emit := func(text string, flags mdFlags) {
		if text != "" {
			*out = append(*out, mdRun{text: text, flags: flags, link: link})
		}
	}
	flush := func() {
		emit(pending.String(), flags)
		pending.Reset()
	}

	for index := 0; index < len(text); {
		character := text[index]
		switch character {
		case '\\':
			switch {
			case index+1 < len(text) && text[index+1] == '\n':
				flush()
				*out = append(*out, mdRun{hardBreak: true})
				index += 2
			case index+1 < len(text) && isASCIIPunctuation(text[index+1]):
				pending.WriteByte(text[index+1])
				index += 2
			default:
				pending.WriteByte(character)
				index++
			}
		case '\n':
			// A line break in the source is a line break on screen. Workers
			// write lists of lines without markers, and chat tools show them
			// as written; CommonMark would join them into one paragraph.
			trimmed := strings.TrimRight(pending.String(), " ")
			pending.Reset()
			pending.WriteString(trimmed)
			flush()
			*out = append(*out, mdRun{hardBreak: true})
			index++
		case '`':
			length := runLength(text, index, '`')
			end, ok := memo.findBackticks(text, index+length, length)
			if !ok {
				pending.WriteString(text[index : index+length])
				index += length
				continue
			}

			flush()
			emit(codeSpanText(text[index+length:end]), flags|flagCode)
			index = end + length
		case '*', '_', '~':
			length := runLength(text, index, character)
			if depth < maxInlineDepth && validDelimiter(character, length) {
				before, after := runeBefore(text, index), runeAt(text, index+length)
				if opens, _ := flanking(character, before, after); opens {
					if end, ok := memo.findCloser(text, index+length, delimiter{character, length}); ok {
						flush()
						parseInlineSpan(text[index+length:end], depth+1, flags|delimiterFlags(character, length), link, out)
						index = end + length
						continue
					}
				}
			}

			pending.WriteString(text[index : index+length])
			index += length
		case '[', '!':
			if link == nil && depth < maxInlineDepth {
				if label, target, end, ok := memo.parseLink(text, index); ok {
					flush()
					parseInlineSpan(label, depth+1, flags, &mdLink{target: target}, out)
					index = end
					continue
				}
			}

			pending.WriteByte(character)
			index++
		case '<':
			if link == nil {
				if target, end, ok := parseAutolink(text, index); ok {
					flush()
					*out = append(*out, mdRun{text: target, flags: flags, link: &mdLink{target: target}})
					index = end
					continue
				}
			}

			pending.WriteByte(character)
			index++
		default:
			// Copy ordinary text up to the next special character in one step.
			next := index + 1
			for next < len(text) && !inlineSpecial[text[next]] {
				next++
			}
			pending.WriteString(text[index:next])
			index = next
		}
	}
	flush()
}

func runLength(text string, start int, character byte) int {
	end := start
	for end < len(text) && text[end] == character {
		end++
	}

	return end - start
}

func isASCIIPunctuation(character byte) bool {
	return strings.IndexByte("!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~", character) >= 0
}

func validDelimiter(character byte, length int) bool {
	if character == '~' {
		return length == 2
	}

	return length >= 1 && length <= 3
}

func delimiterFlags(character byte, length int) mdFlags {
	switch {
	case character == '~':
		return flagStrike
	case length == 1:
		return flagItalic
	case length == 2:
		return flagBold
	default:
		return flagBold | flagItalic
	}
}

func runeBefore(text string, index int) rune {
	if index <= 0 {
		return 0
	}

	character, _ := utf8.DecodeLastRuneInString(text[:index])
	return character
}

func runeAt(text string, index int) rune {
	if index >= len(text) {
		return 0
	}

	character, _ := utf8.DecodeRuneInString(text[index:])
	return character
}

func isPunctuation(character rune) bool {
	return unicode.IsPunct(character) || unicode.IsSymbol(character)
}

// flanking tells whether a delimiter run can open or close emphasis, by the
// rules of CommonMark. The underscore does not open or close inside a word,
// so snake_case names stay as they are.
func flanking(character byte, before, after rune) (opens, closes bool) {
	beforeSpace := before == 0 || unicode.IsSpace(before)
	afterSpace := after == 0 || unicode.IsSpace(after)
	beforePunctuation := before != 0 && isPunctuation(before)
	afterPunctuation := after != 0 && isPunctuation(after)

	left := !afterSpace && (!afterPunctuation || beforeSpace || beforePunctuation)
	right := !beforeSpace && (!beforePunctuation || afterSpace || afterPunctuation)
	if character == '_' {
		return left && (!right || beforePunctuation), right && (!left || afterPunctuation)
	}

	return left, right
}

// findBackticks returns the start of the next run of exactly length backticks.
func (memo *inlineMemo) findBackticks(text string, from, length int) (int, bool) {
	if memo.noBackticks[length] {
		return 0, false
	}

	for index := from; index < len(text); {
		if text[index] != '`' {
			index++
			continue
		}

		run := runLength(text, index, '`')
		if run == length {
			return index, true
		}
		index += run
	}

	if memo.noBackticks == nil {
		memo.noBackticks = map[int]bool{}
	}
	memo.noBackticks[length] = true
	return 0, false
}

// findCloser returns the start of the next run that closes the delimiter. It
// skips code spans and escaped characters.
func (memo *inlineMemo) findCloser(text string, from int, open delimiter) (int, bool) {
	if memo.noCloser[open] {
		return 0, false
	}

	for index := from; index < len(text); {
		switch character := text[index]; {
		case character == '\\':
			index += 2
		case character == '`':
			run := runLength(text, index, '`')
			if end, ok := memo.findBackticks(text, index+run, run); ok {
				index = end + run
			} else {
				index += run
			}
		case character == open.character:
			run := runLength(text, index, character)
			if run == open.length {
				if _, closes := flanking(character, runeBefore(text, index), runeAt(text, index+run)); closes {
					return index, true
				}
			}
			index += run
		default:
			index++
		}
	}

	if memo.noCloser == nil {
		memo.noCloser = map[delimiter]bool{}
	}
	memo.noCloser[open] = true
	return 0, false
}

// codeSpanText normalizes the content of an inline code span: line breaks
// become spaces, and one space on both sides is dropped.
func codeSpanText(content string) string {
	content = strings.ReplaceAll(content, "\n", " ")
	if len(content) >= 2 && content[0] == ' ' && content[len(content)-1] == ' ' && strings.Trim(content, " ") != "" {
		content = content[1 : len(content)-1]
	}

	return content
}

// matchBrackets finds the closing bracket of every opening one in one pass.
func (memo *inlineMemo) matchBrackets(text string) []int {
	if memo.brackets != nil {
		return memo.brackets
	}

	memo.brackets = make([]int, len(text))
	var open []int
	for index := 0; index < len(text); index++ {
		switch text[index] {
		case '\\':
			index++
		case '[':
			open = append(open, index)
		case ']':
			if len(open) > 0 {
				memo.brackets[open[len(open)-1]] = index
				open = open[:len(open)-1]
			}
		}
	}

	return memo.brackets
}

// parseLink parses [label](target) and ![label](target) at the index. An image
// is shown as a link to its source.
func (memo *inlineMemo) parseLink(text string, index int) (label, target string, end int, ok bool) {
	start := index
	if text[start] == '!' {
		start++
	}
	if start >= len(text) || text[start] != '[' {
		return "", "", 0, false
	}

	closing := memo.matchBrackets(text)[start]
	if closing == 0 || closing+1 >= len(text) || text[closing+1] != '(' {
		return "", "", 0, false
	}

	target, end, ok = parseLinkTarget(text, closing+2)
	if !ok || target == "" {
		return "", "", 0, false
	}

	label = text[start+1 : closing]
	if strings.TrimSpace(label) == "" {
		label = target
	}

	return label, target, end, true
}

// parseLinkTarget reads the target and an optional title up to the closing
// parenthesis and returns the position after it.
func parseLinkTarget(text string, from int) (string, int, bool) {
	limit := min(len(text), from+maxTargetLength)
	index := from
	for index < limit && text[index] == ' ' {
		index++
	}

	var target string
	if index < limit && text[index] == '<' {
		close := strings.IndexByte(text[index+1:limit], '>')
		if close < 0 {
			return "", 0, false
		}

		target = text[index+1 : index+1+close]
		index += close + 2
	} else {
		begin, nesting := index, 0
		for ; index < limit; index++ {
			character := text[index]
			if character == ' ' || character == '\n' {
				break
			}
			if character == '\\' && index+1 < limit && isASCIIPunctuation(text[index+1]) {
				index++
				continue
			}
			if character == '(' {
				nesting++
			}
			if character == ')' {
				if nesting == 0 {
					break
				}
				nesting--
			}
		}

		target = unescapeTarget(text[begin:index])
	}

	for index < limit && text[index] == ' ' {
		index++
	}
	if index < limit && (text[index] == '"' || text[index] == '\'') {
		close := strings.IndexByte(text[index+1:limit], text[index])
		if close < 0 {
			return "", 0, false
		}

		index += close + 2
		for index < limit && text[index] == ' ' {
			index++
		}
	}
	if index >= limit || text[index] != ')' || strings.ContainsAny(target, " \n") {
		return "", 0, false
	}

	return target, index + 1, true
}

func unescapeTarget(target string) string {
	if !strings.Contains(target, "\\") {
		return target
	}

	var out strings.Builder
	for index := 0; index < len(target); index++ {
		if target[index] == '\\' && index+1 < len(target) && isASCIIPunctuation(target[index+1]) {
			index++
		}
		out.WriteByte(target[index])
	}

	return out.String()
}

// parseAutolink parses <scheme:target>.
func parseAutolink(text string, index int) (string, int, bool) {
	limit := min(len(text), index+maxTargetLength)
	close := strings.IndexByte(text[index+1:limit], '>')
	if close < 0 {
		return "", 0, false
	}

	target := text[index+1 : index+1+close]
	colon := strings.IndexByte(target, ':')
	if colon < 2 || colon > 32 || strings.ContainsAny(target, " <\n") || !unicode.IsLetter(rune(target[0])) {
		return "", 0, false
	}
	for _, character := range target[:colon] {
		if !unicode.IsLetter(character) && !unicode.IsDigit(character) && !strings.ContainsRune("+.-", character) {
			return "", 0, false
		}
	}

	return target, index + close + 2, true
}
