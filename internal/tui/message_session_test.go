package tui

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/local/statetest"
	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
)

const messageWorkerID = "worker-1"

func TestDiscoveryReclaimsEndedServiceMessages(t *testing.T) {
	const childID = "BO_TUI_MESSAGE_PROBE_ID"
	const childRoot = "BO_TUI_MESSAGE_PROBE_ROOT"
	if id := os.Getenv(childID); id != "" {
		root := os.Getenv(childRoot)
		process, err := runtimeowner.CurrentProcess()
		if err != nil {
			t.Fatal(err)
		}
		tab := conversationTab(id, id, "explicit", "Private")
		tab.info.PID, tab.info.StartedAt = process.PID, time.Now().UTC()
		probe := serveConversationProbe(t, root, tab, false)
		dir := filepath.Join(root, core.SessionsDirectory, id)
		info, err := os.Lstat(filepath.Join(dir, "tui.sock"))
		if err != nil {
			t.Fatal(err)
		}
		stat := info.Sys().(*syscall.Stat_t)
		registration := struct {
			Boot          string
			Process       runtimeowner.Process
			Device, Inode uint64
			Modified      time.Time
		}{runtimeowner.CurrentBoot(), process, uint64(stat.Dev), uint64(stat.Ino), info.ModTime()}
		data, err := json.Marshal(registration)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".tui.socket-owner"), data, 0600); err != nil {
			t.Fatal(err)
		}
		fmt.Println("ready")
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
		if probe.unexpected.Load() != 0 {
			t.Fatal("discovery sent an action to the original service")
		}
		return
	}

	root := statetest.PrivateDir(t)
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", root)
	shared := serveConversationProbe(t, root, conversationTabs()[0], false)
	m := newTerminalModel(t.Context())
	for round := range 3 {
		id := fmt.Sprintf("private-%d", round)
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDiscoveryReclaimsEndedServiceMessages$")
		cmd.Env = append(os.Environ(), childID+"="+id, childRoot+"="+root)
		cmd.Stderr = os.Stderr
		input, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		output, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		})
		ready := make(chan string, 1)
		drained := make(chan struct{})
		go func() {
			defer close(drained)
			reader := bufio.NewReader(output)
			line, _ := reader.ReadString('\n')
			ready <- line
			_, _ = io.Copy(os.Stderr, reader)
		}()
		select {
		case line := <-ready:
			if line != "ready\n" {
				t.Fatalf("service %s did not start: %q", id, line)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("service %s did not become ready", id)
		}

		m = deliver(m, m.discoverCommand()())
		m.switchSession(id)
		m.selectWorker(0)
		m = typeText(m, "private draft")
		next, submit := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = next.(model)
		old := m.currentService()
		submission := m.drafts[messageWorkerID].submission
		if submit == nil || submission == nil || m.process == (local.SocketProcess{}) {
			t.Fatalf("service %s has no pending submission or registered process", id)
		}
		m.cancellations[messageWorkerID] = cancellation{sendAfter: true}
		m.closingWorkers["worker-2"] = true

		// One instance disappears before its process ends. Its parked state
		// must still be found on a later pass with no tab or registration.
		if round == 1 {
			dir := filepath.Join(root, core.SessionsDirectory, id)
			for _, name := range []string{"tui.sock", ".tui.socket-owner"} {
				if err := os.Remove(filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
			}
			m = deliver(m, m.discoverCommand()())
			if state := m.otherMessages[id]; state.drafts[messageWorkerID].submission != submission || state.process.Ended() {
				t.Fatal("an absent socket discarded the state of a running process")
			}
		}
		if err := input.Close(); err != nil {
			t.Fatal(err)
		}
		select {
		case <-drained:
		case <-time.After(5 * time.Second):
			t.Fatalf("service %s did not exit", id)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		m = deliver(m, m.discoverCommand()())
		if len(m.otherMessages) != 0 || m.current != local.SharedSessionID || len(m.drafts) != 0 || len(m.cancellations) != 0 || len(m.closingWorkers) != 0 {
			t.Fatalf("round %d retained an ended service's drafts or pending actions", round)
		}

		m.selectWorker(0)
		m = shortcut(m, tea.KeyEsc)
		m = typeText(m, "shared draft")
		next, command := m.Update(submittedMessage{submission: submission, receipt: core.Receipt{WorkerID: messageWorkerID, RequestID: "accepted"}})
		m = next.(model)
		m = deliver(m, canceledMessage{sessionID: id, service: old, workerID: messageWorkerID})
		m = deliver(m, workerClosedMessage{sessionID: id, service: old, workerID: messageWorkerID})
		if command != nil || len(m.otherMessages) != 0 || string(m.drafts[messageWorkerID].text) != "shared draft" {
			t.Fatal("a late result changed another service or recreated an ended session")
		}
		delete(m.drafts, messageWorkerID)
	}
	if shared.unexpected.Load() != 0 {
		t.Fatal("discovery sent an action to the shared probe")
	}
}

func TestDiscoveryKeepsDraftAcrossScopeAndUncertainOutage(t *testing.T) {
	root := statetest.PrivateDir(t)
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", root)
	tab := conversationTabs()[1]
	tab.info.PID, tab.info.StartedAt = os.Getpid(), time.Now().UTC()
	for i := range tab.data.Workers {
		tab.data.Workers[i].Repository = ""
	}
	probe := serveConversationProbe(t, root, tab, false)
	m := newTerminalModel(t.Context())
	m.scope = &local.RepositoryScope{CommonDir: root, Name: "scope"}
	m.showAll = true
	m = deliver(m, m.discoverCommand()())
	m = typeText(m, "keep this draft")
	before := m.drafts[messageWorkerID]
	identity := m.currentService()
	if len(before.text) == 0 || identity.sessionID != tab.info.ID {
		t.Fatal("missing the initial draft")
	}
	checkDraft := func(d draft) {
		t.Helper()
		if string(d.text) != string(before.text) || d.cursor != before.cursor || d.target != before.target || d.pending || d.submission != nil {
			t.Fatalf("draft changed: %+v", d)
		}
	}
	m = shortcut(m, tea.KeyF12)
	m = deliver(m, m.discoverCommand()())
	if m.current != "" || len(m.sessions) != 0 || len(m.allTabs) != 1 {
		t.Fatal("scope did not hide the service")
	}
	checkDraft(m.otherMessages[tab.info.ID].drafts[messageWorkerID])
	m = shortcut(m, tea.KeyF12)
	checkDraft(m.drafts[messageWorkerID])

	dir := filepath.Join(root, core.SessionsDirectory, tab.info.ID)
	socket := filepath.Join(dir, "tui.sock")
	if err := os.Chmod(socket, 0644); err != nil {
		t.Fatal(err)
	}
	m = deliver(m, m.discoverCommand()())
	if !m.discoverIncomplete || m.current != "" {
		t.Fatal("the inaccessible socket did not leave an incomplete inventory")
	}
	checkDraft(m.otherMessages[tab.info.ID].drafts[messageWorkerID])
	if err := os.Chmod(socket, 0600); err != nil {
		t.Fatal(err)
	}
	away := filepath.Join(dir, "held.sock")
	if err := os.Rename(socket, away); err != nil {
		t.Fatal(err)
	}
	m = deliver(m, m.discoverCommand()())
	if m.discoverIncomplete || len(m.allTabs) != 0 {
		t.Fatal("expected an empty inventory without a positive end signal")
	}
	checkDraft(m.otherMessages[tab.info.ID].drafts[messageWorkerID])
	// An unrelated socket can exist at the old path without proving replacement.
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	if err := os.Chmod(socket, 0600); err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "snapshot unavailable", http.StatusServiceUnavailable)
	})}
	t.Cleanup(func() { _ = server.Close() })
	go func() { _ = server.Serve(listener) }()
	m = deliver(m, m.discoverCommand()())
	if !m.discoverIncomplete || len(m.allTabs) != 0 {
		t.Fatal("an unanswered snapshot was treated as a live replacement")
	}
	checkDraft(m.otherMessages[tab.info.ID].drafts[messageWorkerID])
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "session.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(away, socket); err != nil {
		t.Fatal(err)
	}
	m = deliver(m, m.discoverCommand()())
	if m.currentService() != identity || len(m.otherMessages) != 0 || m.hasSelectedWorker() {
		t.Fatal("the same listener did not recover its draft with explicit reselection")
	}
	checkDraft(m.drafts[messageWorkerID])

	m = shortcut(m, tea.KeyF12)
	checkDraft(m.otherMessages[tab.info.ID].drafts[messageWorkerID])
	if err := os.Rename(socket, away); err != nil {
		t.Fatal(err)
	}
	replacement := serveConversationProbe(t, root, tab, false)
	m = deliver(m, m.discoverCommand()())
	if len(m.sessions) != 0 || len(m.allTabs) != 1 || len(m.otherMessages) != 0 {
		t.Fatal("a replacement hidden by scope did not release its predecessor's draft")
	}
	if probe.unexpected.Load() != 0 || replacement.unexpected.Load() != 0 {
		t.Fatal("discovery or a filter change sent an action")
	}
}
