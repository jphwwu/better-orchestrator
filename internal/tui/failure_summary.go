package tui

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	agent "github.com/jphwwu/better-orchestrator/internal/worker"
)

const (
	// A longer or taller error is shown as its summary until the user asks.
	failureShownRunes = 400
	failureShownLines = 6
	// The width of the cause in a summary and of a first line used as one.
	failureCauseWidth = 140
	failureLineWidth  = 200
	// The summary is read on every frame, so only the start of a huge error is
	// searched for it.
	failureParsedBytes = 64 << 10
)

// The patterns name the few shapes in which the runtimes report a provider's
// answer. A number counts as an HTTP status only after one of these words.
var (
	failureStatus  = regexp.MustCompile(`(?i)\b(?:unexpected status|last status:|API Error:|HTTP(?: error| status)?:?|status code:?)\s*([45]\d\d)\b`)
	failureMarkup  = regexp.MustCompile(`(?i)<(?:!doctype\s+html|html|head|body|title|style|script|div|h1|center)[\s/>]`)
	failureContext = regexp.MustCompile(`(?i), (?:url|request id|cf-ray):`)

	pageEnd     = regexp.MustCompile(`(?i)</html\s*>`)
	pageComment = regexp.MustCompile(`(?s)<!--.*?(?:-->|$)`)
	pageTitle   = regexp.MustCompile(`(?is)<title\b[^>]*>(.*?)(?:</title\s*>|$)`)
	pageBody    = regexp.MustCompile(`(?i)<body\b`)
	pageHead    = regexp.MustCompile(`(?is)<head\b.*?(?:</head\s*>|$)`)
	pageCode    = []*regexp.Regexp{
		regexp.MustCompile(`(?is)<style\b.*?(?:</style\s*>|$)`),
		regexp.MustCompile(`(?is)<script\b.*?(?:</script\s*>|$)`),
	}
	pageBlock = regexp.MustCompile(`(?i)</?(?:p|div|h[1-6]|br|hr|li|tr|title|body|section|center)\b[^>]*>`)
	pageTag   = regexp.MustCompile(`</?[A-Za-z!?][^>]*>?`)
)

// failureSummary is what a failed request's error says in one line.
type failureSummary struct {
	line string
	// collapsed is set when the error is a page, a data structure or a long
	// text, which the conversation shows only on request.
	collapsed bool
}

// summarizeFailure reads the status and the cause out of a provider error. It
// only quotes the error: what it does not say stays unsaid.
func summarizeFailure(raw string) failureSummary {
	if len(raw) > failureParsedBytes {
		raw = strings.ToValidUTF8(raw[:failureParsedBytes], "")
		summary := summarizeFailure(raw)
		summary.collapsed = true
		return summary
	}

	text := strings.TrimSpace(clean(raw))
	if text == "" {
		return failureSummary{line: "no cause recorded"}
	}
	summary := failureSummary{
		collapsed: utf8.RuneCountInString(text) > failureShownRunes || strings.Count(text, "\n") >= failureShownLines,
	}

	markup := failureMarkup.FindStringIndex(text)
	// A status inside the provider's page or data is part of what it says, not
	// the status of the answer.
	prefix := text
	if markup != nil {
		prefix = prefix[:markup[0]]
	}
	prefix, _, _ = strings.Cut(prefix, "{")
	status, rest := "", text
	if found := failureStatus.FindStringSubmatchIndex(prefix); found != nil {
		code, _ := strconv.Atoi(text[found[2]:found[3]])
		status = strings.TrimSpace(fmt.Sprintf("HTTP %d %s", code, http.StatusText(code)))
		rest = strings.TrimSpace(text[found[1]:])
		if reason := http.StatusText(code); len(rest) >= len(reason) && strings.EqualFold(rest[:len(reason)], reason) {
			rest = rest[len(reason):]
		}
		rest = strings.TrimLeft(rest, " :-\n")
		if strings.HasPrefix(rest, ",") && failureContext.FindStringIndex(rest) != nil {
			rest = ""
		}
	}

	var cause string
	if markup != nil {
		summary.collapsed = true
		cause = pageCause(text[markup[0]:], status)
		if cause == "" && status == "" {
			cause = "HTML response without readable text"
		}
	} else if message := jsonCause(text); message != "" {
		summary.collapsed = true
		cause = message
	} else {
		cause = firstLine(rest)
		if status != "" {
			cause = withoutContext(cause)
		}
	}

	switch {
	case status == "" && markup == nil && cause == firstLine(text):
		summary.line = ansi.Truncate(cause, failureLineWidth, "…")
	case status == "":
		summary.line = ansi.Truncate(cause, failureCauseWidth, "…")
	case cause == "":
		summary.line = status + " · no cause given"
	default:
		summary.line = status + " · " + ansi.Truncate(cause, failureCauseWidth, "…")
	}
	return summary
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return oneLine(line)
}

// withoutContext drops the address and request ID Codex appends to a body.
func withoutContext(text string) string {
	if found := failureContext.FindStringIndex(text); found != nil {
		text = text[:found[0]]
	}
	return strings.TrimSpace(text)
}

// jsonCause is the message of the first JSON object in the error, in the
// fields the providers' error answers use.
func jsonCause(text string) string {
	start := strings.Index(text, "{")
	if start < 0 {
		return ""
	}
	var body map[string]any
	if json.NewDecoder(strings.NewReader(text[start:])).Decode(&body) != nil {
		return ""
	}
	if nested, ok := body["error"].(map[string]any); ok {
		body = nested
	}
	for _, field := range []string{"message", "error", "detail"} {
		if message, ok := body[field].(string); ok && oneLine(message) != "" {
			// Decoding may bring back characters that were escaped.
			return oneLine(message)
		}
	}
	return ""
}

// pageCause is the visible text of an HTML error page, without the lines that
// only repeat a status already named.
func pageCause(page, status string) string {
	if end := pageEnd.FindStringIndex(page); end != nil {
		page = page[:end[0]]
	} else {
		page = withoutContext(page)
	}
	page = pageComment.ReplaceAllString(page, " ")
	title := ""
	if found := pageTitle.FindStringSubmatch(page); found != nil {
		title = found[1]
	}
	if body := pageBody.FindStringIndex(page); body != nil {
		page = page[body[0]:]
	} else {
		page = pageHead.ReplaceAllString(page, " ")
	}
	for _, code := range pageCode {
		page = code.ReplaceAllString(page, " ")
	}

	visible := func(text string) []string {
		text = pageTag.ReplaceAllString(pageBlock.ReplaceAllString(text, "\n"), " ")
		var lines []string
		// Entities can spell control characters, so clean after unescaping.
		for _, line := range strings.Split(clean(html.UnescapeString(text)), "\n") {
			line = strings.Join(strings.Fields(line), " ")
			if line != "" && !repeatsStatus(line, status) {
				lines = append(lines, line)
			}
		}
		return lines
	}
	lines := visible(page)
	if len(lines) == 0 {
		lines = visible(title)
	}
	return strings.Join(lines, " · ")
}

// repeatsStatus reports a page line such as "400 Bad Request" or "Bad Request"
// next to the status "HTTP 400 Bad Request".
func repeatsStatus(line, status string) bool {
	full, found := strings.CutPrefix(status, "HTTP ")
	if !found {
		return false
	}
	code, reason, _ := strings.Cut(full, " ")
	return strings.EqualFold(line, status) || strings.EqualFold(line, full) ||
		line == code || strings.EqualFold(line, reason)
}

// failureTextLines shows the error of one request in the conversation. A noisy
// error stands as its summary, and with raw also as the whole cleaned text.
func (m model) failureTextLines(request core.Request, label string, width int, raw bool) []string {
	s := m.theme()
	summary := summarizeFailure(request.Error)
	if !summary.collapsed {
		return wrapStyled(label+clean(request.Error), width, s.failure)
	}

	lines := wordWrapStyled(label+summary.line, width, s.failure)
	hint := " shows the full error as plain text"
	if raw {
		lines = append(lines, wrapStyled(clean(request.Error), width, s.text)...)
		hint = " hides the full error"
	}
	if !raw && uncertainWrite(request) {
		lines = append(lines, wordWrapStyled(agent.UncertainWriteNote, width, s.warning)...)
	}
	return append(lines, wordWrapStyled(m.keys.ctrl("T")+hint, width, s.muted)...)
}
