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
	if !strings.Contains(output, control) {
		t.Errorf("%s lost its harmless control", surface)
	}
	for i, marker := range markers {
		if strings.Contains(output, marker) {
			t.Errorf("%s exposed synthetic marker %d", surface, i)
		}
	}
}
