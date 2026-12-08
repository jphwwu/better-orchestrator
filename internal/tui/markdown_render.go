package tui

import (
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// markdownRoots lists the checkouts of a worker. A link to a file inside one
// of them is shown as the path relative to it.
type markdownRoots []string

func workerMarkdownRoots(worker core.Worker) markdownRoots {
	var roots markdownRoots
	if worker.Worktree != nil && !worker.WorktreeRemoved {
		roots = append(roots, worker.Worktree.Path)
	}

	return append(roots, worker.Repository)
}

type markdownKey struct {
	text  string
	width int
	theme int
	roots string
}

// markdownCache keeps rendered replies between frames, so that a long
// conversation is parsed once and not on every refresh.
type markdownCache struct {
	mu      sync.Mutex
	entries map[markdownKey][]string
}

const maxMarkdownCacheEntries = 512

func newMarkdownCache() *markdownCache {
	return &markdownCache{entries: make(map[markdownKey][]string)}
}

func (cache *markdownCache) get(key markdownKey) ([]string, bool) {
	if cache == nil {
		return nil, false
	}

	cache.mu.Lock()
	defer cache.mu.Unlock()
	lines, ok := cache.entries[key]
	return lines, ok
}

func (cache *markdownCache) put(key markdownKey, lines []string) {
	if cache == nil {
		return
	}

	cache.mu.Lock()
	defer cache.mu.Unlock()
	if len(cache.entries) >= maxMarkdownCacheEntries {
		clear(cache.entries)
	}
	cache.entries[key] = lines
}

// markdownLines renders text as Markdown into lines of at most width cells.
// Input that is too large to render quickly comes back as plain wrapped text.
func (m model) markdownLines(text string, width int, roots markdownRoots) []string {
	width = max(1, width)
	key := markdownKey{text: text, width: width, theme: themeIndex(m.theme().id), roots: strings.Join(roots, "\x00")}
	if lines, ok := m.markdown.get(key); ok {
		return lines
	}

	lines := renderMarkdown(m.theme(), text, width, roots)
	m.markdown.put(key, lines)
	return lines
}

func renderMarkdown(s *theme, text string, width int, roots markdownRoots) []string {
	if len(text) > maxMarkdownBytes {
		return plainLines(s, text, width)
	}

	renderer := markdownRenderer{s: s, roots: roots}
	lines := renderer.blocks(parseMarkdown(markdownSource(text)), width)
	for index, line := range lines {
		lines[index] = ansi.Truncate(line, width, "")
	}

	return lines
}

func plainLines(s *theme, text string, width int) []string {
	var lines []string
	for _, line := range strings.Split(ansi.Hardwrap(markdownSource(text), width, true), "\n") {
		lines = append(lines, s.text.Render(line))
	}

	return lines
}

type markdownRenderer struct {
	s     *theme
	roots markdownRoots
}

func (r markdownRenderer) blocks(blocks []mdBlock, width int) []string {
	var lines []string
	for index, block := range blocks {
		if index > 0 && (block.blankBefore || block.kind == blockHeading || blocks[index-1].kind == blockHeading) {
			lines = append(lines, "")
		}

		lines = append(lines, r.block(block, width)...)
	}

	return lines
}

func (r markdownRenderer) block(block mdBlock, width int) []string {
	switch block.kind {
	case blockHeading:
		return r.heading(block, width)
	case blockList:
		return r.list(block, width)
	case blockCode:
		return r.code(block.lines, width)
	case blockQuote:
		bar := r.s.muted.Render("│") + " "
		var lines []string
		for _, line := range r.blocks(block.children, max(1, width-2)) {
			lines = append(lines, bar+line)
		}

		return lines
	case blockRule:
		return []string{r.s.border.Render(strings.Repeat("─", width))}
	case blockTable:
		return r.table(block, width)
	default:
		return r.paragraph(block.runs, width)
	}
}

func (r markdownRenderer) paragraph(runs []mdRun, width int) []string {
	return r.renderRuns(wrapRuns(r.resolveLinks(runs), width), r.s.text)
}

func (r markdownRenderer) heading(block mdBlock, width int) []string {
	runs := make([]mdRun, len(block.runs))
	for index, run := range block.runs {
		run.flags |= flagBold
		runs[index] = run
	}

	base := r.s.bold
	if block.level <= 2 {
		base = r.s.accent
	}

	return r.renderRuns(wrapRuns(r.resolveLinks(runs), width), base)
}

func (r markdownRenderer) renderRuns(lines [][]mdRun, base lipgloss.Style) []string {
	rendered := make([]string, len(lines))
	for index, line := range lines {
		var out strings.Builder
		for _, run := range line {
			out.WriteString(r.runStyle(run, base).Render(run.text))
		}

		rendered[index] = out.String()
	}

	return rendered
}

func (r markdownRenderer) runStyle(run mdRun, base lipgloss.Style) lipgloss.Style {
	style := base
	switch {
	case run.flags&flagCode != 0:
		// The text color, not the muted code color: it stays readable on the
		// tinted background in every theme, including Auto on a light terminal.
		style = lipgloss.NewStyle().Foreground(r.s.palette.text).Background(r.s.palette.tab)
	case run.flags&flagHint != 0:
		style = base.Italic(true)
	}

	if run.flags&flagBold != 0 {
		style = style.Bold(true)
	}
	if run.flags&flagItalic != 0 {
		style = style.Italic(true)
	}
	if run.flags&flagStrike != 0 {
		style = style.Strikethrough(true)
	}
	if run.link != nil {
		style = style.Underline(true)
		if run.flags&flagCode == 0 {
			style = style.Foreground(r.s.palette.accent)
		}
	}

	return style
}

// code draws a code block on the ink background across the full width. Lines
// keep their indentation; a line longer than the block continues on the next
// row, marked with an arrow.
func (r markdownRenderer) code(code []string, width int) []string {
	body := lipgloss.NewStyle().Foreground(r.s.palette.text).Background(r.s.palette.ink)
	marker := lipgloss.NewStyle().Foreground(r.s.palette.text).Background(r.s.palette.ink).Bold(true)
	inner := max(1, width-2)

	var lines []string
	for _, source := range code {
		for index, row := range strings.Split(ansi.Hardwrap(source, inner, true), "\n") {
			lead := body.Render(" ")
			if index > 0 {
				lead = marker.Render("↪")
			}

			padding := max(0, width-2-ansi.StringWidth(row))
			lines = append(lines, lead+body.Render(row+strings.Repeat(" ", padding)+" "))
		}
	}

	return lines
}

func (r markdownRenderer) list(block mdBlock, width int) []string {
	labels := make([]string, len(block.items))
	labelWidth := 0
	for index, item := range block.items {
		switch {
		case item.task == openTask:
			labels[index] = "☐ "
		case item.task == doneTask:
			labels[index] = "☑ "
		case block.ordered:
			labels[index] = strconv.Itoa(block.start+index) + ". "
		default:
			labels[index] = "• "
		}

		labelWidth = max(labelWidth, ansi.StringWidth(labels[index]))
	}

	var lines []string
	for index, item := range block.items {
		label := r.s.muted.Render(labels[index] + strings.Repeat(" ", labelWidth-ansi.StringWidth(labels[index])))
		content := r.blocks(item.blocks, max(1, width-labelWidth))
		if len(content) == 0 {
			lines = append(lines, label)
			continue
		}

		for lineIndex, line := range content {
			switch {
			case lineIndex == 0:
				lines = append(lines, label+line)
			case line == "":
				lines = append(lines, "")
			default:
				lines = append(lines, strings.Repeat(" ", labelWidth)+line)
			}
		}
	}

	return lines
}

// table aligns the columns when they fit. Otherwise it shows the source rows
// as they are, wrapped, so that no cell is cut.
func (r markdownRenderer) table(block mdBlock, width int) []string {
	columns := len(block.header)
	widths := make([]int, columns)
	cells := make([][][]mdRun, 0, len(block.rows)+1)
	for _, row := range append([][][]mdRun{block.header}, block.rows...) {
		resolved := make([][]mdRun, columns)
		for column := range columns {
			resolved[column] = r.resolveLinks(row[column])
			widths[column] = max(widths[column], runsWidth(resolved[column]))
		}
		cells = append(cells, resolved)
	}

	total := (columns - 1) * 3
	for _, columnWidth := range widths {
		total += columnWidth
	}
	if total > width {
		var lines []string
		for _, source := range block.lines {
			lines = append(lines, plainLines(r.s, source, width)...)
		}

		return lines
	}

	var lines []string
	separator := r.s.border.Render(" │ ")
	for rowIndex, row := range cells {
		var line strings.Builder
		for column, cell := range row {
			if column > 0 {
				line.WriteString(separator)
			}

			for _, run := range cell {
				if rowIndex == 0 {
					run.flags |= flagBold
				}
				line.WriteString(r.runStyle(run, r.s.text).Render(run.text))
			}
			line.WriteString(strings.Repeat(" ", widths[column]-runsWidth(cell)))
		}

		lines = append(lines, strings.TrimRight(line.String(), " "))
		if rowIndex == 0 {
			var rule []string
			for _, columnWidth := range widths {
				rule = append(rule, strings.Repeat("─", columnWidth))
			}
			lines = append(lines, r.s.border.Render(strings.Join(rule, "─┼─")))
		}
	}

	return lines
}

func runsWidth(runs []mdRun) int {
	width := 0
	for _, run := range runs {
		width += ansi.StringWidth(run.text)
	}

	return width
}

func plainText(runs []mdRun) string {
	var text strings.Builder
	for _, run := range runs {
		text.WriteString(run.text)
	}

	return text.String()
}

// resolveLinks decides what the reader sees of every link. A link to a file in
// the worker's checkouts shows the path relative to them. Other links show
// their text; a text that looks like an address but names another one is
// followed by the real target, so that the text cannot hide where a link goes.
// The raw text shows every target.
func (r markdownRenderer) resolveLinks(runs []mdRun) []mdRun {
	var out []mdRun
	for index := 0; index < len(runs); {
		link := runs[index].link
		if link == nil {
			out = append(out, runs[index])
			index++
			continue
		}

		end := index
		for end < len(runs) && runs[end].link == link {
			end++
		}

		out = append(out, r.linkRuns(runs[index:end], link)...)
		index = end
	}

	return out
}

func (r markdownRenderer) linkRuns(group []mdRun, link *mdLink) []mdRun {
	label := plainText(group)
	if shown, inside := r.roots.relative(link.target); inside {
		if namesPath(label, shown) {
			return []mdRun{{text: shown, flags: group[0].flags, link: link}}
		}

		return withHint(group, shown)
	}

	if (looksLikeAddress(label) || looksLikePath(label)) && !namesTarget(label, link.target) {
		return withHint(group, link.target)
	}

	return group
}

// namesTarget reports whether a link's text names a target outside the
// checkouts: the same web address, or the same path written out in full.
func namesTarget(label, target string) bool {
	if isExternal(target) {
		return sameAddress(label, target)
	}

	label = strings.TrimSpace(label)
	return label == target || label == strings.TrimPrefix(target, "file://")
}

// looksLikePath reports whether text reads as a file path, which a reader
// would trust as the file the link opens: it has a directory separator, starts
// at the home directory, or ends in an extension.
func looksLikePath(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" || strings.ContainsAny(text, " \t") {
		return false
	}
	if strings.ContainsAny(text, `/\`) || strings.HasPrefix(text, "~") {
		return true
	}

	extension := strings.TrimPrefix(path.Ext(stripLine(text)), ".")
	return extension != "" && len(extension) <= 10 && strings.IndexFunc(extension, func(character rune) bool {
		return !unicode.IsLetter(character) && !unicode.IsDigit(character)
	}) < 0
}

// withHint appends text that Better Orchestrator adds to a link, in italics.
func withHint(group []mdRun, hint string) []mdRun {
	out := make([]mdRun, 0, len(group)+2)
	out = append(out, group...)
	return append(out, mdRun{text: " "}, mdRun{text: "(" + hint + ")", flags: flagHint})
}

// namesPath reports whether a link's text is the path it points to, with or
// without its directories and line number.
func namesPath(label, shown string) bool {
	label = strings.TrimSpace(label)
	withoutLine := stripLine(shown)
	return label == shown || label == withoutLine || label == path.Base(withoutLine) ||
		stripLine(label) == withoutLine || stripLine(label) == path.Base(withoutLine)
}

func stripLine(text string) string {
	for range 2 {
		colon := strings.LastIndexByte(text, ':')
		if colon < 0 || colon == len(text)-1 || strings.Trim(text[colon+1:], "0123456789") != "" {
			break
		}

		text = text[:colon]
	}

	return text
}

// isExternal reports whether a target leaves the machine: a URL with a scheme
// other than file, a scheme like mailto, or a protocol-relative "//host".
func isExternal(target string) bool {
	if strings.HasPrefix(target, "//") || strings.HasPrefix(target, `\\`) {
		return true
	}
	if scheme, _, found := strings.Cut(target, ":"); found {
		switch strings.ToLower(scheme) {
		case "mailto", "tel", "javascript", "data", "vbscript":
			return true
		}
	}

	scheme, _, found := strings.Cut(target, "://")
	return found && !strings.EqualFold(scheme, "file") && !strings.ContainsAny(scheme, "/ ")
}

// looksLikeAddress reports whether text reads as a web address or host name,
// which a reader would trust as the destination.
func looksLikeAddress(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" || strings.ContainsAny(text, " \t") {
		return false
	}
	if strings.Contains(text, "://") || strings.HasPrefix(strings.ToLower(text), "www.") {
		return true
	}

	host, _, _ := strings.Cut(text, "/")
	dot := strings.LastIndexByte(host, '.')
	if dot < 1 || dot == len(host)-1 {
		return false
	}

	suffix := host[dot+1:]
	return len(suffix) >= 2 && len(suffix) <= 6 && strings.IndexFunc(suffix, func(character rune) bool {
		return !unicode.IsLetter(character)
	}) < 0
}

// sameAddress reports whether a link's text names its target, ignoring the
// scheme, "www." and a trailing slash. A text that stops at a path boundary of
// the target counts as the same.
func sameAddress(label, target string) bool {
	label, target = normalizeAddress(label), normalizeAddress(target)
	if label == target {
		return true
	}

	rest, found := strings.CutPrefix(target, label)
	return found && rest != "" && strings.ContainsRune("/?#", rune(rest[0]))
}

func normalizeAddress(address string) string {
	address = strings.ToLower(strings.TrimSpace(address))
	if _, rest, found := strings.Cut(address, "://"); found {
		address = rest
	}
	address = strings.TrimPrefix(address, "//")

	address = strings.TrimPrefix(address, "www.")
	return strings.TrimRight(address, "/")
}

// relative returns the path of a link target relative to the first root that
// contains it, with a line number when the target names one. A relative target
// counts when it stays inside the checkout. Nothing here touches the file system.
func (roots markdownRoots) relative(target string) (string, bool) {
	if isExternal(target) {
		return "", false
	}

	location := strings.TrimPrefix(target, "file://")
	line := ""
	if before, fragment, found := strings.Cut(location, "#"); found {
		location = before
		line = fragmentLine(fragment)
	}
	if strings.Contains(location, "%") {
		if unescaped, err := url.PathUnescape(location); err == nil {
			location = unescaped
		}
	}
	// A percent escape can produce a control character, which must not reach
	// the terminal.
	if markdownSource(location) != location {
		return "", false
	}

	withoutLine := stripLine(location)
	if withoutLine != location && line == "" {
		line = strings.TrimPrefix(location[len(withoutLine):], ":")
	}
	location = withoutLine
	if location == "" || strings.HasPrefix(location, "~") {
		return "", false
	}

	shown := ""
	if path.IsAbs(location) {
		best := -1
		for _, root := range roots {
			if root == "" || !path.IsAbs(root) {
				continue
			}

			if rest, inside := within(canonicalPath(root), canonicalPath(location)); inside && (best < 0 || len(root) > best) {
				shown, best = rest, len(root)
			}
		}
		if best < 0 {
			return "", false
		}
	} else {
		shown = path.Clean(location)
	}
	if shown == "." || shown == ".." || strings.HasPrefix(shown, "../") || path.IsAbs(shown) {
		return "", false
	}
	if line != "" {
		shown += ":" + line
	}

	return shown, true
}

// canonicalPath makes macOS's /private/tmp and /tmp compare equal.
func canonicalPath(location string) string {
	location = path.Clean(location)
	if rest, found := strings.CutPrefix(location, "/private/"); found {
		return "/" + rest
	}

	return location
}

func within(root, location string) (string, bool) {
	if root == "/" {
		return strings.TrimPrefix(location, "/"), location != "/"
	}

	rest, found := strings.CutPrefix(location, root+"/")
	return rest, found && rest != ""
}

// fragmentLine reads GitHub's #L12 and #L12-L20 as the first line number.
func fragmentLine(fragment string) string {
	fragment, found := strings.CutPrefix(fragment, "L")
	if !found {
		return ""
	}

	end := 0
	for end < len(fragment) && fragment[end] >= '0' && fragment[end] <= '9' {
		end++
	}

	return fragment[:end]
}

// wrapRuns breaks runs into lines of at most width cells. It breaks at spaces,
// and inside a word only when the word is longer than a whole line. A hard
// break forces a new line.
func wrapRuns(runs []mdRun, width int) [][]mdRun {
	width = max(1, width)

	var lines [][]mdRun
	var current []mdRun
	currentWidth := 0
	endLine := func() {
		lines = append(lines, current)
		current, currentWidth = nil, 0
	}

	for _, token := range tokenize(runs) {
		switch {
		case token.breaks:
			endLine()
		default:
			wordWidth := runsWidth(token.word)
			if currentWidth > 0 && currentWidth+1+wordWidth > width {
				endLine()
			}

			if wordWidth > width {
				for _, piece := range splitWord(token.word, width) {
					if currentWidth > 0 {
						endLine()
					}

					current, currentWidth = piece, runsWidth(piece)
				}
				continue
			}

			if currentWidth > 0 {
				current = append(current, token.gap)
				currentWidth++
			}
			current = append(current, token.word...)
			currentWidth += wordWidth
		}
	}

	if len(current) > 0 || len(lines) == 0 {
		endLine()
	}

	return lines
}

type wrapToken struct {
	// word is the text between two spaces, in its styles.
	word []mdRun
	// gap is the space before the word. It is highlighted when it lies inside
	// one inline code span.
	gap    mdRun
	breaks bool
}

func tokenize(runs []mdRun) []wrapToken {
	var tokens []wrapToken
	var word []mdRun
	gap := mdRun{text: " "}
	closeWord := func() {
		if word != nil {
			tokens = append(tokens, wrapToken{word: word, gap: gap})
			word, gap = nil, mdRun{text: " "}
		}
	}

	for _, run := range runs {
		if run.hardBreak {
			closeWord()
			tokens = append(tokens, wrapToken{breaks: true})
			continue
		}

		parts := strings.Split(run.text, " ")
		for index, part := range parts {
			if index > 0 {
				closeWord()
				if run.flags&flagCode != 0 && part != "" && len(tokens) > 0 && tokens[len(tokens)-1].word != nil {
					gap = mdRun{text: " ", flags: run.flags}
				}
			}
			if part != "" {
				word = append(word, mdRun{text: part, flags: run.flags, link: run.link})
			}
		}
	}
	closeWord()

	return tokens
}

// splitWord cuts a word that is longer than a line into pieces of at most
// width cells, keeping each piece's styles.
func splitWord(word []mdRun, width int) [][]mdRun {
	text := plainText(word)
	var pieces []string
	for _, piece := range strings.Split(ansi.Hardwrap(text, width, true), "\n") {
		if piece != "" {
			pieces = append(pieces, piece)
		}
	}

	total := 0
	for _, piece := range pieces {
		total += len(piece)
	}
	if total != len(text) {
		// Never lose text: if the pieces do not add up, keep the first style.
		var plain [][]mdRun
		for _, piece := range pieces {
			plain = append(plain, []mdRun{{text: piece, flags: word[0].flags, link: word[0].link}})
		}

		return plain
	}

	var lines [][]mdRun
	runIndex, offset := 0, 0
	for _, piece := range pieces {
		var line []mdRun
		for remaining := len(piece); remaining > 0; {
			run := word[runIndex]
			take := min(len(run.text)-offset, remaining)
			line = append(line, mdRun{text: run.text[offset : offset+take], flags: run.flags, link: run.link})
			offset += take
			remaining -= take
			if offset == len(run.text) {
				runIndex++
				offset = 0
			}
		}

		lines = append(lines, line)
	}

	return lines
}
