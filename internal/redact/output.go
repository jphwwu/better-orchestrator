package redact

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

const hidden = "[redacted]"

// Filter is immutable. The zero value still hides credentials recognizable
// by their syntax, including those a provider adds to an error itself.
type Filter struct {
	values []string
}

func New(values []string) Filter {
	var literals []string
	for _, value := range values {
		if value == "" {
			continue
		}
		literals = append(literals, value)
		quoted, _ := json.Marshal(value)
		if escaped := string(quoted[1 : len(quoted)-1]); escaped != value {
			literals = append(literals, escaped)
		}
	}
	slices.SortFunc(literals, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	return Filter{values: slices.Compact(literals)}
}

var (
	knownKeyShapes  = regexp.MustCompile(`\b(?:sk[-_][A-Za-z0-9_-]{8,}|gh[pousr]_[A-Za-z0-9]{16,}|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{20,}|xox[abp]-[A-Za-z0-9-]{10,}|eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*)`)
	auth            = regexp.MustCompile(`(?i)\b(basic|bearer)[ \t:]+[a-z0-9._~+/=-]+`)
	userinfo        = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/\s@]+@`)
	bareUserinfo    = regexp.MustCompile(`[^\s/@:]+:[^\s/@]+@(?:[a-zA-Z0-9-]+\.)+[a-zA-Z0-9-]+`)
	assignmentName  = regexp.MustCompile(`(?i)\b([\w-]*(?:api[-_]?key|token|secret|password|passwd|authorization|cookie|credential)|pwd)$`)
	assignmentValue = regexp.MustCompile(`(?i)^[ \t]*("(?:\\.|[^"\\])*"?|'[^']*'?|(?:basic|bearer)\s+[^\s",;&}\x27]+|[^\s",;&}\x27]+)`)
	flag            = regexp.MustCompile(`(?i)(--(?:api[-_]?key|token|secret|password|passwd|authorization|cookie|credential))\s+("[^"]*"?|'[^']*'?|\S+)`)
)

// Text is for display strings, never protocol envelopes or executable input.
func (f Filter) Text(text string) string {
	if text == "" {
		return ""
	}
	trimmed := strings.TrimSpace(text)
	// Preserve the wrapper accepted by the structured review decoder.
	if strings.HasPrefix(trimmed, "```") && strings.HasSuffix(trimmed, "```") {
		tag, rest, ok := strings.Cut(trimmed[3:], "\n")
		if ok && (strings.TrimSpace(tag) == "" || strings.EqualFold(strings.TrimSpace(tag), "json")) {
			body := strings.TrimSuffix(rest, "```")
			if json.Valid([]byte(body)) {
				return strings.Replace(text, body, f.jsonText(body), 1)
			}
		}
	}
	if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') && json.Valid([]byte(trimmed)) {
		return f.jsonText(text)
	}
	return f.plain(text)
}

func (f Filter) plain(text string) string {
	for _, value := range f.values {
		if len(value) >= 8 {
			text = strings.ReplaceAll(text, value, hidden)
		} else {
			text = replaceWord(text, value)
		}
	}
	// ACP and Claude Code render adjacent tool blocks with newlines.
	if len(f.values) != 0 && strings.Contains(text, "\n") {
		parts := strings.Split(text, "\n")
		f.cleanParts(parts)
		text = strings.Join(parts, "\n")
	}
	if strings.Contains(text, "@") && strings.Contains(text, ":") {
		text = userinfo.ReplaceAllString(text, "${1}")
		text = bareUserinfo.ReplaceAllStringFunc(text, func(match string) string {
			_, host, _ := strings.Cut(match, "@")
			return host
		})
	}
	text = maskAssignments(text)
	if strings.Contains(text, "--") {
		text = flag.ReplaceAllString(text, "${1} "+hidden)
	}
	if mayContainAuthorization(text) {
		text = auth.ReplaceAllStringFunc(text, func(match string) string {
			at := strings.IndexAny(match, " \t:")
			token := strings.TrimSpace(match[at:])
			// Outside an authorization field, require evidence beyond an
			// ordinary word ("Basic tests", "a bearer of news").
			if !strings.ContainsAny(token, "0123456789_~+/=-:") {
				return match
			}
			return match[:at] + " " + hidden
		})
	}
	return ProviderKeys(text)
}

// Match the two sides at each candidate separator. A name cannot cross
// another separator, but a value can span lines and contain assignments.
func maskAssignments(text string) string {
	var result strings.Builder
	copied := 0
	for pos := 0; pos < len(text); {
		at := strings.IndexAny(text[pos:], ":=")
		if at < 0 {
			break
		}
		at += pos
		name := strings.TrimRight(text[pos:at], " \t")
		if name != "" && (name[len(name)-1] == '"' || name[len(name)-1] == '\'') {
			name = name[:len(name)-1]
		}
		end := pos + len(name)
		pos = at + 1
		if !mayEndInCredentialName(name) {
			continue
		}
		// Keep the full potential name, even on a long unbroken line.
		// WordByte includes non-ASCII bytes for Unicode case folds.
		start := len(name)
		for start > 0 && (WordByte(name[start-1]) || name[start-1] == '-') {
			start--
		}
		if !assignmentName.MatchString(name[start:]) {
			continue
		}
		value := assignmentValue.FindStringIndex(text[pos:])
		if value == nil {
			continue
		}
		pos += value[1]
		// A Go short variable declaration is not a credential.
		if strings.HasPrefix(text[at:], ":=") {
			continue
		}
		if copied == 0 {
			result.Grow(len(text))
		}
		result.WriteString(text[copied:end])
		result.WriteString("=" + hidden)
		copied = pos
	}
	if copied == 0 {
		return text
	}
	result.WriteString(text[copied:])
	return result.String()
}

func mayEndInCredentialName(name string) bool {
	if name == "" {
		return false
	}
	var suffixes []string
	switch name[len(name)-1] | 0x20 {
	case 'y':
		suffixes = []string{"apikey", "api-key", "api_key"}
	case 'n':
		suffixes = []string{"token", "authorization"}
	case 't':
		suffixes = []string{"secret"}
	case 'd':
		suffixes = []string{"password", "passwd", "pwd"}
	case 'e':
		suffixes = []string{"cookie"}
	case 'l':
		suffixes = []string{"credential"}
	default:
		return false
	}
	for _, suffix := range suffixes {
		if len(name) >= len(suffix) && strings.EqualFold(name[len(name)-len(suffix):], suffix) {
			return true
		}
	}
	// RE2 also folds long s and Kelvin sign. The longest suffix plus
	// the extra UTF-8 bytes from either fold fits in this window.
	return strings.ContainsAny(name[max(0, len(name)-16):], "ſK")
}

func mayContainAuthorization(text string) bool {
	for {
		at := strings.IndexAny(text, "Bb")
		if at < 0 {
			return false
		}
		text = text[at:]
		if len(text) >= 5 && strings.EqualFold(text[:5], "basic") ||
			len(text) >= 6 && (strings.EqualFold(text[:6], "bearer") || strings.EqualFold(text[:6], "basic")) {
			return true
		}
		text = text[1:]
	}
}

// WordByte prevents a short password from changing unrelated words.
func WordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b >= 128
}

func wholeWord(text string, start, end int) bool {
	return (start == 0 || !WordByte(text[start-1])) && (end == len(text) || !WordByte(text[end]))
}

func replaceWord(text, value string) string {
	var result strings.Builder
	start := 0
	for pos := 0; pos < len(text); {
		i := strings.Index(text[pos:], value)
		if i < 0 {
			break
		}
		i += pos
		pos = i + len(value)
		if !wholeWord(text, i, pos) {
			continue
		}
		result.WriteString(text[start:i])
		result.WriteString(hidden)
		start = pos
	}
	if start == 0 {
		return text
	}
	result.WriteString(text[start:])
	return result.String()
}

// Partial withholds a possible literal prefix at the end of a cumulative
// update. A subsequent update can complete it or disambiguate normal text.
func (f Filter) Partial(text string) string {
	return f.Text(text[:f.prefixStart(text)])
}

func (f Filter) prefixStart(text string) int {
	cut := len(text)
	for _, value := range f.values {
		// Include a complete match. Otherwise the end of a credential
		// that repeats its prefix can make the beginning visible.
		start := max(0, len(text)-len(value))
		for i := start; i < cut; i++ {
			if text[i] == value[0] && strings.HasPrefix(value, text[i:]) && (len(value) >= 8 || i == 0 || !WordByte(text[i-1])) {
				cut = i
				break
			}
		}
	}
	return cut
}

// Stream retains only the recent context needed to recognize a split
// header, plus a possible literal prefix (bounded by the credential size).
// shown is the number of bytes to replace at the next update.
func (f Filter) Stream(raw string) (text, pending string, shown int) {
	cut := f.prefixStart(raw)
	body := raw[:cut]
	start := strings.LastIndexByte(body, '\n') + 1
	const window = 4096
	if len(body)-start > window {
		start = len(body) - window
		for start < len(body) && body[start]&0xc0 == 0x80 {
			start++
		}
	}
	text = f.Text(body)
	if start == 0 && len(text) <= window {
		return text, strings.Clone(raw), len(text)
	}
	tail := body[start:]
	projected := f.Text(tail)
	if !strings.HasSuffix(text, projected) || len(projected) > window {
		// A replacement crossed the window boundary. Keep only the
		// already-filtered suffix for the next update.
		offset := max(0, len(text)-window)
		for offset < len(text) && text[offset]&0xc0 == 0x80 {
			offset++
		}
		tail = text[offset:]
		projected = tail
	}
	return text, strings.Clone(tail + raw[cut:]), len(projected)
}

// ProviderKeys masks recognizable provider keys even if a runtime read
// the login itself, so the launcher never saw its value.
func ProviderKeys(text string) string {
	if !strings.Contains(text, "sk-") && !strings.Contains(text, "sk_") &&
		!strings.Contains(text, "ghp_") && !strings.Contains(text, "gho_") &&
		!strings.Contains(text, "ghu_") && !strings.Contains(text, "ghs_") &&
		!strings.Contains(text, "ghr_") && !strings.Contains(text, "AKIA") &&
		!strings.Contains(text, "AIza") && !strings.Contains(text, "xox") && !strings.Contains(text, "eyJ") {
		return text
	}
	return knownKeyShapes.ReplaceAllString(text, hidden)
}

// Error keeps cancellation, model rejection and other typed errors usable.
func (f Filter) Error(err error) error {
	if err != nil {
		if text := f.Text(err.Error()); text != err.Error() {
			return filteredError{err, text}
		}
	}
	return err
}

type filteredError struct {
	cause error
	text  string
}

func (e filteredError) Error() string { return e.text }
func (e filteredError) Unwrap() error { return e.cause }
