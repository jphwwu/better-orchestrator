package copilot

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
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
			for _, root := range []string{allowed, foreign, outside} {
				w.write(t, filepath.Join(root, "marker"), "fixture-marker")
			}
			link := filepath.Join(allowed, "link")
			if err := os.Symlink(filepath.Join(allowed, "marker"), link); err != nil {
				t.Fatal(err)
			}
			d.ProjectOnly = true
			d.ReadDirectories = []string{allowed}
			session := w.open(t, d)
			if !session.readablePaths(link) || session.policy.writable(allowed+"/marker") {
				t.Fatal("extra directory must be readable only")
			}
			var first observed
			if _, reply, err := (Backend{}).Run(session, first.request(w.fixture, d, copilottest.ReadTask+link, t.Context())); err != nil || !strings.Contains(reply, "fixture-marker") {
				t.Fatalf("allowed marker missing: %q, %v", reply, err)
			}
			if role == worker.Writing {
				var seen observed
				task := copilottest.Steps(copilottest.Step{Run: "printf 'all:\\n\\t@echo built > result\\n' > Makefile && /usr/bin/make", Sandboxed: true}, copilottest.Step{Git: "git add result"})
				if _, _, err := (Backend{}).Run(session, seen.request(w.fixture, d, task, t.Context())); err != nil {
					t.Fatal(err)
				}
				if got := w.git(t, "show", ":result"); got != "built" {
					t.Fatalf("broker staged %q", got)
				}
			}
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(foreign, "marker"), link); err != nil {
				t.Fatal(err)
			}
			for i, path := range []string{link, foreign + "/marker", outside + "/marker"} {
				// A failed writer ends its process. The first call uses the
				// live session in which the link just changed.
				if i > 0 && role == worker.Writing {
					session = w.open(t, d)
				}
				var seen observed
				_, reply, err := (Backend{}).Run(session, seen.request(w.fixture, d, copilottest.ReadTask+path, t.Context()))
				refusal := "refused access to " + quote(path)
				if !strings.Contains(reply, refusal) || strings.Contains(reply, "fixture-marker") {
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
