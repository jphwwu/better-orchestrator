package sandbox

import (
	"path/filepath"
	"regexp"
	"strings"
)

// These are complete command templates. Neither the message nor the path is
// ever expanded by a shell. Unquoted heredocs must contain no shell escapes or expansions.
var (
	heredocHeader      = regexp.MustCompile(`^git[ \t]+commit[ \t]+(-[aqsnv]*)(F[ \t]+-[ \t]+|m[ \t]+"\$\(cat[ \t]+)<<[ \t]*(['"]?)([A-Za-z_][A-Za-z_0-9]*)(['"]?)[ \t]*$`)
	tempMessageCommand = regexp.MustCompile(`^git[ \t]+commit[ \t]+(-[aqsnv]*F)[ \t]+(?:"\$TMPDIR/([a-zA-Z0-9._/ -]+)"|\$TMPDIR/([a-zA-Z0-9._/-]+))$`)
	// resetWIPCommand is the WIP reset the broker runs, spelled as a worker
	// types it. A shell scanner takes the unquoted ~ for a glob operator, but
	// the broker never gives the line to a shell: it runs these words as
	// they are.
	resetWIPCommand = regexp.MustCompile(`^git[ \t]+reset[ \t]+--soft[ \t]+((?:HEAD|[0-9a-f]{40}|[0-9a-f]{64})~1)[ \t]*\n?$`)
)

func gitShellSegments(command string, temp PrivateDir) ([]segment, bool) {
	command = unwrapShell(command)
	header, rest, multiline := strings.Cut(command, "\n")
	if multiline {
		if words, ok := literalHeredoc(header, rest); ok {
			return []segment{{words: words}}, true
		}
	}
	if match := resetWIPCommand.FindStringSubmatch(command); match != nil {
		return []segment{{words: []string{"git", "reset", "--soft", match[1]}}}, true
	}
	if match := tempMessageCommand.FindStringSubmatch(command); match != nil && temp.Path() != "" {
		path := match[2] + match[3]
		if !filepath.IsLocal(path) || filepath.Clean(path) != path {
			return scanShell(command)
		}
		return []segment{{words: []string{"git", "commit", match[1], filepath.Join(temp.Path(), path)}}}, true
	}

	return scanShell(command)
}

func literalHeredoc(header, rest string) ([]string, bool) {
	match := heredocHeader.FindStringSubmatch(header)
	if match == nil || match[3] != match[5] {
		return nil, false
	}

	lines := strings.Split(strings.TrimSuffix(rest, "\n"), "\n")
	for i, line := range lines {
		if line != match[4] {
			continue
		}

		cat := strings.HasPrefix(match[2], "m")
		if (!cat && i != len(lines)-1) || (cat && (i != len(lines)-2 || lines[i+1] != `)"`)) {
			return nil, false
		}
		body := strings.Join(lines[:i], "\n")
		if match[3] == "" && strings.ContainsAny(body, "$`\\") {
			return nil, false
		}
		return []string{"git", "commit", match[1] + "m", body}, true
	}
	return nil, false
}

func (c *classifier) messagePath(path string) (string, bool) {
	if strings.HasPrefix(path, "-") {
		return "", false
	}
	if c.gitPath(path) {
		return path, true
	}

	temp := c.scope.MessageTemp.Path()
	if temp == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", false
	}
	if within(temp, path) {
		return path, true
	}

	// The Codex environment points TMPDIR at a service-owned link that
	// changes during an escalation. Never read through that link.
	alias := c.scope.MessageTempAlias
	if alias != "" && within(alias, path) {
		resolved, err := filepath.EvalSymlinks(alias)
		if err == nil && resolved == temp {
			relative, err := filepath.Rel(alias, path)
			if err == nil {
				return filepath.Join(temp, relative), true
			}
		}
	}
	return "", false
}
