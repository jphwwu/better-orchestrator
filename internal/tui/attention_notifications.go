package tui

import (
	"context"
	"io"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// attentionMessage is a worker of a session that started waiting for the
// user, as its service reported it.
type attentionMessage struct {
	sessionID string
	event     core.WorkerAttention
}

// attentionWatches holds the TUI's connection to every discovered service.
// The TUI hears every worker that starts waiting for the user and moves its
// selection there. When its terminal shows clickable notifications, it claims
// them, and the service leaves the notification to the terminal, which brings
// the TUI to the front when the user clicks it.
type attentionWatches struct {
	events  chan attentionMessage
	watches map[serviceIdentity]attentionWatch
	// claim is set when the terminal shows notifications.
	claim bool
	// hostApp names the app that hosts this TUI, by bundle ID, once it is
	// known; empty for an unknown host.
	hostApp func() string
	// connect holds one connection to a service until it ends.
	connect func(ctx context.Context, tab sessionTab, claim bool, hostApp string, notice func(core.WorkerAttention)) error
}

// serviceIdentity names a service across discovery ticks, which build a new
// client for it every time.
type serviceIdentity struct {
	sessionID string
	stateDir  string
}

type attentionWatch struct {
	cancel context.CancelFunc
}

func newAttentionWatches(claim bool) *attentionWatches {
	return &attentionWatches{
		events: make(chan attentionMessage, 16), watches: make(map[serviceIdentity]attentionWatch), claim: claim,
		hostApp: sync.OnceValue(func() string { return detectHostApp(systemHostAppSources()) }),
		connect: func(ctx context.Context, tab sessionTab, claim bool, hostApp string, notice func(core.WorkerAttention)) error {
			return tab.client.WatchAttention(ctx, core.AttentionWatchOptions{ClaimNotifications: claim, HostApp: hostApp,
				Kinds: []core.AttentionKind{core.AttentionStalled}}, notice)
		},
	}
}

// listen waits for the next event of any watched service; nil without watches.
func (w *attentionWatches) listen() tea.Cmd {
	if w == nil {
		return nil
	}

	return func() tea.Msg { return <-w.events }
}

// update keeps one connection per discovered service and closes the
// connections of services that are gone.
func (w *attentionWatches) update(ctx context.Context, tabs []sessionTab) {
	if w == nil {
		return
	}

	live := make(map[serviceIdentity]bool)
	for _, tab := range tabs {
		if tab.client == nil {
			continue
		}
		identity := serviceIdentity{sessionID: tab.info.ID, stateDir: tab.info.StateDir}
		live[identity] = true
		if _, ok := w.watches[identity]; ok {
			continue
		}

		watchContext, cancel := context.WithCancel(ctx)
		w.watches[identity] = attentionWatch{cancel: cancel}
		go w.watch(watchContext, tab)
	}

	for identity, watch := range w.watches {
		if !live[identity] {
			watch.cancel()
			delete(w.watches, identity)
		}
	}
}

func (w *attentionWatches) watch(ctx context.Context, tab sessionTab) {
	for ctx.Err() == nil {
		_ = w.connect(ctx, tab, w.claim, w.hostApp(), func(event core.WorkerAttention) {
			select {
			case w.events <- attentionMessage{sessionID: tab.info.ID, event: event}:
			case <-ctx.Done():
			}
		})

		timer := time.NewTimer(discoveryInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
}

// terminalShowsNotifications reports whether the terminal shows an OSC 9
// notification that brings it to the front on a click: iTerm2, Ghostty,
// WezTerm and kitty. Inside tmux or screen the sequence does not reach the
// terminal, and other terminals, such as Terminal and the Claude desktop app,
// show nothing; there the service keeps its macOS notification.
func terminalShowsNotifications(getenv func(string) string) bool {
	if getenv("TMUX") != "" || getenv("STY") != "" {
		return false
	}
	switch getenv("TERM_PROGRAM") {
	case "iTerm.app", "ghostty", "WezTerm":
		return true
	}

	// kitty shows OSC 9 too (sw.kovidgoyal.net/kitty/desktop-notifications)
	// and identifies itself through TERM or its window ID.
	return getenv("TERM") == "xterm-kitty" || getenv("KITTY_WINDOW_ID") != ""
}

// attentionClaimMessage is the service's answer to this TUI's claim of an
// attention event: only a granted claim may reach the terminal.
type attentionClaimMessage struct {
	text    string
	granted bool
}

// attentionClaimTimeout bounds a claim; the service refuses claims after its
// own short window anyway.
const attentionClaimTimeout = 5 * time.Second

// noticeWorkerAttention selects a worker that waits for the user, as F3
// does, unless the user is typing a message. When the service asked this TUI
// to notify, it claims the event, and the returned command brings the
// service's answer: the terminal notification follows only a granted claim,
// so the user never gets it twice and never misses it.
func (m *model) noticeWorkerAttention(msg attentionMessage) tea.Cmd {
	label := msg.sessionID
	tabIndex := slices.IndexFunc(m.sessions, func(tab sessionTab) bool { return tab.info.ID == msg.sessionID })
	if tabIndex >= 0 {
		label = m.sessions[tabIndex].info.Label
	}

	text, ok := local.AttentionNotificationText(msg.event, label)
	if !ok {
		return nil
	}
	var claim tea.Cmd
	if msg.event.Notify && m.terminal != nil {
		claim = m.claimAttentionNotification(msg, text)
	}

	if tabIndex < 0 || m.typingMessage() {
		return claim
	}
	if !slices.ContainsFunc(m.sessions[tabIndex].snapshot().Workers, func(worker core.Worker) bool { return worker.ID == msg.event.WorkerID }) {
		return claim
	}

	m.switchSession(msg.sessionID)
	index := slices.IndexFunc(m.data.Workers, func(worker core.Worker) bool { return worker.ID == msg.event.WorkerID })
	if index < 0 {
		return claim
	}
	m.review, m.question, m.changes = nil, nil, nil
	m.selectWorker(index)
	return claim
}

// claimAttentionNotification asks the event's service to leave the
// notification to this TUI. A session the TUI no longer knows gets no claim,
// so its service shows the notification.
func (m model) claimAttentionNotification(msg attentionMessage, text string) tea.Cmd {
	// The repository scope can hide the session's tab; allTabs still has it.
	isEventSession := func(tab sessionTab) bool { return tab.info.ID == msg.sessionID }
	tabIndex, tabs := slices.IndexFunc(m.allTabs, isEventSession), m.allTabs
	if tabIndex < 0 {
		tabIndex, tabs = slices.IndexFunc(m.sessions, isEventSession), m.sessions
	}
	if tabIndex < 0 {
		return nil
	}

	tab, ctx, claim := tabs[tabIndex], m.ctx, m.claimAttention
	if claim == nil {
		claim = func(ctx context.Context, tab sessionTab, id string) (bool, error) {
			if tab.client == nil {
				return false, nil
			}
			return tab.client.ClaimAttention(ctx, id)
		}
	}
	return func() tea.Msg {
		claimContext, cancel := context.WithTimeout(ctx, attentionClaimTimeout)
		defer cancel()

		granted, err := claim(claimContext, tab, msg.event.ID)
		return attentionClaimMessage{text: text, granted: granted && err == nil}
	}
}

// showClaimedAttention writes the notification the service left to this TUI.
func (m model) showClaimedAttention(msg attentionClaimMessage) {
	if msg.granted && m.terminal != nil {
		writeTerminalNotification(m.terminal, msg.text)
	}
}

// typingMessage reports whether the selected worker's message input holds text.
func (m model) typingMessage() bool {
	if !m.hasSelectedWorker() {
		return false
	}
	return len(m.drafts[m.data.Workers[m.selected].ID].text) > 0
}

// writeTerminalNotification asks the terminal for a desktop notification with
// one OSC 9 sequence, the one iTerm2, Ghostty, WezTerm and kitty all show; a
// second sequence such as OSC 777 would show twice in Ghostty and WezTerm.
// Control characters cannot end the sequence early, and a semicolon cannot
// start another field, such as the ConEmu progress command "4;".
//
// Bubble Tea v1 has no command for raw output (tea.Raw arrived in v2), and
// tea.Printf prints nothing in the alternate screen, so the sequence goes to
// the terminal directly in one write. It moves no cursor and so cannot
// disturb a frame the renderer writes before or after it.
func writeTerminalNotification(terminal io.Writer, text string) {
	text = strings.Map(func(character rune) rune {
		switch {
		case unicode.IsControl(character):
			return ' '
		case character == ';':
			return ','
		default:
			return character
		}
	}, text)
	_, _ = io.WriteString(terminal, "\x1b]9;"+text+"\x07")
}
