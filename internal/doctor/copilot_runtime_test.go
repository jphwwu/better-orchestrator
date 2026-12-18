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

func TestDoctorReportsTheCopilotRuntimeAtTheConfiguredPath(t *testing.T) {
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
	f, _ := copilotRuntimeFixture(t, copilot.Pin)
	f.env.CopilotWorkerSignedIn = func(context.Context, string) error { return copilotquota.ErrNotSignedIn }

	report := Run(context.Background(), f.env)
	if check := f.check(report, "copilot"); check.Status != Note || check.Fix != "copilot login" || !report.OK {
		t.Fatalf("copilot = %+v, report ok %v", check, report.OK)
	}
}

func TestDoctorReportsACopilotReleaseOtherThanThePinNamingBoth(t *testing.T) {
	// An installed Copilot CLI that no worker can start with is a failure,
	// not a hint, and the fix names the command that updates it.
	for _, release := range []string{"1.0.122-1", "1.0.125-0", "1.0.124"} {
		f, _ := copilotRuntimeFixture(t, release)
		check := f.check(Run(context.Background(), f.env), "copilot")
		if check.Status != Fail || !strings.Contains(check.Summary, release) || !strings.Contains(check.Summary, copilot.Pin) ||
			!strings.Contains(check.Fix, "brew upgrade --cask copilot-cli") || strings.Contains(check.Summary, check.Fix) {
			t.Errorf("copilot %s = %+v", release, check)
		}
	}
	// A later minor line is not fixed by an update of Copilot.
	f, _ := copilotRuntimeFixture(t, "1.1.0")
	if check := f.check(Run(context.Background(), f.env), "copilot"); check.Status != Fail || strings.Contains(check.Fix, "brew upgrade") {
		t.Errorf("copilot 1.1.0 = %+v", check)
	}

	f, _ = copilotRuntimeFixture(t, copilot.Pin)
	f.env.CopilotWorkerSignedIn = func(context.Context, string) error { return errors.New("probe broke") }
	if check := f.check(Run(context.Background(), f.env), "copilot"); check.Fix != "" {
		t.Errorf("a failed probe names a login: %+v", check)
	}
}

func TestDoctorDistinguishesBlockedCopilotFromAConfirmedSignOut(t *testing.T) {
	for _, test := range []struct {
		name, version, reason string
		versionErr, loginErr  error
		wantLogin             bool
	}{
		{name: "unreadable", versionErr: errors.New("exit status 1"), reason: "could not read the Copilot CLI release"},
		{name: "wrong pin", version: "GitHub Copilot CLI 1.0.122-1", reason: "built for Copilot CLI " + copilot.Pin},
		{name: "older patch", version: "GitHub Copilot CLI 1.0.124", reason: "built for Copilot CLI " + copilot.Pin},
		{name: "failed probe", version: copilot.Pin, loginErr: errors.New("account probe failed"), reason: "account probe failed", wantLogin: true},
		{name: "signed out", version: copilot.Pin, loginErr: copilotquota.ErrNotSignedIn, reason: copilotquota.ErrNotSignedIn.Error(), wantLogin: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, _ := copilotRuntimeFixture(t, test.version)
			delete(f.binaries, "claude")
			versions, logins := 0, 0
			f.env.Run = func(context.Context, []string, string, ...string) (string, error) {
				versions++
				return test.version, test.versionErr
			}
			f.env.CopilotWorkerSignedIn = func(context.Context, string) error {
				logins++
				return test.loginErr
			}
			report := Run(t.Context(), f.env)
			summary := f.check(report, "runtimes")
			if versions != 1 || (logins == 1) != test.wantLogin || logins > 1 {
				t.Errorf("probes: %d versions, %d logins", versions, logins)
			}
			wantFix := ""
			if errors.Is(test.loginErr, copilotquota.ErrNotSignedIn) {
				wantFix = "copilot login"
			}
			if report.OK || summary.Status != Fail || summary.Fix != wantFix || !strings.Contains(summary.Summary, test.reason) {
				t.Errorf("summary = %+v, want reason %q and fix %q", summary, test.reason, wantFix)
			}
		})
	}
}

func TestDoctorSummaryOffersLoginOnlyForTheRuntimeThatAnsweredSignedOut(t *testing.T) {
	f, asked := copilotRuntimeFixture(t, "")
	f.env.Run = func(_ context.Context, _ []string, name string, args ...string) (string, error) {
		if name == "/usr/bin/claude" && strings.Join(args, " ") == "auth status --json" {
			return `{"loggedIn": false}`, errors.New("exit status 1")
		}
		return "", errors.New("exit status 1")
	}
	report := Run(t.Context(), f.env)
	summary := f.check(report, "runtimes")
	if report.OK || summary.Fix != "claude auth login" ||
		!strings.Contains(summary.Summary, "Claude Code: not signed in") ||
		!strings.Contains(summary.Summary, "could not read the Copilot CLI release") || *asked != "" {
		t.Fatalf("summary = %+v, Copilot sign-in probed at %q", summary, *asked)
	}
}
