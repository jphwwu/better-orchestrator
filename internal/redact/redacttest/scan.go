// Package redacttest scans synthetic output without repeating it on failure.
package redacttest

import (
	"strings"
	"testing"
)

// Split markers are listed by fragment, so separate events, JSON fields and
// even a checkpoint taken before the second chunk are checked independently.
func Check(t testing.TB, surface, output, control string, markers ...string) {
	t.Helper()
	before, after, found := strings.Cut(output, control)
	if control == "" || !found {
		t.Errorf("%s lost its harmless control", surface)
		return
	}
	if i := leak(output, markers); i >= 0 {
		t.Errorf("%s exposed synthetic marker %d", surface, i)
		return
	}

	// Put one leak at a time inside the actual field that carried the
	// control. Keep the control intact and never write the copy to disk.
	for i, marker := range markers {
		tainted := before + control + " " + marker + after
		if leak(tainted, markers) < 0 {
			t.Errorf("%s scan missed injected marker %d", surface, i)
		}
	}
}

func leak(output string, markers []string) int {
	for i, marker := range markers {
		if strings.Contains(output, marker) {
			return i
		}
	}
	return -1
}
