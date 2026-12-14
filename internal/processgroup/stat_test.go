package processgroup

import "testing"

// The line has the layout of proc_pid_stat(5). The program's name can hold
// spaces and parentheses.
func TestStartTimeIsReadFromAStatLine(t *testing.T) {
	const rest = " S 1 4711 4711 0 -1 4194560 1200 0 3 0 12 4 0 0 20 0 11 0 98765 1234567 890 18446744073709551615 1 1 0 0\n"
	for _, name := range []string{"copilot", "a b", "x) S 1 2 (y", ")"} {
		if started, err := statStartTime("4711 (" + name + ")" + rest); err != nil || started != 98765 {
			t.Errorf("%s: start time = %d, %v", name, started, err)
		}
	}
	for _, line := range []string{"", "4711 (copilot", "4711 (copilot) S 1 4711", "4711 (copilot) S 1 4711 4711 0 -1 4194560 1200 0 3 0 12 4 0 0 20 0 11 0 x 5", "4711 (copilot) S 1 4711 4711 0 -1 4194560 1200 0 3 0 12 4 0 0 20 0 11 0 0 5"} {
		if started, err := statStartTime(line); err == nil {
			t.Errorf("%q: start time = %d, want an error", line, started)
		}
	}
}
