package tui

import (
	"runtime"
	"strings"
)

// keyNotation picks how Control shortcuts are written on screen. The TUI
// decides once at startup from the operating system of its own process, so
// the shell that launched it does not matter.
type keyNotation struct {
	mac bool
}

func notationFor(goos string) keyNotation {
	return keyNotation{mac: goos == "darwin"}
}

func currentNotation() keyNotation {
	return notationFor(runtime.GOOS)
}

// ctrl writes Control plus a letter: "⌃K" on macOS, "Ctrl+K" elsewhere.
func (n keyNotation) ctrl(letter string) string {
	if n.mac {
		return "⌃" + letter
	}

	return "Ctrl+" + letter
}

// ctrlPair writes two Control shortcuts that belong together, such as the
// scroll keys: "⌃U/⌃D" on macOS, "Ctrl+U/D" elsewhere.
func (n keyNotation) ctrlPair(first, second string) string {
	if n.mac {
		return "⌃" + first + "/⌃" + second
	}

	return "Ctrl+" + first + "/" + second
}

// spelledCtrl spells the physical keys out, for help text.
func (n keyNotation) spelledCtrl(letter string) string {
	if n.mac {
		return "Control+" + letter
	}

	return "Ctrl+" + letter
}

// show writes one key as the Bubble Tea key string names it ("ctrl+k",
// "f3", "alt+up") in the notation of the operating system.
func (n keyNotation) show(key string) string {
	if letter, ok := strings.CutPrefix(key, "ctrl+"); ok {
		return n.ctrl(strings.ToUpper(letter))
	}
	if rest, ok := strings.CutPrefix(key, "alt+"); ok {
		return "Alt+" + n.show(rest)
	}
	if rest, ok := strings.CutPrefix(key, "shift+"); ok {
		return "Shift+" + n.show(rest)
	}

	switch key {
	case "up":
		return "↑"
	case "down":
		return "↓"
	case "pgup":
		return "PgUp"
	case "pgdown":
		return "PgDn"
	case "enter", "esc", "tab", "space":
		return strings.ToUpper(key[:1]) + key[1:]
	}

	if strings.HasPrefix(key, "f") && len(key) > 1 && key[1] >= '0' && key[1] <= '9' {
		return strings.ToUpper(key)
	}

	return key
}

// showAll writes keys that belong together, such as "⌃U/⌃D" on macOS and
// "Ctrl+U/D" elsewhere.
func (n keyNotation) showAll(keys []string) string {
	if len(keys) == 2 && strings.HasPrefix(keys[0], "ctrl+") && strings.HasPrefix(keys[1], "ctrl+") {
		return n.ctrlPair(strings.ToUpper(keys[0][5:]), strings.ToUpper(keys[1][5:]))
	}

	shown := make([]string, len(keys))
	for index, key := range keys {
		shown[index] = n.show(key)
	}

	return strings.Join(shown, "/")
}
