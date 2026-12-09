package sandbox

import (
	"path/filepath"
	"regexp"
	"strings"
)

// These are complete command templates. Neither the message nor the path is
// ever expanded by a shell. Only quoted heredoc delimiters give literal text.
var (
	heredocHeader      = regexp.MustCompile(`^git[ \t]+commit[ \t]+(-[aqsnv]*)(F[ \t]+-[ \t]+|m[ \t]+"\$\(cat[ \t]+)<<[ \t]*'([A-Za-z_][A-Za-z_0-9]*)'[ \t]*$`)
	tempMessageCommand = regexp.MustCompile(`^git[ \t]+commit[ \t]+(-[aqsnv]*F)[ \t]+(?:"\$TMPDIR/([a-zA-Z0-9._/ -]+)"|\$TMPDIR/([a-zA-Z0-9._/-]+))$`)
)

func gitShellSegments(command string, temp PrivateDir) ([]segment, bool) {
	command = unwrapShell(command)
	header, rest, multiline := strings.Cut(command, "\n")
	if multiline {
		if match := heredocHeader.FindStringSubmatch(header); match != nil {
			lines := strings.Split(strings.TrimSuffix(rest, "\n"), "\n")
			for i, line := range lines {
				if line != match[3] {
					continue
				}
				cat := strings.HasPrefix(match[2], "m")
				if (!cat && i != len(lines)-1) || (cat && (i != len(lines)-2 || lines[i+1] != `)"`)) {
					return scanShell(command)
				}
				return []segment{{words: []string{"git", "commit", match[1] + "m", strings.Join(lines[:i], "\n")}}}, true
			}
			return scanShell(command)
		}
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
