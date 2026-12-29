package sandbox

import "strings"

// LiteralCommandWords returns the arguments of a single literal command.
func LiteralCommandWords(command string) ([]string, bool) {
	segments, ok := parseShell(command)
	if !ok || len(segments) != 1 || segments[0].next != "" || segments[0].redirected {
		return nil, false
	}

	return segments[0].words, true
}

// LiteralCommandSequence returns the words of commands joined by && or a
// statement separator, optionally inside a shell invocation. Pipelines and
// alternatives do not identify which command's failure ended the sequence.
func LiteralCommandSequence(command string) [][]string {
	segments, ok := parseShell(unwrapShell(command))
	if !ok {
		return nil
	}
	commands := make([][]string, 0, len(segments))
	for _, part := range segments {
		if part.redirected || part.next != "" && part.next != "&&" && part.next != ";" {
			return nil
		}
		commands = append(commands, part.words)
	}
	return commands
}

// segment is one simple command of a shell line together with the operator
// that follows it ("&&", "||", ";", "|", or "" at the end).
type segment struct {
	words []string
	next  string
	// redirected reports a redirection, which parseShell admits only to
	// /dev/null or between stdout and stderr.
	redirected bool
}

// parseShell splits a command line into simple commands. It is deliberately
// strict: it reports false for every construct whose meaning depends on the
// shell's expansions, so the caller never has to guess what actually runs.
// Rejected are command and process substitution, parameter expansion, unquoted
// glob, brace, tilde, history and subshell characters, background jobs, here
// documents, and every redirection except to /dev/null or between stdout and
// stderr.
func parseShell(command string) ([]segment, bool) {
	segments, literal := scanShell(command)
	if !literal {
		return nil, false
	}
	return segments, true
}

// scanShell also returns recognizable words from unsupported shell syntax.
// They may identify a Git write to deny, never a command to execute.
func scanShell(command string) ([]segment, bool) {
	var segments []segment
	var words []string
	var word strings.Builder
	inWord, redirected := false, false

	endWord := func() {
		if inWord {
			words = append(words, word.String())
			word.Reset()
			inWord = false
		}
	}
	endSegment := func(operator string) bool {
		endWord()
		if len(words) == 0 {
			return false
		}
		segments = append(segments, segment{words: words, next: operator, redirected: redirected})
		words, redirected = nil, false
		return true
	}

	unsupported := func() ([]segment, bool) {
		if len(words) > 0 {
			segments = append(segments, segment{words: words})
		}
		return segments, false
	}
	literal := true
	runes := []rune(command)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case r == '\'' || r == '"' || r == '`':
			end := closingQuote(runes, i+1, r)
			if end < 0 {
				return unsupported()
			}
			quoted := string(runes[i+1 : end])
			if r == '`' || (r == '"' && strings.ContainsAny(quoted, "$`\\!")) {
				literal = false
				quoted = string(runes[i : end+1])
			}
			word.WriteString(quoted)
			inWord, i = true, end
		case r == '\\':
			if i+1 >= len(runes) || runes[i+1] == '\n' {
				return unsupported()
			}
			i++
			word.WriteRune(runes[i])
			inWord = true
		case r == ' ' || r == '\t':
			endWord()
		case r == '\n' || r == ';':
			if !endSegment(";") {
				literal = false
			}
		case r == '&' && i+1 < len(runes) && runes[i+1] == '&':
			if !endSegment("&&") {
				literal = false
			}
			i++
		case r == '|' && i+1 < len(runes) && runes[i+1] == '|':
			if !endSegment("||") {
				literal = false
			}
			i++
		case r == '|':
			if !endSegment("|") {
				literal = false
			}
		case r == '>' || (r == '&' && i+1 < len(runes) && runes[i+1] == '>'):
			// A redirection may start with a file descriptor number that is
			// still in the current word ("2>").
			fd := ""
			if inWord {
				fd = word.String()
				if fd != "1" && fd != "2" {
					literal = false
					endWord()
				} else {
					word.Reset()
					inWord = false
				}
			}
			if r == '&' {
				if fd != "" {
					literal = false
				}
				fd, i = "&", i+1
			}
			next, ok := redirection(runes, i+1, fd)
			if !ok {
				literal = false
				continue
			}
			i, redirected = next-1, true
		case r == '&':
			literal = false
			endSegment("&")
		case r == '<' && i+1 < len(runes) && runes[i+1] == '<':
			// A here document can contain lines that only look like commands.
			return unsupported()
		case r == '#' && !inWord:
			literal = false
			for i+1 < len(runes) && runes[i+1] != '\n' {
				i++
			}
		case strings.ContainsRune("$*?[]{}^!~#()<>", r):
			// zsh with EXTENDED_GLOB also globs on ~, ^ and #.
			literal = false
			word.WriteRune(r)
			inWord = true
		case r == '=':
			// zsh expands a leading equals sign to a command's path.
			if !inWord {
				return unsupported()
			}
			word.WriteRune(r)
		default:
			word.WriteRune(r)
			inWord = true
		}
	}

	endWord()
	if len(words) == 0 {
		// A trailing separator is allowed only after a complete command.
		if len(segments) == 0 || segments[len(segments)-1].next != ";" {
			return unsupported()
		}
		segments[len(segments)-1].next = ""
		return segments, literal
	}
	segments = append(segments, segment{words: words, redirected: redirected})
	return segments, literal
}

// unwrapShell returns the script of a command of the form `sh -c SCRIPT` or
// `zsh -lc SCRIPT`, as Codex reports the commands it runs, and the command
// itself otherwise. It unwraps one level only.
func unwrapShell(command string) string {
	segments, ok := parseShell(command)
	if !ok || len(segments) != 1 || len(segments[0].words) != 3 {
		return command
	}

	words := segments[0].words
	switch words[0] {
	case "sh", "bash", "zsh", "/bin/sh", "/bin/bash", "/bin/zsh":
	default:
		return command
	}
	if words[1] != "-c" && words[1] != "-lc" {
		return command
	}
	return words[2]
}

func closingQuote(runes []rune, from int, quote rune) int {
	for i := from; i < len(runes); i++ {
		if runes[i] == quote {
			return i
		}
		if quote != '\'' && runes[i] == '\\' {
			i++
		}
	}
	return -1
}

// redirection reads the rest of a redirection after its ">" at runes[start-1]
// and returns the index after it. Allowed are output to /dev/null (">",
// ">>", "&>") and duplicating stdout and stderr onto each other.
func redirection(runes []rune, start int, fd string) (int, bool) {
	i := start
	if i < len(runes) && runes[i] == '>' {
		i++
	}
	if i < len(runes) && runes[i] == '&' {
		if fd == "&" || i+1 >= len(runes) || (runes[i+1] != '1' && runes[i+1] != '2') {
			return 0, false
		}
		end := i + 2
		if end < len(runes) && !isBoundary(runes[end]) {
			return 0, false
		}
		return end, true
	}

	for i < len(runes) && (runes[i] == ' ' || runes[i] == '\t') {
		i++
	}
	const null = "/dev/null"
	if !strings.HasPrefix(string(runes[i:]), null) {
		return 0, false
	}
	end := i + len(null)
	if end < len(runes) && !isBoundary(runes[end]) {
		return 0, false
	}
	return end, true
}

func isBoundary(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == ';' || r == '&' || r == '|'
}
