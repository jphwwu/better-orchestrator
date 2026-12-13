package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestWorkerDetailListsEachGrantedGitHubRepository(t *testing.T) {
	m := headerTestModel(t, 150)
	m.data.Workers[0].GitHubRead = []string{"acme/app", "acme/tickets"}

	detail := ansi.Strip(strings.Join(m.workerDetailLines(80), "\n"))
	for _, want := range []string{"GitHub read acme/app", "GitHub read acme/tickets"} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail = %q, want %q", detail, want)
		}
	}
}
