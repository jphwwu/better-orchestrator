package signin

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/copilotquota"
)

// fakeRuntimes answers the sign-in commands of the runtimes from canned output;
// it never runs a real program.
type fakeRuntimes struct {
	installed map[string]bool
	// outputs maps a runtime program and its arguments to the answer.
	outputs map[string]fakeAnswer
	calls   int
}

type fakeAnswer struct {
	output string
	err    error
}

func (f *fakeRuntimes) environment() Environment {
	return Environment{
		Getenv: func(string) string { return "" },
		LookPath: func(name string) (string, error) {
			if f.installed[name] {
				return "/fake/bin/" + name, nil
			}

			return "", errors.New("not found")
		},
		Run: func(_ context.Context, _ []string, name string, args ...string) (string, error) {
			f.calls++
			answer := f.outputs[strings.TrimPrefix(name, "/fake/bin/")+" "+strings.Join(args, " ")]

			return answer.output, answer.err
		},
		// Stands in for OpenCode's own coverage rule: only these providers
		// are available.
		OpenCodeProvider: func(_ context.Context, _, provider string) error {
			f.calls++
			if provider == "github-copilot" {
				return nil
			}

			return errors.New("OpenCode provider `" + provider + "` is not connected; run opencode auth login " + provider)
		},
	}
}

func signedInRuntimes() *fakeRuntimes {
	return &fakeRuntimes{
		installed: map[string]bool{"codex": true, "claude": true, "opencode": true},
		outputs: map[string]fakeAnswer{
			"codex login status":        {output: "Logged in"},
			"claude auth status --json": {output: `{"loggedIn": true}`},
			"opencode auth list --format json": {output: `[
				{"id":"github-copilot","connections":[{"type":"credential","id":"cred"}]},
				{"id":"openai","connections":[]}]`},
		},
	}
}

func TestCheckPassesWhenSignedIn(t *testing.T) {
	env := signedInRuntimes().environment()
	for _, target := range []struct{ runtime, provider string }{
		{"codex", ""}, {"claude-code", ""}, {"opencode", ""}, {"opencode", "github-copilot"},
	} {
		runtime, _ := Lookup(target.runtime)
		if err := runtime.Check(t.Context(), env, target.provider); err != nil {
			t.Errorf("%s %q: %v", target.runtime, target.provider, err)
		}
	}
}

func TestCheckRefusesWhenSignedOutWithTheDoctorsFix(t *testing.T) {
	fake := signedInRuntimes()
	fake.outputs["codex login status"] = fakeAnswer{output: "Not logged in", err: errors.New("exit status 1")}
	fake.outputs["claude auth status --json"] = fakeAnswer{output: `{"loggedIn": false}`, err: errors.New("exit status 1")}
	fake.outputs["opencode auth list --format json"] = fakeAnswer{output: `[]`}
	env := fake.environment()

	for _, test := range []struct{ runtime, provider, wantDetail, wantFix string }{
		{"codex", "", "not signed in", "codex login"}, {"claude-code", "", "not signed in", "claude auth login"},
		{"opencode", "openai", "not connected", "opencode auth login"},
	} {
		runtime, _ := Lookup(test.runtime)
		err := runtime.Check(t.Context(), env, test.provider)
		if err == nil || !strings.Contains(err.Error(), test.wantDetail) || !strings.Contains(err.Error(), test.wantFix) {
			t.Errorf("%s: got %v, want the detail %q and the fix %q", test.runtime, err, test.wantDetail, test.wantFix)
		}
		var unknown interface{ SignInUnknown() bool }
		if errors.As(err, &unknown) {
			t.Errorf("%s: a signed-out answer is reported as unknown", test.runtime)
		}
	}
}

func TestCheckAsksOpenCodeAboutTheChosenProvider(t *testing.T) {
	env := signedInRuntimes().environment()
	runtime, _ := Lookup("opencode")

	for _, provider := range []string{"openai", "anthropic"} {
		err := runtime.Check(t.Context(), env, provider)
		if err == nil || !strings.Contains(err.Error(), provider) || !strings.Contains(err.Error(), "opencode auth login") {
			t.Errorf("provider %s: got %v, want a refusal naming it and the fix", provider, err)
		}
	}
}

func TestCheckSaysWhenTheProbeCannotRunInsteadOfNotSignedIn(t *testing.T) {
	fake := signedInRuntimes()
	fake.outputs["codex login status"] = fakeAnswer{err: &NotRunError{errors.New("codex timed out after 15s")}}
	fake.installed["claude"] = false
	env := fake.environment()

	codex, _ := Lookup("codex")
	err := codex.Check(t.Context(), env, "")
	if err == nil || !strings.Contains(err.Error(), "timed out") || strings.Contains(err.Error(), "not signed in") {
		t.Errorf("timeout: got %v, want its own message", err)
	}
	// A probe that could not run knows nothing, which callers tell from a
	// signed-out answer without importing this package.
	var unknown interface{ SignInUnknown() bool }
	if !errors.As(err, &unknown) || !unknown.SignInUnknown() {
		t.Errorf("timeout: %T does not say that the sign-in is unknown", err)
	}

	claude, _ := Lookup("claude-code")
	err = claude.Check(t.Context(), env, "")
	if err == nil || !strings.Contains(err.Error(), "not installed") || strings.Contains(err.Error(), "not signed in") {
		t.Errorf("missing binary: got %v, want its own message", err)
	}
	var missing interface{ RuntimeMissing() bool }
	if !errors.As(err, &missing) || !missing.RuntimeMissing() {
		t.Errorf("missing binary: %T does not say that the program is missing", err)
	}
}

func TestVersionRunsTheProgramWithVersionAndNothingElse(t *testing.T) {
	fake := signedInRuntimes()
	fake.outputs["opencode --version"] = fakeAnswer{output: "2.5.1\n"}
	fake.outputs["claude --version"] = fakeAnswer{output: "Not logged in", err: errors.New("exit status 1")}
	fake.installed["codex"] = false
	env := fake.environment()

	opencode, _ := Lookup("opencode")
	if version, err := opencode.Version(t.Context(), env, ""); err != nil || version != "2.5.1" {
		t.Errorf("opencode version = %q, %v", version, err)
	}
	claude, _ := Lookup("claude-code")
	if _, err := claude.Version(t.Context(), env, ""); err == nil {
		t.Error("a failing --version was taken for a version")
	}
	codex, _ := Lookup("codex")
	if _, err := codex.Version(t.Context(), env, ""); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Errorf("a missing program: %v", err)
	}
	if calls := fake.calls; calls != 2 {
		t.Errorf("%d programs ran for three versions, want 2 (none for the missing one)", calls)
	}
}

func TestRunCommandTellsAnExitFromAProgramThatCannotRun(t *testing.T) {
	_, err := RunCommand(t.Context(), nil, "/nonexistent/program")
	var notRun *NotRunError
	if !errors.As(err, &notRun) {
		t.Fatalf("a missing program is %v, want a NotRunError", err)
	}

	_, err = RunCommand(t.Context(), nil, "false")
	if err == nil || errors.As(err, &notRun) {
		t.Fatalf("a program that exits with an error is %v, want a plain error", err)
	}
}

func TestCheckerCachesSuccessBrieflyAndNeverFailure(t *testing.T) {
	fake := signedInRuntimes()
	now := time.Now()
	checker := newChecker(fake.environment(), func() time.Time { return now })

	for range 3 {
		if err := checker.Check(t.Context(), "codex", ""); err != nil {
			t.Fatal(err)
		}
	}
	if fake.calls != 1 {
		t.Fatalf("three checks ran the probe %d times, want once", fake.calls)
	}

	now = now.Add(CacheTTL + time.Second)
	if err := checker.Check(t.Context(), "codex", ""); err != nil || fake.calls != 2 {
		t.Fatalf("after the cache expired: err %v, %d probes, want one more", err, fake.calls)
	}

	// A provider is its own entry.
	if err := checker.Check(t.Context(), "opencode", "github-copilot"); err != nil {
		t.Fatal(err)
	}
	if err := checker.Check(t.Context(), "opencode", "openai"); err == nil {
		t.Fatal("the openai provider is not connected but passed on the copilot entry")
	}

	// The sign-in expires: the probe runs again once the entry is old, and a
	// failure leaves nothing behind that lets the next check pass.
	fake.outputs["codex login status"] = fakeAnswer{output: "Not logged in", err: errors.New("exit status 1")}
	now = now.Add(CacheTTL + time.Second)
	for range 2 {
		before := fake.calls
		if err := checker.Check(t.Context(), "codex", ""); err == nil || fake.calls != before+1 {
			t.Fatalf("a signed-out check returned %v after %d probes, want a refusal from a fresh probe", err, fake.calls-before)
		}
	}

	fake.outputs["codex login status"] = fakeAnswer{output: "Logged in"}
	if err := checker.Check(t.Context(), "codex", ""); err != nil {
		t.Fatalf("signing in again did not take effect: %v", err)
	}
}

func TestCheckerLetsAnUnknownRuntimePass(t *testing.T) {
	checker := newChecker(signedInRuntimes().environment(), time.Now)
	if err := checker.Check(t.Context(), "nonsense", ""); err != nil {
		t.Fatal(err)
	}
}

func TestCheckAllowsOpenCodeWithoutAModelEvenWithNothingConnected(t *testing.T) {
	fake := signedInRuntimes()
	fake.outputs["opencode auth list --format json"] = fakeAnswer{output: `[]`}
	runtime, _ := Lookup("opencode")

	if err := runtime.Check(t.Context(), fake.environment(), ""); err != nil {
		t.Fatalf("a start without a model was refused: %v", err)
	}
}

func TestRunCommandSaysCanceledForACanceledCaller(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := RunCommand(ctx, nil, "sleep", "5")

	var notRun *NotRunError
	if !errors.As(err, &notRun) || !strings.Contains(err.Error(), "canceled") || strings.Contains(err.Error(), "timed out") {
		t.Fatalf("a canceled run is %v, want a canceled NotRunError", err)
	}
}

// slowEnvironment holds the probes of one program until released.
func slowEnvironment(slow string, release <-chan struct{}) Environment {
	return Environment{
		Getenv:   func(string) string { return "" },
		LookPath: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(ctx context.Context, _ []string, name string, _ ...string) (string, error) {
			if strings.HasSuffix(name, "/"+slow) {
				select {
				case <-release:
				case <-ctx.Done():
				}
			}

			return `{"loggedIn": true}`, nil
		},
	}
}

func TestCheckerDoesNotLetASlowProbeDelayAnotherRuntime(t *testing.T) {
	release := make(chan struct{})
	checker := newChecker(slowEnvironment("codex", release), time.Now)
	stuck := make(chan error, 1)
	go func() { stuck <- checker.Check(context.Background(), "codex", "") }()
	time.Sleep(50 * time.Millisecond)

	done := make(chan error, 1)
	go func() { done <- checker.Check(context.Background(), "claude-code", "") }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a start of Claude Code waited for the stuck Codex probe")
	}
	close(release)
	<-stuck
}

func TestCheckerReturnsPromptlyForACanceledCallerAndKeepsTheProbe(t *testing.T) {
	release := make(chan struct{})
	checker := newChecker(slowEnvironment("codex", release), time.Now)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- checker.Check(ctx, "codex", "") }()
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("a canceled caller got %v, want its cancellation", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a canceled caller kept waiting for the probe")
	}

	// The probe goes on for the next caller, which gets its answer.
	close(release)
	if err := checker.Check(context.Background(), "codex", ""); err != nil {
		t.Fatal(err)
	}
}

func TestCheckRefusesAnUnprovenSignOutWithoutALoginFix(t *testing.T) {
	for _, test := range []struct{ runtime, command, output, login string }{
		{"claude-code", "claude auth status --json", `{"error":"broken"}`, "claude auth login"},
		{"codex", "codex login status", "configuration invalid", "codex login"},
	} {
		fake := signedInRuntimes()
		fake.outputs[test.command] = fakeAnswer{output: test.output, err: errors.New("exit status 1")}
		runtime, _ := Lookup(test.runtime)
		err := runtime.Check(t.Context(), fake.environment(), "")
		var unknown *CouldNotCheckError
		if !errors.As(err, &unknown) || strings.Contains(err.Error(), test.login) {
			t.Errorf("%s check = %v, want an unknown sign-in with no login fix", test.runtime, err)
		}
	}
}

func TestCheckReadsTheCopilotPinBeforeItsStoredLogin(t *testing.T) {
	runtime, _ := Lookup("copilot")
	for _, test := range []struct {
		version, want string
		signIn        error
		probed        bool
	}{
		{version: "0.1.2", want: "built for Copilot CLI"},
		{version: "unknown", want: "could not read the Copilot CLI release"},
		{version: copilot.Pin, signIn: copilotquota.ErrNotSignedIn, want: "copilot login", probed: true},
		{version: copilot.Pin, probed: true},
	} {
		fake := &fakeRuntimes{installed: map[string]bool{"copilot": true},
			outputs: map[string]fakeAnswer{"copilot --version": {output: test.version}}}
		env := fake.environment()
		logins := 0
		env.CopilotSignedIn = func(context.Context, string) error {
			logins++
			return test.signIn
		}
		err := runtime.Check(t.Context(), env, "")
		if fake.calls != 1 || (logins == 1) != test.probed || logins > 1 {
			t.Errorf("release %q: version reads %d, sign-in probes %d", test.version, fake.calls, logins)
		}
		if (test.want == "" && err != nil) || (test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want))) {
			t.Errorf("release %q: got %v, want %q", test.version, err, test.want)
		}
	}
}
