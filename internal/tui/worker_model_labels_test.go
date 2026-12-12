package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestShortWorkerModelNames(t *testing.T) {
	for _, tc := range []struct {
		runtime core.Runtime
		model   string
		want    string
	}{
		{core.RuntimeCodex, "gpt-6.3-astra", "astra 6.3"},
		{core.RuntimeCodex, "gpt-6.2-sol", "sol 6.2"},
		{core.RuntimeCodex, "gpt-5.1-codex-max", "codex-max 5.1"},
		{core.RuntimeCodex, "gpt-5.1", "5.1"},
		{core.RuntimeCodex, "gpt-astra", "astra"},
		{core.RuntimeCodex, "gpt-codex-max", "codex-max"},
		{core.RuntimeOpenCode, "openai/gpt-5.1", "openai/gpt-5.1"},
		{core.RuntimeClaudeCode, "claude-opus-4-7", "claude-opus-4-7"},
		{core.RuntimeCopilot, "gpt-6.3-astra", "astra"},
	} {
		t.Run(string(tc.runtime)+"/"+tc.model, func(t *testing.T) {
			worker := core.Worker{Runtime: tc.runtime, EffectiveModel: tc.model}
			worker.Name = "Worker"
			m := testModel(150, 30)
			got := strings.TrimSpace(ansi.Strip(m.conversationHeader(worker, 100)))
			if want := "Worker · " + tc.want; got != want {
				t.Errorf("header = %q, want %q", got, want)
			}
		})
	}
}

func TestCodexModelVersionsDistinguishWorkersInEveryLayout(t *testing.T) {
	for _, layout := range []string{"table", "cards", "grouped", "header"} {
		t.Run(layout, func(t *testing.T) {
			m := flatTestModel(150, 30)
			m.data.Workers[0].EffectiveModel = "gpt-6.2-astra"
			m.data.Workers[1].EffectiveModel = "gpt-6.3-astra"
			var text string
			switch layout {
			case "header":
				text = headerRow(m)
				m.selected = 1
				text += "\n" + headerRow(m)
			case "table":
				m.inboxOpen = true
				_, y := find(t, m, "MODEL")
				text = strings.Join(screen(m)[y+1:y+3], "\n")
			default:
				if layout == "grouped" {
					m.settings.WorkerGrouping = local.GroupByConversation
					m.sessions[0].info.Shared = true
				}
				g := m.geometry()
				text = strings.Join(m.workerList(g.workers.w, g), "\n")
			}

			for _, want := range []string{"astra 6.2", "astra 6.3"} {
				if !strings.Contains(ansi.Strip(text), want) {
					t.Errorf("missing %q in:\n%s", want, ansi.Strip(text))
				}
			}
		})
	}
}

func TestNarrowModelLabelsDropTheVersionFirst(t *testing.T) {
	for _, width := range []int{30, 50, 65, 80, 92, 100, 120, 150, 200} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			m := flatTestModel(width, 30)
			m.sessions[0].info.Shared = true
			m.data.Workers[0].EffectiveModel = "gpt-6." + strings.Repeat("3", 200) + "-astra"
			for _, grouping := range []local.WorkerGrouping{local.GroupFlat, local.GroupByConversation} {
				m.settings.WorkerGrouping = grouping
				g := m.geometry()
				assertFamilyWithoutVersion(t, ansi.Strip(strings.Join(m.workerList(g.workers.w, g), "\n")), string(grouping))
				fitsTheTerminal(t, m)
			}

			assertFamilyWithoutVersion(t, headerRow(m), "header")
			m.settings.WorkerGrouping = local.GroupFlat
			m.inboxOpen = true
			if width >= 80 {
				_, y := find(t, m, "MODEL")
				assertFamilyWithoutVersion(t, screen(m)[y+1], "MODEL")
			}
			fitsTheTerminal(t, m)
		})
	}
}

func assertFamilyWithoutVersion(t *testing.T, text, layout string) {
	t.Helper()
	if !strings.Contains(text, "astra") || strings.Contains(text, "astra 6") {
		t.Errorf("%s: want the family without a partial version in %q", layout, text)
	}
}

func TestModelSummaryFitsACompleteVersionOrDropsIt(t *testing.T) {
	m := testModel(150, 30)
	worker := m.data.Workers[0]
	worker.EffectiveModel = "gpt-6.3-astra"
	for _, tc := range []struct {
		width int
		want  string
	}{
		{5, "astra"},
		{8, "astra"},
		{9, "astra 6.3"},
		{18, "astra 6.3 · medium"},
	} {
		if got := workerModelSummary(worker, tc.width); got != tc.want {
			t.Errorf("%d cells: model summary = %q, want %q", tc.width, got, tc.want)
		}
	}
}
