package copilot

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestProjectOnlyFileAccessAndRetargetedLinks(t *testing.T) {
	for _, role := range []worker.Role{worker.ReadOnly, worker.Writing} {
		t.Run(string(role), func(t *testing.T) {
			w := newWriter(t, copilottest.ReadMarkers)
			d := w.descriptor()
			if role == worker.ReadOnly {
				w.checkout = w.repository
				d = w.fixture.descriptor("gpt-6.2-sol")
			}
			allowed, foreign, outside := canonical(t, t.TempDir()), filepath.Join(w.state(), "worktrees", "other", "other"), canonical(t, t.TempDir())
			git(t, w.repository, "worktree", "add", "-q", "--detach", foreign)
			w.write(t, filepath.Join(foreign, "marker"), "foreign-marker")
			w.write(t, filepath.Join(outside, "marker"), "outside-marker")
			w.write(t, filepath.Join(allowed, "marker"), "allowed-marker")
			link := filepath.Join(allowed, "link")
			if err := os.Symlink(filepath.Join(allowed, "marker"), link); err != nil {
				t.Fatal(err)
			}
			d.ProjectOnly = true
			d.ReadPaths = []string{allowed}
			d.ReadDirectories = []string{allowed}
			checkoutLink := filepath.Join(w.checkout, "checkout-link")
			if err := os.Symlink(filepath.Join(foreign, "marker"), checkoutLink); err != nil {
				t.Fatal(err)
			}
			if unsafe, _, err := w.fixture.open(d, ""); err == nil || !strings.Contains(err.Error(), "project_only") {
				if unsafe != nil {
					unsafe.Close()
				}
				t.Fatalf("accepted foreign checkout link before open: %v", err)
			}
			if err := os.Remove(checkoutLink); err != nil {
				t.Fatal(err)
			}
			session := w.open(t, d)
			if !session.readablePaths(link) || session.policy.writable(allowed+"/marker") {
				t.Fatal("extra directory must be readable only")
			}
			var first observed
			if _, reply, err := (Backend{}).Run(session, first.request(w.fixture, d, copilottest.ReadTask+link, t.Context())); err != nil || !strings.Contains(reply, "allowed-marker") {
				t.Fatalf("allowed marker missing: %q, %v", reply, err)
			}
			if role == worker.Writing {
				checkProjectShell(t, w, session, d, link, foreign, outside)
			}
			d.ResumeSessionID = session.ID()
			session.Close()
			session = w.open(t, d)
			if !session.resumed || session.ID() != d.ResumeSessionID {
				t.Fatal("strict session/load fell back to a new session")
			}
			if role == worker.Writing {
				checkProjectShell(t, w, session, d, link, foreign, outside)
			}
			if err := os.Symlink(link, checkoutLink); err != nil {
				t.Fatal(err)
			}
			var restored observed
			if _, reply, err := (Backend{}).Run(session, restored.request(w.fixture, d, copilottest.ReadTask+checkoutLink, t.Context())); err != nil || !strings.Contains(reply, "allowed-marker") {
				t.Fatalf("allowed checkout link after load: %q, %v", reply, err)
			}
			for _, path := range []string{checkoutLink, link} {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(foreign, "marker"), path); err != nil {
					t.Fatal(err)
				}
				if session.readablePaths(path) {
					t.Fatalf("permission table accepted link %q", path)
				}
				before := len(w.prompts())
				var seen observed
				_, reply, err := (Backend{}).Run(session, seen.request(w.fixture, d, copilottest.ReadTask+path, t.Context()))
				if err == nil || !strings.Contains(err.Error(), "project_only") || reply != "" || len(w.prompts()) != before {
					t.Fatalf("trusted link reached the runtime: %q, %v", reply, err)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			for i, path := range []string{foreign + "/marker", outside + "/marker"} {
				// A failed writer ends its process.
				if i > 0 && role == worker.Writing {
					session = w.open(t, d)
				}
				var seen observed
				_, reply, err := (Backend{}).Run(session, seen.request(w.fixture, d, copilottest.ReadTask+path, t.Context()))
				refusal := "refused access to " + quote(path)
				if !strings.Contains(reply, refusal) || strings.Contains(reply, "foreign-marker") || strings.Contains(reply, "outside-marker") {
					t.Fatalf("read %q: %q, %v", path, reply, err)
				}
				if role == worker.Writing {
					want := "the Copilot CLI ended the turn after Better Orchestrator " + refusal + ": " + outsideRefusal
					if err == nil || err.Error() != want {
						t.Fatalf("writer: got %v, want %q", err, want)
					}
				} else if err != nil || !strings.Contains(reply, readOnlyRefusal) {
					t.Fatalf("reader: got %q, %v", reply, err)
				}
			}
		})
	}
}

// The fake asks only for the command. The kernel must deny
// foreign reads even through a checkout link created within the command.
func checkProjectShell(t *testing.T, w *writerFixture, session *Session, d worker.Descriptor, link, foreign, outside string) {
	t.Helper()
	want := "initial"
	if session.resumed {
		want = "restored"
	}
	probe := fmt.Sprintf(`set -e
export LC_ALL=C
test "$(/bin/cat a.txt)" = one
test "$(/bin/cat %q)" = allowed-marker
/bin/ln -s %q checkout-link
for path in %q %q checkout-link; do
    if /bin/cat "$path"; then exit 1; fi
done
/bin/rm checkout-link
printf 'all:\n\t@echo %s > result\n' > Makefile
/usr/bin/make`, link, foreign+"/marker", foreign+"/marker", outside+"/marker", want)
	task := copilottest.Steps(copilottest.Step{Run: probe, Sandboxed: true}, copilottest.Step{Git: "git add result"})
	var seen observed
	if _, _, err := (Backend{}).Run(session, seen.request(w.fixture, d, task, t.Context())); err != nil {
		t.Fatal(err)
	}
	step := seen.final()["step-1"]
	if step.Output == nil {
		t.Fatalf("no output from the sandboxed reads: %+v", step)
	}
	if step.ExitCode == nil || *step.ExitCode != 0 ||
		strings.Contains(*step.Output, "foreign-marker") || strings.Contains(*step.Output, "outside-marker") {
		t.Fatalf("sandboxed reads and build: %+v, %q", step, *step.Output)
	}
	for _, path := range []string{foreign + "/marker", outside + "/marker", "checkout-link"} {
		if !strings.Contains(*step.Output, path+": Operation not permitted") {
			t.Fatalf("missing kernel denial for %q: %q", path, *step.Output)
		}
	}
	if got := w.git(t, "show", ":result"); got != want {
		t.Fatalf("broker staged %q, want %q", got, want)
	}
}

func TestProjectOnlyNPMTestWithUnreadableUserConfig(t *testing.T) {
	w := newWriter(t, copilottest.ReadMarkers)
	// Only system installations are open. Never grant a user toolchain
	// to make the fixture pass.
	t.Setenv("PATH", "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin")
	for _, tool := range []string{"node", "npm"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no system %s for the offline build", tool)
		}
	}
	w.write(t, filepath.Join(os.Getenv("HOME"), ".npmrc"), "script-shell=/missing-shell\n")
	w.write(t, filepath.Join(w.checkout, "package.json"), `{"name":"fixture","version":"1.0.0","scripts":{"test":"echo built > npm-result"}}`)
	d := w.descriptor()
	d.ProjectOnly = true
	session := w.open(t, d)
	task := copilottest.Steps(copilottest.Step{Run: `export LC_ALL=C
if /bin/cat "$HOME/.npmrc"; then exit 1; fi
npm --offline test`, Sandboxed: true})
	var seen observed
	if _, _, err := (Backend{}).Run(session, seen.request(w.fixture, d, task, t.Context())); err != nil {
		t.Fatal(err)
	}
	step := seen.final()["step-1"]
	if step.Output == nil {
		t.Fatalf("user configuration denial missing: %+v", step)
	}
	if !strings.Contains(*step.Output, ".npmrc: Operation not permitted") {
		t.Fatalf("expected a denial reading the user config: %q", *step.Output)
	}
	if data, err := os.ReadFile(filepath.Join(w.checkout, "npm-result")); err != nil || string(data) != "built\n" || step.ExitCode == nil || *step.ExitCode != 0 {
		t.Fatalf("offline npm test: %q, %q, %v", *step.Output, data, err)
	}
}

func TestProjectOnlyRejectsChangedRootsAndUnmeasuredRuntime(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("project access requires macOS")
	}
	f := newFixture(t)
	f.checkout = canonical(t, f.checkout)
	d := f.descriptor("gpt-6.2-sol")
	d.ProjectOnly = true
	link := filepath.Join(canonical(t, t.TempDir()), "retargeted")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	d.ReadDirectories = []string{link}
	if _, _, err := f.open(d, ""); err == nil || !strings.Contains(err.Error(), "project_only") {
		t.Fatalf("accepted retargeted path: %v", err)
	}
	d.ReadDirectories = nil
	copilottest.Set(t, copilottest.VersionVariable, "1.0.999")
	copilottest.Set(t, copilottest.AgentVersionVariable, "1.0.999")
	if _, _, err := f.open(d, ""); err == nil || !strings.Contains(err.Error(), "project_only") {
		t.Fatalf("accepted unmeasured release: %v", err)
	}
	if _, err := os.Stat(f.log); err == nil && len(f.starts()) != 0 {
		t.Fatal("started ACP before rejecting unsafe settings")
	}
}

func TestProjectOnlyRequiresThePolicyAnswerBeforeTheTask(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("project access requires macOS")
	}
	for scenario, want := range map[string]string{
		copilottest.SilentPolicy:     "did not answer /sandbox policy in time",
		copilottest.UnexpectedServer: "unlisted MCP server",
		copilottest.ExitOnPolicy:     "ended before it answered /sandbox policy",
		copilottest.WidenedPolicy:    "does not apply the worker's sandbox policy",
		copilottest.AllowAllOn:       "allow_all",
	} {
		t.Run(scenario, func(t *testing.T) {
			f := newFixture(t, scenario)
			f.checkout = canonical(t, f.checkout)
			d := f.descriptor("gpt-6.2-sol")
			d.ProjectOnly = true
			startup, cancel := context.WithTimeout(t.Context(), worker.StartupTimeout)
			defer cancel()
			if scenario == copilottest.SilentPolicy {
				var stop context.CancelFunc
				startup, stop = context.WithTimeout(startup, 3*time.Second)
				defer stop()
			}
			if session, _, err := (Backend{}).Open(t.Context(), startup, d, f.checkout, ""); err == nil || !strings.Contains(err.Error(), want) {
				if session != nil {
					session.Close()
				}
				t.Fatalf("unverified session: %v, want %q", err, want)
			}
			if prompts := f.prompts(); len(prompts) != 0 {
				t.Fatalf("tasks sent = %q", prompts)
			}
		})
	}
}

func TestProjectOnlyReopenRefusesResidualImportsAndInstructionLinks(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("project access requires macOS")
	}
	for _, name := range []string{"instructions", "imports"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.checkout = canonical(t, f.checkout)
			d := f.descriptor("gpt-6.2-sol")
			d.ProjectOnly = true
			session, _, err := f.open(d, "")
			if err != nil {
				t.Fatal(err)
			}
			d.ResumeSessionID = session.(*Session).ID()
			session.Close()
			if name == "instructions" {
				if err := os.Symlink(filepath.Join(t.TempDir(), "foreign"), filepath.Join(f.checkout, "AGENTS.md")); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(filepath.Join(f.home, mcpConfigFile), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := f.open(d, ""); err == nil || !strings.Contains(err.Error(), "project_only") {
				t.Fatalf("unsafe reopen: %v", err)
			}
			if len(f.starts()) != 1 {
				t.Fatal("launched a second process despite untrusted inputs")
			}
		})
	}
}

// The release of the opt-in measurement is not supported by being measured:
// only Pin passes without the test's own seam, and ordinary starts stay as they
// are.
func TestProjectOnlyRefusesTheReleaseUnderMeasurement(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("project access requires macOS")
	}
	f := newFixture(t)
	f.checkout = canonical(t, f.checkout)
	copilottest.Set(t, copilottest.VersionVariable, candidateProjectRelease)
	copilottest.Set(t, copilottest.AgentVersionVariable, candidateProjectRelease)
	d := f.descriptor("gpt-6.2-sol")
	d.ProjectOnly = true
	if err := CheckProjectRuntime(t.Context()); err == nil || !strings.Contains(err.Error(), "project_only") {
		t.Fatalf("preflight accepted %s: %v", candidateProjectRelease, err)
	}
	if session, _, err := f.open(d, ""); err == nil || !strings.Contains(err.Error(), "project_only") {
		if session != nil {
			session.Close()
		}
		t.Fatalf("opened on %s: %v", candidateProjectRelease, err)
	}
	if _, err := os.Stat(f.log); err == nil && len(f.starts()) != 0 {
		t.Fatal("started ACP for an unsupported release")
	}

	openWith := func(backend Backend, d worker.Descriptor) error {
		t.Helper()
		startup, cancel := context.WithTimeout(t.Context(), worker.StartupTimeout)
		defer cancel()
		session, _, err := backend.Open(t.Context(), startup, d, f.checkout, "")
		if session != nil {
			session.Close()
		}
		return err
	}
	measuring := Backend{measuringProjectRelease: candidateProjectRelease}
	if err := openWith(measuring, d); err != nil {
		t.Fatalf("the measurement cannot open %s: %v", candidateProjectRelease, err)
	}
	ordinary := d
	ordinary.ProjectOnly = false
	if err := openWith(Backend{}, ordinary); err != nil {
		t.Fatalf("ordinary start on %s: %v", candidateProjectRelease, err)
	}
	// The seam admits the one release it names.
	copilottest.Set(t, copilottest.VersionVariable, "1.0.130")
	copilottest.Set(t, copilottest.AgentVersionVariable, "1.0.130")
	if err := openWith(measuring, d); err == nil || !strings.Contains(err.Error(), "project_only") {
		t.Fatalf("the measurement opened another release: %v", err)
	}
}

// A restored session proves its access again. A CLI that updated itself, or a
// policy answer that is missing, incomplete or different, stops the reopen
// before any task and without a new session in its place.
func TestProjectOnlyReopenProvesAccessAgainBeforeTheTask(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("project access requires macOS")
	}
	refusals := map[string]string{
		"updated CLI":                "project_only",
		copilottest.SilentPolicy:     "did not answer /sandbox policy in time",
		copilottest.ExitOnPolicy:     "ended before it answered /sandbox policy",
		copilottest.PolicyCutShort:   "project_only",
		copilottest.PolicyFromModel:  "project_only",
		copilottest.WidenedPolicy:    "does not apply the worker's sandbox policy",
		copilottest.UnexpectedServer: "unlisted MCP server",
		copilottest.AllowAllOn:       "allow_all",
	}
	for _, role := range []worker.Role{worker.ReadOnly, worker.Writing} {
		for change, want := range refusals {
			t.Run(string(role)+"/"+change, func(t *testing.T) {
				var f *fixture
				var d worker.Descriptor
				if role == worker.Writing {
					w := newWriter(t)
					f, d = w.fixture, w.descriptor()
				} else {
					f = newFixture(t)
					f.checkout = canonical(t, f.checkout)
					d = f.descriptor("gpt-6.2-sol")
				}
				d.ProjectOnly = true
				session, _, err := f.open(d, "")
				if err != nil {
					t.Fatal(err)
				}
				d.ResumeSessionID = session.(*Session).ID()
				session.Close()
				if change == "updated CLI" {
					copilottest.Set(t, copilottest.VersionVariable, candidateProjectRelease)
					copilottest.Set(t, copilottest.AgentVersionVariable, candidateProjectRelease)
				} else {
					copilottest.Set(t, copilottest.ScenarioVariable, change)
				}
				before := len(f.entries())

				startup, cancel := context.WithTimeout(t.Context(), worker.StartupTimeout)
				defer cancel()
				if change == copilottest.SilentPolicy {
					var stop context.CancelFunc
					startup, stop = context.WithTimeout(startup, 3*time.Second)
					defer stop()
				}
				reopened, _, err := (Backend{}).Open(t.Context(), startup, d, f.checkout, "")
				if err == nil || !strings.Contains(err.Error(), want) {
					if reopened != nil {
						reopened.Close()
					}
					t.Fatalf("unverified reopen: %v, want %q", err, want)
				}
				var methods []string
				for _, entry := range f.entries()[before:] {
					methods = append(methods, entry.Method)
				}
				if slices.Contains(methods, "session/new") {
					t.Fatalf("replaced the stored session: %q", methods)
				}
				// The updated CLI is refused before it starts; every other
				// change is found on the restored session.
				if loaded := slices.Contains(methods, "session/load"); loaded == (change == "updated CLI") {
					t.Fatalf("session/load = %v: %q", loaded, methods)
				}
				if prompts := f.prompts(); len(prompts) != 0 {
					t.Fatalf("tasks sent = %q", prompts)
				}
			})
		}
	}
}
