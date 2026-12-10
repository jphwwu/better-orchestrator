package sandbox

import (
	"fmt"
	"strconv"
	"strings"
)

// HostReport is what the model receives for a command Better Orchestrator
// ran in the host sandbox, and the exit status to give it: stdout as it
// came, stderr after a "[stderr]" line (runtimes merge both streams into
// one tool result), and a last line saying where the command ran and how
// it ended, with the denials Seatbelt reported. A runner error becomes a
// failure with the error in the report.
func HostReport(run CommandRun, err error) (string, int) {
	return hostReport(run, err, "its host sandbox", "no iOS Simulator")
}

// SimulatorTestReport is HostReport for a simulator test the service ran
// (RunSimulatorTest).
func SimulatorTestReport(run CommandRun, err error) (string, int) {
	return hostReport(run, err, "its host sandbox for simulator tests", "the iOS Simulator")
}

func hostReport(run CommandRun, err error, place, simulator string) (string, int) {
	var report strings.Builder
	report.WriteString(run.Stdout)
	if run.Stderr != "" {
		if run.Stdout != "" && !strings.HasSuffix(run.Stdout, "\n") {
			report.WriteString("\n")
		}
		report.WriteString("[stderr]\n" + run.Stderr)
	}
	if report.Len() > 0 && !strings.HasSuffix(report.String(), "\n") {
		report.WriteString("\n")
	}

	code := ExitStatus(run.ExitCode)
	if err != nil && code == 0 {
		code = 1
	}
	fmt.Fprintf(&report, "[Better Orchestrator ran this command in %s: %s, %s, "+
		"reads limited to the worktree, the shared Git directory, system and toolchain files and the Go and SwiftPM caches; "+
		"exit code %d.", place, NetworkDescription(run.LocalhostPorts), simulator, code)
	if run.TimedOut {
		report.WriteString(" It ended the command at the host sandbox's timeout.")
	}
	if err != nil {
		fmt.Fprintf(&report, " It could not complete the run: %v.", err)
	}
	if code != 0 && strings.Contains(run.Stderr, nestedSandboxFailure) {
		report.WriteString(" A program could not apply its own sandbox, which macOS does not allow inside the host sandbox " +
			"nor inside the runtime's: run SwiftPM (swift build, swift test, swift run) with --disable-sandbox, " +
			"the host sandbox still confines it.")
	}
	if denials := run.DenialLines(); len(denials) > 0 {
		report.WriteString(" Seatbelt denied: " + strings.Join(denials, "; ") + ".")
	}
	report.WriteString("]\n")
	return report.String(), code
}

// NetworkDescription says what network a host sandbox run has: none, or TCP
// to localhost on the worker's ports.
func NetworkDescription(ports []int) string {
	if len(ports) == 0 {
		return "no network"
	}
	names := make([]string, 0, len(ports))
	for _, port := range ports {
		names = append(names, strconv.Itoa(port))
	}
	word := "port"
	if len(ports) > 1 {
		word = "ports"
	}
	return "no network but TCP to localhost on " + word + " " + strings.Join(names, ", ")
}

// ExitStatus is the status a shell can exit with for code: 0 to 255.
func ExitStatus(code int) int {
	return min(max(code, 0), 255)
}

// DenialLines are the denials Seatbelt reported for the run, one line each,
// and a last line with the number of those it omitted.
func (run CommandRun) DenialLines() []string {
	var lines []string
	for _, denial := range run.Denials {
		lines = append(lines, denial.String())
	}
	if run.DenialsOmitted > 0 {
		lines = append(lines, fmt.Sprintf("and %d more", run.DenialsOmitted))
	}
	return lines
}

// nestedSandboxFailure is what sandbox-exec prints when a program tries to
// sandbox itself inside another sandbox, as SwiftPM does for manifests and
// plugins. Every runtime profile restricts something, so running the command
// again in the runtime's own sandbox would fail the same way.
const nestedSandboxFailure = "sandbox-exec: sandbox_apply: Operation not permitted"

// HostDenied reports whether a run in the host sandbox needs the user's
// decision before the runtime may run the command again in its own
// profile: it failed and Seatbelt reported a denial, or the runner could
// not complete it. A successful run keeps its result, whatever Seatbelt
// denied on the way. Seatbelt does not report every denial, so a failure
// without one is delivered as it is.
func HostDenied(run CommandRun, err error) bool {
	if err != nil {
		// The runtime's own sandbox gets no env file, so running the
		// command there instead would not help.
		return !IsEnvFileError(err)
	}
	return run.ExitCode != 0 && (len(run.Denials) > 0 || run.DenialsOmitted > 0 || run.DenialsIncomplete)
}
