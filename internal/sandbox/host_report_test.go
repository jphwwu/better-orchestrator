package sandbox

import (
	"errors"
	"strings"
	"testing"
)

func TestHostReportKeepsStdoutAndLabelsStderr(t *testing.T) {
	report, code := HostReport(CommandRun{Stdout: "ok\n", Stderr: "warning\n"}, nil)

	if code != 0 {
		t.Errorf("exit code %d, want 0", code)
	}
	if !strings.HasPrefix(report, "ok\n[stderr]\nwarning\n") {
		t.Errorf("report does not keep stdout and label stderr:\n%s", report)
	}
	if !strings.Contains(report, "host sandbox") || !strings.Contains(report, "exit code 0") {
		t.Errorf("report does not say where the command ran and how it ended:\n%s", report)
	}
}

func TestHostReportSeparatesStderrFromAnUnfinishedLine(t *testing.T) {
	report, _ := HostReport(CommandRun{Stdout: "no newline", Stderr: "boom"}, nil)
	if !strings.HasPrefix(report, "no newline\n[stderr]\nboom\n") {
		t.Errorf("report:\n%s", report)
	}
}

func TestHostReportCarriesTheExitStatusDenialsAndTimeout(t *testing.T) {
	report, code := HostReport(CommandRun{ExitCode: 137, TimedOut: true, Denials: []Denial{{Process: "nc", Operation: "network-outbound", Target: "*:443"}},
		DenialsOmitted: 2}, nil)

	if code != 137 {
		t.Errorf("exit code %d, want 137", code)
	}
	for _, want := range []string{"exit code 137", "timeout", "nc: network-outbound *:443", "2 more"} {
		if !strings.Contains(report, want) {
			t.Errorf("report is missing %q:\n%s", want, report)
		}
	}
}

func TestHostReportTurnsARunnerErrorIntoAFailure(t *testing.T) {
	report, code := HostReport(CommandRun{}, errors.New("observe Seatbelt denials: timeout"))

	if code == 0 {
		t.Error("a runner error reported exit code 0")
	}
	if !strings.Contains(report, "observe Seatbelt denials: timeout") {
		t.Errorf("report does not carry the error:\n%s", report)
	}
}

func TestHostDeniedAsksOnlyAfterAFailureWithADenialOrARunnerError(t *testing.T) {
	denial := []Denial{{Process: "nc", Operation: "network-outbound", Target: "*:80"}}
	for _, test := range []struct {
		name string
		run  CommandRun
		err  error
		want bool
	}{
		{"failure with a denial", CommandRun{ExitCode: 1, Denials: denial}, nil, true},
		{"failure with omitted denials", CommandRun{ExitCode: 1, DenialsOmitted: 1}, nil, true},
		{"failure with an incomplete denial log", CommandRun{ExitCode: 1, DenialsIncomplete: true}, nil, true},
		{"runner error", CommandRun{}, errors.New("start"), true},
		{"success with an incidental denial", CommandRun{Denials: denial}, nil, false},
		{"failure without a reported denial", CommandRun{ExitCode: 1}, nil, false},
	} {
		if got := HostDenied(test.run, test.err); got != test.want {
			t.Errorf("%s: HostDenied = %v, want %v", test.name, got, test.want)
		}
	}
}

// SwiftPM sandboxes manifests and plugins with sandbox-exec, which macOS
// refuses inside another sandbox, the runtime's included. The report tells
// the model how to run SwiftPM here instead.
func TestHostReportExplainsANestedSandboxFailure(t *testing.T) {
	nested := CommandRun{ExitCode: 1, Stderr: "error: Invalid manifest\nsandbox-exec: sandbox_apply: Operation not permitted\n"}
	report, _ := HostReport(nested, nil)
	if !strings.Contains(report, "--disable-sandbox") {
		t.Errorf("report does not explain the nested sandbox failure:\n%s", report)
	}

	for _, run := range []CommandRun{{ExitCode: 1, Stderr: "error: Invalid manifest\n"}, {Stdout: nested.Stderr}} {
		if report, _ := HostReport(run, nil); strings.Contains(report, "--disable-sandbox") {
			t.Errorf("report explains a nested sandbox failure that did not happen:\n%s", report)
		}
	}
}
