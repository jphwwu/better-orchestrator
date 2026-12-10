package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestWorkerDetailNamesTheEnvFileAndPorts(t *testing.T) {
	m := headerTestModel(t, 150)
	m.data.Workers[0].EnvFile = "/Users/me/work/db.env"
	m.data.Workers[0].AllowLocalhost = []int{5432}

	detail := ansi.Strip(strings.Join(m.workerDetailLines(80), "\n"))
	for _, want := range []string{"Env file /Users/me/work/db.env", "no network but TCP to localhost on port 5432"} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail = %q, want %q", detail, want)
		}
	}
}
