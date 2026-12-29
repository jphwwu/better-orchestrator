package tui

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestEmptyProfileShowsBothStartPathsAndPreviewWarning(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {110, 30}} {
		t.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(t *testing.T) {
			t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", t.TempDir())
			m := startModel(t.Context(), "", nil)
			m.executable = "/a long installation directory with spaces/bin/better-orchestrator"
			m.keys = keyNotation{mac: true}
			resized, _ := m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			m = resized.(model)
			discovered, _ := m.Update(m.discover())
			m = discovered.(model)

			view := strings.Join(screen(m), "\n")
			for _, want := range []string{
				"Direct CLI", "Codex works without Claude Code or MCP.", "codex login", "copilot login", "Coordinator:", "Workers:",
				"Optional chat · MCP", "Copy Claude Code command", "Offline demo · better-orchestrator demo",
				"Preview shows settings without a worker or model request.",
				"Remove --preview to start and use your subscription or API billing.",
				"Codex can also read files outside this project.",
				`--runtime codex --role writing`, `--repo "$PWD"`, `--check "test -s HELLO.md"`,
				`--task "Write HELLO.md and commit it"`,
			} {
				if !strings.Contains(view, want) {
					t.Errorf("missing %q in:\n%s", want, view)
				}
			}
			warning := strings.Index(view, "Codex can also read files")
			example := strings.Index(view, "start --preview")
			if warning < 0 || example < 0 || warning >= example {
				t.Errorf("the warning must precede the command:\n%s", view)
			}
		})
	}
}

func TestNarrowEmptyProfileScrollsToPrivateSessionHelp(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", t.TempDir())
	m := startModel(t.Context(), "", nil)
	m.width, m.height = 50, 20
	m.discovered = true
	m.inboxOpen = true
	find(t, m, "↑/↓ scroll setup")
	_, before := find(t, m, "Copy Claude Code command")
	m, _ = pressKeyType(m, tea.KeyDown)
	if _, after := find(t, m, "Copy Claude Code command"); after != before-1 {
		t.Fatalf("Down moved the copy hint from row %d to %d, want %d", before, after, before-1)
	}
	for _, key := range []tea.KeyType{tea.KeyPgDown, tea.KeyPgDown, tea.KeyPgDown} {
		var cmd tea.Cmd
		m, cmd = pressKeyType(m, key)
		if cmd != nil {
			t.Fatalf("scrolling scheduled work for %v", key)
		}
	}
	find(t, m, "For a private session, use mcp alone.")
	for range 3 {
		m, _ = pressKeyType(m, tea.KeyPgUp)
	}
	find(t, m, "Direct CLI")
}

func TestPreviewNamesTheRunningExecutableOutsidePath(t *testing.T) {
	m := startModel(t.Context(), "", nil)
	m.executable = "/a local checkout/bin/better-orchestrator"
	view := strings.Join(m.setupLines(100), "\n")
	if !strings.Contains(view, "BO_BIN='/a local checkout/bin/better-orchestrator'") ||
		!strings.Contains(view, `"$BO_BIN" start --preview`) {
		t.Errorf("cannot run the preview outside PATH:\n%s", view)
	}
}

func TestOnboardingWaitsForCurrentSessionAndPreservesNavigation(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", t.TempDir())
	m := newTerminalModel(t.Context())
	m.inboxOpen = true
	m.settings = &local.TUISettings{WorkerGrouping: local.GroupFlat}
	empty := &local.SnapshotView{NoLiveWorkers: true}
	occupied := core.Snapshot{Workers: []core.Worker{
		{ID: "one", WorkerIdentity: core.WorkerIdentity{Name: "Other first worker"}},
		{ID: "two", WorkerIdentity: core.WorkerIdentity{Name: "Other second worker"}},
	}}
	shared, other := &local.Client{}, &local.Client{}
	update := func(msg tea.Msg) {
		next, _ := m.Update(msg)
		m = next.(model)
	}
	update(discoveryMessage{sessions: []sessionTab{
		{info: local.SessionInfo{ID: "shared", Label: "shared", Shared: true}, client: shared, view: empty},
		{info: local.SessionInfo{ID: "other", Label: "other"}, client: other, data: occupied},
	}})
	emptyReply := snapshotMessage{sessionID: "shared", client: shared, view: empty, unchanged: true}
	if m.setupShown() {
		t.Fatal("a discovery snapshot enabled onboarding before the selected session refresh answered")
	}
	m = shortcut(m, tea.KeyTab)
	update(emptyReply)
	if m.setupShown() || m.current != "other" || !m.hasSelectedWorker() {
		t.Fatal("a late shared reply changed the occupied session")
	}
	m = shortcut(m, tea.KeyDown)
	if !m.hasSelectedWorker() || m.data.Workers[m.selected].ID != "two" {
		t.Fatal("Inbox navigation did not select the other session's second worker")
	}

	m = shortcut(m, tea.KeyShiftTab)
	if m.liveRefresh.pending {
		// Finish the canceled refresh for the other tab.
		update(snapshotMessage{sessionID: "other", client: other, err: context.Canceled})
	}
	update(emptyReply)
	find(t, m, "No live workers in this session")
	find(t, m, "Copy preview")
	m = shortcut(m, tea.KeyCtrlY)
	find(t, m, "Worker archive")
	m = shortcut(m, tea.KeyEsc)
	find(t, m, "Copy preview")

	update(snapshotMessage{sessionID: "shared", client: shared, err: context.DeadlineExceeded})
	find(t, m, "Lost the connection")
	if m.setupShown() {
		t.Fatal("a connection error kept the empty session confirmed")
	}
	update(emptyReply)
	find(t, m, "Copy preview")

	first := core.Snapshot{Workers: []core.Worker{
		{ID: "first", WorkerIdentity: core.WorkerIdentity{Name: "First shared worker"}},
	}}
	update(snapshotMessage{sessionID: "shared", client: shared, data: first})
	if m.setupShown() || !m.inboxOpen || !m.hasSelectedWorker() || m.data.Workers[m.selected].ID != "first" {
		t.Fatal("the first worker did not replace onboarding and take selection in the saved Inbox")
	}
	m = shortcut(m, tea.KeyTab)
	if !m.hasSelectedWorker() || m.data.Workers[m.selected].ID != "two" {
		t.Fatal("leaving the shared session did not restore the other session's worker selection")
	}
}

func TestOnboardingStaysOffWhenTheScopeHidesWorkers(t *testing.T) {
	m := testModel(80, 24)
	m.current = ""
	m.data = core.Snapshot{}
	m.scope = &local.RepositoryScope{Name: "selected repo", CommonDir: t.TempDir()}
	update, _ := m.Update(discoveryMessage{sessions: []sessionTab{{
		info: local.SessionInfo{ID: "other", Label: "other"},
		data: core.Snapshot{Workers: []core.Worker{{ID: "hidden", Repository: t.TempDir()}}},
	}}})
	m = update.(model)
	find(t, m, "No session has a worker of this repository.")
	if m.setupShown() || m.current != "" {
		t.Fatal("the scoped view treated a hidden worker as an empty session")
	}
	m = shortcut(m, tea.KeyF12)
	if m.setupShown() || !m.hasSelectedWorker() || m.data.Workers[m.selected].ID != "hidden" {
		t.Fatal("F12 did not expose the worker")
	}
}

func TestDiscoveryDoesNotTreatACrashedPrivateSessionAsFirstUse(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "bo-private-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", root)
	dir := filepath.Join(root, core.SessionsDirectory, "stopped")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "session.json"), []byte(`{"pid":2147483647}`), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "tui.sock")
	socket, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	socket.SetUnlinkOnClose(false)
	if err := socket.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "stopped"} {
		m := startModel(t.Context(), id, nil)
		next, _ := m.Update(m.discover())
		if next.(model).setupShown() {
			t.Errorf("stale private socket enabled onboarding with requested session %q", id)
		}
	}
}

func TestDiscoveryDoesNotTreatAnUnansweredSocketAsNoSession(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(fmt.Sprintf("stale=%v", stale), func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "bo-discovery-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", dir)
			path := filepath.Join(dir, "tui.sock")
			listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			if err := os.Chmod(path, 0600); err != nil {
				t.Fatal(err)
			}
			if stale {
				listener.SetUnlinkOnClose(false)
				if err := listener.Close(); err != nil {
					t.Fatal(err)
				}
			}
			m := newTerminalModel(t.Context())
			next, _ := m.Update(m.discover())
			m = next.(model)
			find(t, m, "Could not reach every session; retrying.")
			if m.setupShown() {
				t.Fatal("an unanswered socket enabled onboarding")
			}
		})
	}
}
