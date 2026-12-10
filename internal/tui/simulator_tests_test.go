package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestWorkerDetailNamesTheSimulatorTests(t *testing.T) {
	m := headerTestModel(t, 150)
	detail := ansi.Strip(strings.Join(m.workerDetailLines(80), "\n"))
	if strings.Contains(detail, "Simulator tests") {
		t.Fatalf("a worker without the option shows simulator tests: %q", detail)
	}

	m.data.Workers[0].SimulatorTests = true
	detail = ansi.Strip(strings.Join(m.workerDetailLines(80), "\n"))
	if !strings.Contains(detail, "Simulator tests listed in .better-orchestrator/simulator-tests") {
		t.Errorf("detail = %q", detail)
	}
}
