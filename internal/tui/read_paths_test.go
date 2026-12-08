package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestHeaderCountsTheReadPathsAndTheDetailNamesThem(t *testing.T) {
	m := headerTestModel(t, 150)
	m.data.Workers[0].ReadPaths = []string{"/Users/me/tickets", "/Users/me/specs"}
	worker := m.data.Workers[0]

	if header := ansi.Strip(m.conversationHeader(worker, 120)); !strings.Contains(header, "reads 2 paths") {
		t.Errorf("wide header = %q, want the read paths counted", header)
	}
	// The count goes first when room runs out, before the elapsed time.
	if header := ansi.Strip(m.conversationHeader(worker, 52)); strings.Contains(header, "reads") || !strings.Contains(header, "0:41") {
		t.Errorf("narrow header = %q, want the count dropped before the time", header)
	}

	m.data.Workers[0].ReadPaths = []string{"/Users/me/tickets"}
	if header := ansi.Strip(m.conversationHeader(m.data.Workers[0], 120)); !strings.Contains(header, "reads 1 path ") {
		t.Errorf("header = %q, want one read path", header)
	}

	detail := ansi.Strip(strings.Join(m.workerDetailLines(80), "\n"))
	if !strings.Contains(detail, "Read path /Users/me/tickets") {
		t.Errorf("detail = %q, want the read path", detail)
	}
}
