package copilot

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Exercise the adapter beyond the release gate only with the fake installed by
// newWriter. Both roles use a linked checkout with shared Git metadata.
func candidateFixture(t *testing.T, role worker.Role) (*writerFixture, worker.Descriptor, Backend) {
	t.Helper()
	w := newWriter(t, copilottest.ReadMarkers)
	copilottest.Set(t, copilottest.VersionVariable, candidateProjectRelease)
	copilottest.Set(t, copilottest.AgentVersionVariable, candidateProjectRelease)
	d := w.descriptor()
	if role == worker.ReadOnly {
		d = w.fixture.descriptor(d.Model)
	}
	d.ProjectOnly = true
	if err := os.WriteFile(w.log, nil, 0600); err != nil {
		t.Fatal(err)
	}
	return w, d, Backend{measuringProjectRelease: candidateProjectRelease}
}

// Check the actual ACP exchange. A refusal at an earlier gate would leave the
// intended check untested. A second session would hide a failed restoration.
func requireCandidateRefusal(t *testing.T, w *writerFixture, d worker.Descriptor, backend Backend, reason string, want ...string) {
	t.Helper()
	before, prompts := len(w.entries()), len(w.prompts())
	var seen observed
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	session, reply, err := backend.Run(nil, seen.request(w.fixture, d, "must stay local", ctx))
	if session != nil {
		session.Close()
	}
	var methods []string
	for _, entry := range w.entries()[before:] {
		switch entry.Method {
		case "initialize", "session/new", "session/load", "session/prompt":
			methods = append(methods, entry.Method)
		}
	}
	if err == nil || !strings.Contains(err.Error(), reason) || reply != "" || !slices.Equal(methods, want) || len(w.prompts()) != prompts {
		t.Fatalf("got %v, reply %q, ACP %q, tasks %d; want %q at %q without a task", err, reply, methods, len(w.prompts())-prompts, reason, want)
	}
}

func TestProjectOnlyCandidatePolicyBeforeEveryTaskSession(t *testing.T) {
	for _, role := range []worker.Role{worker.ReadOnly, worker.Writing} {
		for _, method := range []string{"session/new", "session/load"} {
			t.Run(string(role)+"/"+method, func(t *testing.T) {
				w, d, backend := candidateFixture(t, role)
				if method == "session/load" {
					first, info, err := backend.Open(t.Context(), t.Context(), d, w.checkout, "")
					if err != nil {
						t.Fatal(err)
					}
					first.Close()
					d.ResumeSessionID = info.SessionID
				}
				// The production backend refuses the candidate before ACP.
				requireCandidateRefusal(t, w, d, Backend{}, "found "+candidateProjectRelease+" on darwin")
				imports := d
				imports.CopilotConfig = "user"
				requireCandidateRefusal(t, w, imports, backend, "project_only requires isolated Copilot CLI")
				missing := d
				missing.ReadPaths = []string{canonical(t, t.TempDir())}
				requireCandidateRefusal(t, w, missing, backend, "failed revalidation")
				copilottest.Set(t, copilottest.AgentVersionVariable, "1.0.130")
				requireCandidateRefusal(t, w, d, backend, "initialize reports Copilot CLI 1.0.130", "initialize")
				copilottest.Set(t, copilottest.AgentVersionVariable, candidateProjectRelease)
				t.Run(copilottest.EarlyForeignGitServer, func(t *testing.T) {
					copilottest.Set(t, copilottest.ScenarioVariable, copilottest.EarlyForeignGitServer)
					requireCandidateRefusal(t, w, d, backend, "unlisted MCP server", "initialize", method)
				})
				copilottest.Set(t, copilottest.ScenarioVariable, copilottest.AllowAllOn)
				requireCandidateRefusal(t, w, d, backend, `reports allow_all "on"`, "initialize", method)
				for scenario, reason := range map[string]string{
					copilottest.UnnamedServer:    "unlisted MCP server",
					copilottest.UnexpectedServer: "unlisted MCP server",
					copilottest.ForeignGitServer: "unlisted MCP server",
					copilottest.LocalAllowed:     `Local network: allowed" under "Network"`,
					copilottest.OutboundAllowed:  `Outbound: allowed; Local network: blocked" under "Network"`,
					copilottest.WidenedPolicy:    `it lists /Users/Shared among the read-only paths under "Effective configured paths"`,
					copilottest.PolicyCutShort:   `ended /sandbox policy with "max_tokens"`,
					copilottest.PolicyFromModel:  "it sent the session event model.call_start",
					copilottest.SilentPolicy:     "did not answer /sandbox policy in time",
					copilottest.ExitOnPolicy:     "ended before it answered /sandbox policy",
				} {
					t.Run(scenario, func(t *testing.T) {
						copilottest.Set(t, copilottest.ScenarioVariable, scenario)
						requireCandidateRefusal(t, w, d, backend, reason, "initialize", method, "session/prompt")
					})
				}
				// Ordinary sessions keep their own rules on the same release.
				d.ProjectOnly = false
				copilottest.Set(t, copilottest.ScenarioVariable, copilottest.UnnamedServer)
				var seen observed
				session, reply, err := (Backend{}).Run(nil, seen.request(w.fixture, d, "ordinary control", t.Context()))
				if session != nil {
					session.Close()
				}
				if err != nil || !strings.Contains(reply, "Answer: ordinary control") {
					t.Fatalf("ordinary request: %q, %v", reply, err)
				}
			})
		}
	}
}

// A successful load must replace the old read grant. The rejected operation
// below is a tool permission request inside a verified fake session.
func TestProjectOnlyCandidateReadGrantsAndGit(t *testing.T) {
	for _, role := range []worker.Role{worker.ReadOnly, worker.Writing} {
		t.Run(string(role), func(t *testing.T) {
			w, d, backend := candidateFixture(t, role)
			shared := filepath.Join(w.repository, ".git", "marker")
			w.write(t, shared, "shared-git-marker")
			foreign := filepath.Join(w.state(), "worktrees", "other", "other")
			git(t, w.repository, "worktree", "add", "-q", "--detach", foreign)
			forbidden, forbiddenMarker := foreign+"/marker", "foreign-marker"
			w.write(t, forbidden, forbiddenMarker)
			for _, phase := range []string{"new", "load"} {
				extra := canonical(t, t.TempDir())
				w.write(t, extra+"/marker", phase+"-marker")
				d.ReadPaths, d.ReadDirectories = []string{extra}, []string{extra}
				opened, info, err := backend.Open(t.Context(), t.Context(), d, w.checkout, "")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(opened.Close)
				if info.SessionID == "" || d.ResumeSessionID != "" && info.SessionID != d.ResumeSessionID {
					t.Fatalf("%s: session %q, requested %q", phase, info.SessionID, d.ResumeSessionID)
				}
				for path, marker := range map[string]string{
					w.checkout + "/a.txt": "one", extra + "/marker": phase + "-marker", shared: "shared-git-marker",
				} {
					var seen observed
					_, reply, err := backend.Run(opened, seen.request(w.fixture, d, copilottest.ReadTask+path, t.Context()))
					if err != nil || !strings.HasSuffix(strings.TrimSpace(reply), marker) {
						t.Fatalf("%s: read %s: %q, %v", phase, path, reply, err)
					}
				}
				checkCandidateWrites(t, w, d, backend, opened, shared, extra+"/marker", phase)
				link := filepath.Join(extra, "foreign-link")
				if err := os.Symlink(foreign+"/marker", link); err != nil {
					t.Fatal(err)
				}
				var seen observed
				before := len(w.prompts())
				_, reply, err := backend.Run(opened, seen.request(w.fixture, d, "unsafe link", t.Context()))
				if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("cannot verify the target of link %q", link)) || len(w.prompts()) != before || reply != "" {
					t.Fatalf("%s: unsafe link: %q, %v", phase, reply, err)
				}
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
				_, reply, err = backend.Run(opened, seen.request(w.fixture, d, copilottest.ReadTask+forbidden, t.Context()))
				if !strings.Contains(reply, "refused access to "+quote(forbidden)) || strings.Contains(reply, forbiddenMarker) {
					t.Fatalf("%s: foreign read: %q, %v", phase, reply, err)
				}
				opened.Close()
				d.ResumeSessionID = info.SessionID
				forbidden, forbiddenMarker = extra+"/marker", phase+"-marker"
			}
		})
	}
}

func checkCandidateWrites(t *testing.T, w *writerFixture, d worker.Descriptor, backend Backend, opened worker.Session, shared, extra, phase string) {
	t.Helper()
	steps := []copilottest.Step{
		{Edit: shared, Content: "changed", Ask: true},
		{Edit: extra, Content: "changed", Ask: true},
		{Edit: w.checkout + "/result", Content: phase, Ask: true},
	}
	want := []string{readOnlyRefusal, readOnlyRefusal, readOnlyRefusal}
	if d.Role == worker.Writing {
		steps = append(steps, copilottest.Step{Git: "git push origin main"}, copilottest.Step{Git: "git add result"})
		want = []string{outsideRefusal, outsideRefusal, "", "refused `git push`", ""}
	}
	var seen observed
	if _, _, err := backend.Run(opened, seen.request(w.fixture, d, copilottest.Steps(steps...), t.Context())); err != nil {
		t.Fatal(err)
	}
	final := seen.final()
	for i, reason := range want {
		step := final[fmt.Sprintf("step-%d", i+1)]
		if reason == "" && step.Status != "completed" || reason != "" && (step.Status != "declined" || !strings.Contains(step.Refusal, reason)) {
			t.Fatalf("%s: step %d: %+v, want refusal %q", phase, i+1, step, reason)
		}
	}
	if d.Role == worker.Writing && w.git(t, "show", ":result") != phase {
		t.Fatalf("%s: Git broker did not stage the file", phase)
	}
}
