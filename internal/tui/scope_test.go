package tui

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
}

func newRepository(t *testing.T, root, name string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "init", "-q", "-b", "main")
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "initial")
	return dir
}

// scopedModel returns a model scoped to the repository "alpha". Its shared
// session holds a worker of alpha, one in a linked worktree of alpha, and one
// of beta. The session "other" holds only a beta worker.
func scopedModel(t *testing.T) model {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	alpha, beta := newRepository(t, root, "alpha"), newRepository(t, root, "beta")
	linked := filepath.Join(root, "alpha-linked")
	gitIn(t, alpha, "worktree", "add", "-q", "-b", "feature", linked)
	scope, err := local.ResolveRepositoryScope(alpha)
	if err != nil {
		t.Fatal(err)
	}

	m := testModel(120, 30)
	m.scope = &scope
	m.data = core.Snapshot{}
	shared := core.Snapshot{
		Workers: []core.Worker{
			{ID: "wa", Repository: alpha, Status: "ready"},
			{ID: "wb", Repository: beta, Status: "working"},
			{ID: "wl", Repository: linked, Status: "ready"},
		},
		Requests: map[string]core.Request{},
	}
	other := core.Snapshot{Workers: []core.Worker{{ID: "wo", Repository: beta, Status: "awaiting approval"}}}
	m.sessions = nil
	m.current, m.requested = "", ""
	m.allTabs = []sessionTab{
		{info: local.SessionInfo{ID: "shared", Label: "shared"}, data: shared, workers: 3, working: 1},
		{info: local.SessionInfo{ID: "other", Label: "other"}, data: other, workers: 1, approvals: 1},
	}
	return m
}

func discoverScoped(t *testing.T, m model) model {
	t.Helper()
	updated, _ := m.Update(discoveryMessage{sessions: m.allTabs})
	return updated.(model)
}

func workerIDs(m model) []string {
	var ids []string
	for _, worker := range m.data.Workers {
		ids = append(ids, worker.ID)
	}
	return ids
}

func TestScopeListsOnlyWorkersOfTheRepositoryAndItsWorktrees(t *testing.T) {
	m := discoverScoped(t, scopedModel(t))

	if got := workerIDs(m); !slices.Equal(got, []string{"wa", "wl"}) {
		t.Fatalf("workers = %v, want the checkout's and the linked worktree's worker", got)
	}
	text := strings.Join(screen(m), "\n")
	if strings.Contains(text, "other") {
		t.Errorf("a session without matching workers has a tab:\n%s", text)
	}
	if !strings.Contains(text, "alpha only") {
		t.Errorf("the header does not state the scope:\n%s", text)
	}
}

func TestScopeKeepsTheSessionNamedByTheFlag(t *testing.T) {
	m := scopedModel(t)
	m.requested = "other"
	m = discoverScoped(t, m)

	if m.current != "other" || len(m.sessions) != 2 {
		t.Fatalf("current = %q, tabs = %d; want the requested session kept", m.current, len(m.sessions))
	}
	if len(m.data.Workers) != 0 {
		t.Errorf("the requested session shows workers of another repository: %v", workerIDs(m))
	}
}

func TestScopeIncludesIndependentReviewerWithItsWriter(t *testing.T) {
	m := scopedModel(t)
	data := &m.allTabs[0].data
	data.Requests["writer-request"] = core.Request{Receipt: core.Receipt{WorkerID: "wa"}}
	data.Workers = append(data.Workers, core.Worker{ID: "review", ReviewOf: "writer-request", Status: "working", Repository: t.TempDir()})
	m = discoverScoped(t, m)
	if !slices.Contains(workerIDs(m), "review") {
		t.Fatal("repository scope hid the running reviewer")
	}
}

func TestScopeSwitchShowsEverythingAndBack(t *testing.T) {
	m := discoverScoped(t, scopedModel(t))

	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyF12})
	m = updated.(model)
	if len(m.sessions) != 2 {
		t.Fatalf("tabs after switching to all = %d, want 2", len(m.sessions))
	}
	if got := workerIDs(m); !slices.Equal(got, []string{"wa", "wb", "wl"}) {
		t.Fatalf("workers after switching to all = %v", got)
	}
	if text := strings.Join(screen(m), "\n"); !strings.Contains(text, "all repositories") {
		t.Errorf("the header does not state the unscoped view:\n%s", text)
	}

	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyF12})
	m = updated.(model)
	if got := workerIDs(m); !slices.Equal(got, []string{"wa", "wl"}) || len(m.sessions) != 1 {
		t.Fatalf("workers after switching back = %v, tabs = %d", got, len(m.sessions))
	}
}

func TestScopeIsOffWithoutARepository(t *testing.T) {
	m := testModel(120, 30)
	if text := screen(m)[0]; strings.Contains(text, "only") || strings.Contains(text, "F12") {
		t.Errorf("an unscoped TUI shows scope controls:\n%s", text)
	}
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyF12})
	if got := workerIDs(updated.(model)); len(got) != 2 {
		t.Errorf("F12 without a scope changed the list: %v", got)
	}
}

func TestScopeHidesIdleWorkersOfEarlierRuns(t *testing.T) {
	m := scopedModel(t)
	finished := time.Now().Add(-idleLimit - time.Hour)
	recent := time.Now().Add(-time.Minute)
	alpha := m.allTabs[0].data.Workers[0].Repository
	m.allTabs[0].data = core.Snapshot{
		Workers: []core.Worker{
			{ID: "old", Repository: alpha, Status: "ready", LatestRequestID: "r-old", RequestIDs: []string{"r-old"}},
			{ID: "new", Repository: alpha, Status: "ready", LatestRequestID: "r-new", RequestIDs: []string{"r-new"}},
			{ID: "asking", Repository: alpha, Status: "awaiting approval", LatestRequestID: "r-ask", RequestIDs: []string{"r-ask"}},
		},
		Requests: map[string]core.Request{
			"r-old": {Status: "completed", FinishedAt: finished},
			"r-new": {Status: "completed", FinishedAt: recent},
			"r-ask": {Status: "working", FinishedAt: finished},
		},
	}
	m = discoverScoped(t, m)

	if got := workerIDs(m); !slices.Equal(got, []string{"new", "asking"}) {
		t.Fatalf("workers = %v, want the idle worker of an earlier run hidden", got)
	}
	if text := strings.Join(screen(m), "\n"); !strings.Contains(text, "1 older hidden") {
		t.Errorf("the header does not say that an older worker is hidden:\n%s", text)
	}

	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyF12})
	if got := workerIDs(updated.(model)); !slices.Equal(got, []string{"old", "new", "asking"}) {
		t.Errorf("workers after switching to all = %v", got)
	}
}

func TestScopeFiltersTheArchive(t *testing.T) {
	m := discoverScoped(t, scopedModel(t))
	alpha := m.allTabs[0].data.Workers[0].Repository
	beta := m.allTabs[0].data.Workers[1].Repository
	view := &archiveView{loading: true, load: 1}
	m.archive = view
	m.finishArchiveLoad(archiveLoaded{view: view, load: 1, workers: []local.ArchivedWorker{
		{ArchivedConversation: core.ArchivedConversation{Worker: core.Worker{ID: "a", Repository: alpha}}},
		{ArchivedConversation: core.ArchivedConversation{Worker: core.Worker{ID: "b", Repository: beta}}},
	}})

	if len(view.workers) != 1 || view.workers[0].Worker.ID != "a" {
		t.Fatalf("archived workers = %+v, want only alpha's", view.workers)
	}
}

func TestScopeKeepsClaudeSubagentsOfTheRepository(t *testing.T) {
	m := scopedModel(t)
	alpha := m.scope.CommonDir
	alphaCheckout := filepath.Dir(alpha)
	m.allTabs = append(m.allTabs,
		sessionTab{info: local.SessionInfo{ID: "native-alpha", Label: "Claude · alpha"}, nativeDirectory: alphaCheckout,
			subagents: []local.ClaudeSubagent{{ID: "agent-alpha", Type: "Explore"}}},
		sessionTab{info: local.SessionInfo{ID: "native-elsewhere", Label: "Claude · elsewhere"}, nativeDirectory: t.TempDir(),
			subagents: []local.ClaudeSubagent{{ID: "agent-elsewhere", Type: "Plan"}}})
	m = discoverScoped(t, m)

	var ids []string
	for _, tab := range m.sessions {
		ids = append(ids, tab.info.ID)
	}
	if !slices.Contains(ids, "native-alpha") || slices.Contains(ids, "native-elsewhere") {
		t.Fatalf("tabs = %v, want the Claude session in alpha and not the one elsewhere", ids)
	}
}
