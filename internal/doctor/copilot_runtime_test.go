package doctor

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/copilotquota"
)

// copilotRuntimeFixture has a Copilot CLI at the path
// BETTER_ORCHESTRATOR_COPILOT names, which prints release on --version.
func copilotRuntimeFixture(t *testing.T, release string) (*fixture, *string) {
	f := newFixture(t)
	f.binaries["claude"] = "/usr/bin/claude"
	f.binaries["/opt/copilot-pinned"] = "/opt/copilot-pinned"
	f.claudeConfig(f.env.Executable, "mcp", "--shared")
	f.env.Getenv = func(name string) string {
		if name == copilotquota.BinaryEnv {
			return "/opt/copilot-pinned"
		}
		return ""
	}
	run := f.env.Run
	f.env.Run = func(ctx context.Context, env []string, name string, args ...string) (string, error) {
		if name == "/opt/copilot-pinned" && strings.Join(args, " ") == "--version" {
			return "GitHub Copilot CLI " + release + ".\n", nil
		}
		return run(ctx, env, name, args...)
	}
	asked := new(string)
	f.env.CopilotWorkerSignedIn = func(_ context.Context, binary string) error {
		*asked = binary
		return nil
	}
	return f, asked
}

func TestCopilotIsNoWorkerRuntimeOfDoctorWhileTheSwitchIsClosed(t *testing.T) {
	f, _ := copilotRuntimeFixture(t, copilot.Pin)
	report := Run(context.Background(), f.env)
	for _, check := range report.Checks {
		if check.ID == "runtimes" && strings.Contains(check.Summary, "Copilot") {
			t.Errorf("the runtime count names Copilot: %+v", check)
		}
	}
	if check := f.check(report, "copilot"); !strings.HasPrefix(check.Summary, "GitHub Copilot CLI: /opt/copilot-pinned") {
		t.Errorf("only the quota check names the CLI while the switch is closed: %+v", check)
	}
}

func TestDoctorReportsTheCopilotRuntimeAtTheConfiguredPath(t *testing.T) {
	copilot.EnableForTest(t)
	f, asked := copilotRuntimeFixture(t, copilot.Pin)

	report := Run(context.Background(), f.env)
	check := f.check(report, "copilot")
	if check.Status != OK || !strings.HasPrefix(check.Summary, "Copilot CLI: /opt/copilot-pinned") || *asked != "/opt/copilot-pinned" {
		t.Fatalf("copilot = %+v (asked %q)", check, *asked)
	}
	if !strings.Contains(check.Summary, "keychain dialog fails after the start limit of 30s") {
		t.Errorf("no keychain statement: %+v", check)
	}
	count := 0
	for _, candidate := range report.Checks {
		if candidate.ID == "copilot" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("%d checks with the ID copilot, want one", count)
	}
}

func TestDoctorReportsACopilotThatIsNotSignedInAsANoteWithTheLogin(t *testing.T) {
	copilot.EnableForTest(t)
	f, _ := copilotRuntimeFixture(t, copilot.Pin)
	f.env.CopilotWorkerSignedIn = func(context.Context, string) error { return copilotquota.ErrNotSignedIn }

	report := Run(context.Background(), f.env)
	if check := f.check(report, "copilot"); check.Status != Note || check.Fix != "copilot login" || !report.OK {
		t.Fatalf("copilot = %+v, report ok %v", check, report.OK)
	}
}

func TestDoctorReportsACopilotReleaseOtherThanThePinNamingBoth(t *testing.T) {
	copilot.EnableForTest(t)
	for _, release := range []string{"1.0.122-1", "1.0.125-0"} {
		f, _ := copilotRuntimeFixture(t, release)
		check := f.check(Run(context.Background(), f.env), "copilot")
		if check.Status != Note || !strings.Contains(check.Summary, release) || !strings.Contains(check.Summary, copilot.Pin) {
			t.Errorf("copilot %s = %+v", release, check)
		}
	}

	f, _ := copilotRuntimeFixture(t, copilot.Pin)
	f.env.CopilotWorkerSignedIn = func(context.Context, string) error { return errors.New("probe broke") }
	if check := f.check(Run(context.Background(), f.env), "copilot"); check.Fix != "" {
		t.Errorf("a failed probe names a login: %+v", check)
	}
}
