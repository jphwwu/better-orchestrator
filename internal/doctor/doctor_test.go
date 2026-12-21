package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/signin"
)

type fixture struct {
	t    *testing.T
	home string
	env  Environment
	// binaries maps a program name to its path; a missing name is not installed.
	binaries map[string]string
	process  *Process
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(home, "bin", "better-orchestrator")
	writeFile(t, bin, "build-a", 0o755)

	f := &fixture{t: t, home: home, binaries: map[string]string{}}
	f.env = Environment{
		Executable: bin, Build: buildinfo.Build{Version: "test"}, Home: home, StateDir: filepath.Join(home, "state"), WorkDir: filepath.Join(home, "project"),
		Getenv: func(string) string { return "" },
		LookPath: func(name string) (string, error) {
			if path, ok := f.binaries[name]; ok {
				return path, nil
			}
			return "", errors.New("not found")
		},
		Run: func(_ context.Context, _ []string, name string, args ...string) (string, error) {
			switch strings.Join(args, " ") {
			case "--version":
				return "1.2.3\n", nil
			case "auth status --json":
				return `{"loggedIn": true}`, nil
			}
			return "", nil
		},
		Process: func(context.Context, int) (Process, error) {
			if f.process == nil {
				return Process{}, errors.New("no such process")
			}
			return *f.process, nil
		},
	}
	if err := os.MkdirAll(f.env.WorkDir, 0o755); err != nil {
		t.Fatal(err)
	}

	return f
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) claudeConfig(command string, args ...string) {
	f.t.Helper()
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = strconv.Quote(arg)
	}
	writeFile(f.t, filepath.Join(f.home, ".claude.json"), `{"mcpServers":{"better-orchestrator":{"type":"stdio","command":`+
		strconv.Quote(command)+`,"args":[`+strings.Join(quoted, ",")+`]}}}`, 0o600)
}

func (f *fixture) check(report Report, id string) Check {
	f.t.Helper()
	for _, check := range report.Checks {
		if check.ID == id {
			return check
		}
	}
	f.t.Fatalf("no check %q in %+v", id, report.Checks)

	return Check{}
}

func TestRegistrationPointingToAMissingPathFailsWithTheFix(t *testing.T) {
	f := newFixture(t)
	missing := filepath.Join(f.home, "go", "bin", "bin", "better-orchestrator")
	f.claudeConfig(missing, "mcp", "--shared")

	report := Run(context.Background(), f.env)
	check := f.check(report, "claude-code-mcp-user")

	if report.OK || check.Status != Fail {
		t.Fatalf("report.OK = %v, check = %+v, want a failure", report.OK, check)
	}
	if !strings.Contains(check.Summary, "does not exist") || !strings.Contains(check.Summary, missing) {
		t.Errorf("summary = %q, want the missing path named", check.Summary)
	}
	want := "claude mcp remove --scope user better-orchestrator && claude mcp add --scope user better-orchestrator -- " +
		f.env.Executable + " mcp --shared"
	if check.Fix != want {
		t.Errorf("fix = %q, want %q", check.Fix, want)
	}
}

func TestRegistrationOfThisBinaryPasses(t *testing.T) {
	f := newFixture(t)
	f.binaries["codex"] = "/usr/bin/codex"
	f.claudeConfig(f.env.Executable, "mcp", "--shared")

	report := Run(context.Background(), f.env)

	if check := f.check(report, "claude-code-mcp-user"); check.Status != OK {
		t.Errorf("claude registration = %+v, want ok", check)
	}
	if check := f.check(report, "codex-mcp"); check.Status != Note {
		t.Errorf("unregistered codex = %+v, want a note while Claude Code is registered", check)
	}
	if !report.OK {
		t.Errorf("report = %+v, want ok", report)
	}
}

func TestRegistrationWithoutSharedOrOfAnotherBinaryFails(t *testing.T) {
	f := newFixture(t)
	other := filepath.Join(f.home, "other", "better-orchestrator")
	writeFile(t, other, "build-b", 0o755)

	f.claudeConfig(f.env.Executable, "mcp")
	if check := f.check(Run(context.Background(), f.env), "claude-code-mcp-user"); check.Status != Fail || !strings.Contains(check.Summary, "--shared") {
		t.Errorf("registration without --shared = %+v", check)
	}

	f.claudeConfig(other, "mcp", "--shared")
	if check := f.check(Run(context.Background(), f.env), "claude-code-mcp-user"); check.Status != Fail || !strings.Contains(check.Summary, "another build") {
		t.Errorf("registration of another binary = %+v", check)
	}
}

func TestNoRegistrationAnywhereFailsAndNamesTheAddCommands(t *testing.T) {
	f := newFixture(t)

	report := Run(context.Background(), f.env)

	for id, prefix := range map[string]string{"claude-code-mcp": "claude mcp add --scope user", "codex-mcp": "codex mcp add"} {
		check := f.check(report, id)
		if check.Status != Fail || !strings.HasPrefix(check.Fix, prefix) {
			t.Errorf("%s = %+v, want a failure with %q", id, check, prefix)
		}
	}
}

func TestCodexAndProjectRegistrationsAreRead(t *testing.T) {
	f := newFixture(t)
	missing := filepath.Join(f.home, "gone")
	writeFile(t, filepath.Join(f.home, ".codex", "config.toml"), `model = "x"

[mcp_servers.better-orchestrator]
command = "`+f.env.Executable+`"
args = [
  "mcp",
  "--shared",
]

[mcp_servers.other]
command = "other"
`, 0o600)
	writeFile(t, filepath.Join(f.env.WorkDir, ".mcp.json"),
		`{"mcpServers":{"better-orchestrator":{"command":"`+missing+`","args":["mcp","--shared"]}}}`, 0o600)

	report := Run(context.Background(), f.env)

	var codex, project *Check
	for i, check := range report.Checks {
		switch {
		case check.ID == "codex-mcp-user":
			codex = &report.Checks[i]
		case strings.Contains(check.Summary, ".mcp.json"):
			project = &report.Checks[i]
		}
	}
	if codex == nil || codex.Status != OK {
		t.Errorf("codex = %+v, want ok", codex)
	}
	if project == nil || project.Status != Fail || project.ID != "claude-code-mcp-project" || !strings.Contains(project.Fix, "--scope project") {
		t.Errorf("project registration = %+v, want a failure with a project-scope fix", project)
	}
}

func TestServiceOnAnotherBuildFailsWithTheUpdateCommand(t *testing.T) {
	f := newFixture(t)
	other := filepath.Join(f.home, "old", "better-orchestrator")
	writeFile(t, other, "build-old", 0o755)
	writeFile(t, filepath.Join(f.env.StateDir, "service.pid"), "4242\n", 0o600)
	f.process = &Process{Executable: other, Args: other + " serve", Started: time.Now()}

	check := f.check(Run(context.Background(), f.env), "service")

	if check.Status != Fail || !strings.Contains(check.Summary, "another build") {
		t.Fatalf("service = %+v, want another build", check)
	}
	if check.Fix != "kill 4242" {
		t.Errorf("fix = %q, want a pasteable kill command", check.Fix)
	}
	if !strings.Contains(check.Summary, "no worker is busy") || strings.Contains(check.Summary+check.Fix, "update-service") {
		t.Errorf("summary = %q, want the busy-worker advice and no maintainer script", check.Summary)
	}
}

func TestServiceStartedBeforeTheBinaryChangedRunsAnOlderBuild(t *testing.T) {
	f := newFixture(t)
	writeFile(t, filepath.Join(f.env.StateDir, "service.pid"), "4242\n", 0o600)
	f.process = &Process{Executable: f.env.Executable, Args: f.env.Executable + " serve", Started: time.Now().Add(-time.Hour)}
	if err := os.Chtimes(f.env.Executable, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}

	check := f.check(Run(context.Background(), f.env), "service")
	if check.Status != Fail || !strings.Contains(check.Summary, "older build") {
		t.Errorf("service = %+v, want an older build", check)
	}
	if !strings.Contains(check.Summary, "doctor runs ") {
		t.Errorf("summary = %q, want the binary doctor runs named next to the service's", check.Summary)
	}
	if !strings.Contains(check.Summary, "Older MCP processes need one CLI command") || !strings.Contains(check.Summary, "better-orchestrator list") {
		t.Errorf("summary = %q, want the CLI startup advice for older MCP processes", check.Summary)
	}

	f.process.Started = time.Now().Add(time.Hour)
	if check := f.check(Run(context.Background(), f.env), "service"); check.Status != OK || !strings.Contains(check.Summary, "this build") {
		t.Errorf("service = %+v, want this build", check)
	}
}

func TestDoctorChecksMainOnceAndStaysQuietOffline(t *testing.T) {
	const command = "git ls-remote https://github.com/jphwwu/better-orchestrator.git refs/heads/main"
	for _, mode := range []string{"online", "unreachable", "offline flag", "current", "unknown build"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			f.env.Build = buildinfo.Build{Commit: "0123456789ab"}
			f.env.Offline = mode == "offline flag"
			if mode == "unknown build" {
				f.env.Build.Commit = ""
			}
			f.binaries["git"] = "git"
			probes := 0
			run := f.env.Run
			f.env.Run = func(ctx context.Context, env []string, name string, args ...string) (string, error) {
				if name != "git" {
					return run(ctx, env, name, args...)
				}
				probes++
				for _, setting := range []string{"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=true", "GIT_SSH_COMMAND=ssh -o BatchMode=yes"} {
					if !slices.Contains(env, setting) {
						t.Errorf("git environment %q lacks %q", env, setting)
					}
				}
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 5*time.Second {
					t.Errorf("git deadline = %v, want about four seconds", deadline)
				}
				if got := name + " " + strings.Join(args, " "); got != command {
					t.Errorf("remote check = %q, want %q", got, command)
				}
				switch mode {
				case "unreachable":
					return "", errors.New("could not resolve host")
				case "current":
					return "0123456789abcdef0123456789abcdef01234567\trefs/heads/main\n", nil
				default:
					return "abcdef0123456789abcdef0123456789abcdef01\trefs/heads/main\n", nil
				}
			}

			var output strings.Builder
			Run(t.Context(), f.env).Write(&output)
			got := output.String()
			if mode == "online" {
				if !strings.Contains(got, "main is at abcdef0123456789abcdef0123456789abcdef01, this build is 0123456789ab") ||
					strings.Contains(got, "newer build available") || !strings.Contains(got, command) {
					t.Errorf("doctor did not report both commits without inferring which is newer:\n%s", got)
				}
			} else if strings.Contains(got, "newer build available") || strings.Contains(got, command) {
				t.Errorf("doctor reported an available update in %s mode:\n%s", mode, got)
			}
			wantProbes := 1
			if mode == "offline flag" || mode == "unknown build" {
				wantProbes = 0
			}
			if probes != wantProbes {
				t.Errorf("remote probes = %d, want %d", probes, wantProbes)
			}
		})
	}
}

func TestServiceNotRunningIsFine(t *testing.T) {
	f := newFixture(t)

	if check := f.check(Run(context.Background(), f.env), "service"); check.Status != OK || !strings.Contains(check.Summary, "not running") {
		t.Errorf("no pid file = %+v", check)
	}

	writeFile(t, filepath.Join(f.env.StateDir, "service.pid"), "4242\n", 0o600)
	if check := f.check(Run(context.Background(), f.env), "service"); check.Status != OK || !strings.Contains(check.Summary, "stale") {
		t.Errorf("dead pid = %+v", check)
	}
}

func TestMissingOptionalRuntimeIsANoteNotAFailure(t *testing.T) {
	f := newFixture(t)
	f.binaries["claude"] = "/usr/bin/claude"
	f.claudeConfig(f.env.Executable, "mcp", "--shared")

	report := Run(context.Background(), f.env)

	if !report.OK {
		t.Errorf("report = %+v, want ok with Codex and OpenCode missing", report)
	}
	if check := f.check(report, "claude-code"); check.Status != OK || !strings.Contains(check.Summary, "1.2.3") {
		t.Errorf("claude = %+v", check)
	}
	for _, id := range []string{"codex", "opencode"} {
		if check := f.check(report, id); check.Status != Note || !strings.Contains(check.Summary, "not found") {
			t.Errorf("%s = %+v, want a note", id, check)
		}
	}
}

func TestNoInstalledRuntimeAndASignedOutRuntimeFail(t *testing.T) {
	f := newFixture(t)
	f.claudeConfig(f.env.Executable, "mcp", "--shared")

	report := Run(context.Background(), f.env)
	if report.OK || f.check(report, "runtimes").Status != Fail {
		t.Errorf("report = %+v, want a failure without any runtime", report)
	}

	f.binaries["claude"] = "/usr/bin/claude"
	f.env.Run = func(context.Context, []string, string, ...string) (string, error) {
		return `{"loggedIn": false}`, errors.New("exit 1")
	}
	report = Run(context.Background(), f.env)
	if check := f.check(report, "claude-code"); check.Status != Note || check.Fix != "claude auth login" {
		t.Errorf("signed-out claude = %+v, want a note with the login command", check)
	}
	if report.OK || f.check(report, "runtimes").Status != Fail {
		t.Errorf("report = %+v, want a failure when no installed runtime is signed in", report)
	}
}

func TestOneSignedInRuntimeIsEnough(t *testing.T) {
	f := newFixture(t)
	f.binaries["claude"] = "/usr/bin/claude"
	f.binaries["codex"] = "/usr/bin/codex"
	f.claudeConfig(f.env.Executable, "mcp", "--shared")
	f.env.Run = func(_ context.Context, _ []string, name string, args ...string) (string, error) {
		if strings.Join(args, " ") == "login status" {
			return "", nil
		}
		return `{"loggedIn": false}`, errors.New("exit 1")
	}

	report := Run(context.Background(), f.env)

	if !report.OK || f.check(report, "claude-code").Status != Note || f.check(report, "codex").Status != OK {
		t.Errorf("report = %+v, want ok with Claude Code signed out as a note", report)
	}
}

func TestProbeThatCannotRunNamesNoLoginFix(t *testing.T) {
	f := newFixture(t)
	f.binaries["codex"] = "/usr/bin/codex"
	f.env.Run = func(_ context.Context, _ []string, name string, args ...string) (string, error) {
		if strings.Join(args, " ") == "login status" {
			return "", &signin.NotRunError{Err: errors.New("codex timed out after 15s")}
		}
		return "1.2.3\n", nil
	}

	report := Run(context.Background(), f.env)
	check := f.check(report, "codex")
	summary := f.check(report, "runtimes")
	if report.OK || summary.Status != Fail || summary.Fix != "" || !strings.Contains(summary.Summary, "timed out") {
		t.Errorf("summary = %+v, want the failed probe with no login command", summary)
	}

	if check.Status != Note || check.Fix != "" || !strings.Contains(check.Summary, "sign-in check failed") {
		t.Errorf("check = %+v, want a note that the check failed, with no login fix", check)
	}
}

func TestDoctorNamesTheServicesPathEntriesWorkersDoNotGet(t *testing.T) {
	f := newFixture(t)
	first, second := filepath.Join(f.home, ".claude", "rm-guard", "one"), filepath.Join(f.home, ".claude", "two")
	f.env.Getenv = func(string) string { return "" }
	if err := os.MkdirAll(f.env.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(local.ServicePIDPath(f.env.StateDir), []byte("4711"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := first + ":/usr/bin:" + second
	f.env.Process = func(context.Context, int) (Process, error) {
		return Process{Args: "/bin/better-orchestrator serve", Path: path}, nil
	}

	check := f.check(Run(context.Background(), f.env), "service-path")
	if check.Status != Note || !strings.Contains(check.Summary, first) || !strings.Contains(check.Summary, second) {
		t.Fatalf("service-path = %+v", check)
	}
	path = "/usr/bin:/bin"
	for _, check := range Run(context.Background(), f.env).Checks {
		if check.ID == "service-path" {
			t.Errorf("a clean PATH is reported: %+v", check)
		}
	}
}

func TestPathVariableKeepsSpaces(t *testing.T) {
	for environment, want := range map[string]string{
		"/bin/bo serve HOME=/h PATH=/a:/Library/Application Support/x:/b SHELL=/bin/zsh": "/a:/Library/Application Support/x:/b",
		"/bin/bo serve MANPATH=/m PATH=/a":                                               "/a",
		"/bin/bo serve":                                                                  "",
	} {
		if got := pathVariable(environment); got != want {
			t.Errorf("pathVariable(%q) = %q, want %q", environment, got, want)
		}
	}
}

func TestRegistrationOfACopyOfThisBinaryPasses(t *testing.T) {
	f := newFixture(t)
	f.binaries["claude"] = "/usr/bin/claude"
	copyPath := filepath.Join(f.home, "copy", "better-orchestrator")
	writeFile(t, copyPath, "build-a", 0o755)
	f.claudeConfig(copyPath, "mcp", "--shared")

	if check := f.check(Run(context.Background(), f.env), "claude-code-mcp-user"); check.Status != OK {
		t.Errorf("registration of a copy = %+v, want ok", check)
	}
}

func TestServiceThatCannotBeComparedIsANote(t *testing.T) {
	f := newFixture(t)
	f.binaries["claude"] = "/usr/bin/claude"
	f.claudeConfig(f.env.Executable, "mcp", "--shared")
	writeFile(t, filepath.Join(f.env.StateDir, "service.pid"), "4242\n", 0o600)

	f.process = &Process{Executable: filepath.Join(f.home, "gone", "better-orchestrator"), Args: "x serve", Started: time.Now()}
	report := Run(context.Background(), f.env)
	if check := f.check(report, "service"); check.Status != Note || check.Fix != "" || !report.OK {
		t.Errorf("unreadable service binary = %+v, report ok = %v, want a note", check, report.OK)
	}

	f.process.Executable = ""
	report = Run(context.Background(), f.env)
	if check := f.check(report, "service"); check.Status != Note || !report.OK {
		t.Errorf("unknown service binary = %+v, report ok = %v, want a note", check, report.OK)
	}
}

func TestCodexConfigCommentsAndDisabledServer(t *testing.T) {
	f := newFixture(t)
	writeFile(t, filepath.Join(f.home, ".codex", "config.toml"), `[mcp_servers.better-orchestrator] # ours
command = "`+f.env.Executable+`" # the binary
args = ["mcp", "--shared"] # "stdio" mode
`, 0o600)

	if check := f.check(Run(context.Background(), f.env), "codex-mcp-user"); check.Status != OK {
		t.Errorf("commented config = %+v, want ok", check)
	}

	writeFile(t, filepath.Join(f.home, ".codex", "config.toml"), `[mcp_servers.better-orchestrator]
command = "nope"
args = ["mcp"]
enabled = false
`, 0o600)
	if check := f.check(Run(context.Background(), f.env), "codex-mcp-user"); check.Status != Note || !strings.Contains(check.Summary, "disabled") {
		t.Errorf("disabled server = %+v, want a note", check)
	}
}

func TestStripCommentKeepsHashInsideQuotes(t *testing.T) {
	if got := stripComment(`command = "a#b" # note`); got != `command = "a#b"` {
		t.Errorf("stripComment = %q", got)
	}
}

func TestDoctorWritesNothing(t *testing.T) {
	f := newFixture(t)
	f.binaries["claude"] = "/usr/bin/claude"
	f.claudeConfig(filepath.Join(f.home, "gone"), "mcp", "--shared")
	writeFile(t, filepath.Join(f.home, ".codex", "config.toml"), "[mcp_servers.better-orchestrator]\ncommand = \"nope\"\n", 0o600)
	writeFile(t, filepath.Join(f.env.StateDir, "service.pid"), "4242\n", 0o600)
	f.process = &Process{Executable: f.env.Executable, Args: "x serve", Started: time.Now().Add(-time.Hour)}

	before := snapshot(t, f.home)
	Run(context.Background(), f.env)
	after := snapshot(t, f.home)

	if len(before) != len(after) {
		t.Fatalf("files before %d, after %d", len(before), len(after))
	}
	for path, content := range before {
		if after[path] != content {
			t.Errorf("%s changed", path)
		}
	}
}

func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		content := ""
		if entry.Type().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			content = string(data)
		}
		files[path] = content + "|" + info.ModTime().String() + "|" + info.Mode().String()

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return files
}

func TestMissingCopilotCLIIsANoteWithTheFix(t *testing.T) {
	f := newFixture(t)
	f.binaries["claude"] = "/usr/bin/claude"
	f.claudeConfig(f.env.Executable, "mcp", "--shared")

	report := Run(context.Background(), f.env)
	if check := f.check(report, "copilot"); check.Status != Note || !strings.Contains(check.Summary, "not found") ||
		!strings.Contains(check.Fix, "install") || !report.OK {
		t.Errorf("missing CLI = %+v, report ok = %v; want a note that does not fail the report", check, report.OK)
	}

}

func TestReportWriteMarksEveryStatus(t *testing.T) {
	report := Report{Reconnect: "In Claude Code, reconnect this session (/mcp → Reconnect).", Checks: []Check{
		{Status: OK, Summary: "good"},
		{Status: Fail, Summary: "bad", Fix: "do it"},
		{Status: Note, Summary: "meh"},
	}}
	var out strings.Builder

	report.Write(&out)

	for _, want := range []string{"✓ good\n", "✗ bad\n    fix: do it\n", "· meh\n", "/mcp → Reconnect"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

func trackMCPProcesses(t *testing.T, f *fixture, count int) {
	t.Helper()
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", f.env.StateDir)
	for range count {
		stop, err := local.TrackMCPBuild()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
	}
}

func mcpChecks(report Report) []Check {
	var found []Check
	for _, check := range report.Checks {
		if strings.HasPrefix(check.ID, "mcp-build-") {
			found = append(found, check)
		}
	}

	return found
}

func TestMCPProcessesOfOneBuildShareOneLineMarkedCurrent(t *testing.T) {
	f := newFixture(t)
	f.env.Build = buildinfo.Current()
	trackMCPProcesses(t, f, 3)

	checks := mcpChecks(Run(context.Background(), f.env))

	if len(checks) != 1 {
		t.Fatalf("MCP checks = %+v, want one line for the one build", checks)
	}
	check := checks[0]
	if check.Status != Note || !strings.Contains(check.Summary, "3 MCP processes") || !strings.Contains(check.Summary, "current build") ||
		strings.Contains(check.Summary, "reconnect") {
		t.Errorf("check = %+v, want 3 processes of the current build and no reconnect advice", check)
	}
	if len(check.PIDs) != 3 {
		t.Errorf("pids = %v, want 3", check.PIDs)
	}
}

func TestMCPProcessesOfAnOlderBuildAskForReconnect(t *testing.T) {
	f := newFixture(t)
	trackMCPProcesses(t, f, 2)

	report := Run(context.Background(), f.env)
	checks := mcpChecks(report)

	if len(checks) != 1 {
		t.Fatalf("MCP checks = %+v, want one line", checks)
	}
	summary := checks[0].Summary
	if !strings.Contains(summary, "2 MCP processes") || !strings.Contains(summary, "another build") ||
		!strings.Contains(summary, "reconnect") || !strings.Contains(summary, "/mcp → Reconnect") {
		t.Errorf("summary = %q, want another build and the reconnect advice", summary)
	}
	if checks[0].Status != Note {
		t.Errorf("status = %s, an older MCP build must stay a note and not fail doctor", checks[0].Status)
	}
	if got, err := json.Marshal(checks[0]); err != nil || !strings.Contains(string(got), `"pids":[`) {
		t.Errorf("json = %s (%v), want the pids", got, err)
	}
}
