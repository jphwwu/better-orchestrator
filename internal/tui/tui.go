package tui

import (
	"context"
	"fmt"
	"io"
	stdmaps "maps"
	"os"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

const (
	refreshInterval   = 150 * time.Millisecond
	discoveryInterval = time.Second
)

// sessionTab shows a running orchestrator service with the native subagents
// that belong to it. The shared tab shows subagents without a service too.
type sessionTab struct {
	socket     local.SocketIdentity
	process    local.SocketProcess
	info       local.SessionInfo
	client     *local.Client
	workers    int
	working    int
	approvals  int
	planLimits *core.PlanLimits
	data       core.Snapshot
	view       *local.SnapshotView
	subagents  []local.ClaudeSubagent
	// raw is the unscoped snapshot when a repository scope narrowed data.
	raw *core.Snapshot
	// hidden counts the idle workers of earlier runs that the scope left out.
	hidden int
}

// snapshot returns everything the session reported, before any scope.
func (t sessionTab) snapshot() core.Snapshot {
	if t.raw != nil {
		return *t.raw
	}
	return t.data
}

type model struct {
	// keys is the on-screen notation for Control shortcuts, chosen at startup.
	keys        keyNotation
	demo        *demoSession
	executable  string
	setupOffset int
	// closedWorkers is how many closed workers the archive holds in the
	// current scope, for the empty worker list.
	closedWorkers int
	// closedCount remembers when and for which live workers the archive was
	// last counted.
	closedCount     closedWorkerCount
	settings        *local.TUISettings
	settingsError   error
	settingsDialog  *settingsDialog
	pendingSettings []*settingsEdit

	// listProjection is set only on a temporary model for another tab’s rows.
	listProjection bool
	foldedSections map[workerSectionKey]bool
	focusedSection *workerSectionKey

	review             *approvalReview
	decisionOrigin     *decisionOrigin
	decisionInspection decisionInspection
	decisionExpired    string
	cleanup            *cleanupReview
	changes            *worktreeReview
	checkDifferences   map[string]conversationCheckTarget
	rename             *renameDialog
	restart            *restartDialog
	dismiss            *dismissDialog
	retrying           map[string]bool
	retryNotice        retryTarget
	modelPicker        *modelPicker
	modelNotice        string
	approvalError      string
	ctx                context.Context
	blurred            bool
	conversation       *conversationWatch
	// attention connects the TUI to every service so they leave worker
	// notifications to it; terminal receives the notification sequences.
	attention    *attentionWatches
	terminal     io.Writer
	client       *local.Client
	data         core.Snapshot
	liveView     *local.SnapshotView
	liveRefresh  liveRefresh
	frame        *terminalFrame
	historyCache *liveHistoryCache
	unchangedUI  bool
	err          error
	selected     int
	offset       int
	width        int
	height       int
	messageSession
	otherMessages  map[string]messageSession
	composerPaused bool

	githubPRSelections map[string]string

	closeConfirmation *closeConfirmation
	archive           *archiveView
	quotas            *quotasView
	// quotaReader answers the Quotas view in place of a session's client;
	// a test sets it.
	quotaReader quotaClient

	focusedGroups   map[string]toolGroupKey
	expandedGroups  map[toolGroupKey]bool
	expandedRefuted map[string]bool
	followGroup     bool
	historySections map[historySectionKey]historySectionMode
	historyAnchor   historyAnchor

	// clock fixes the time shown in the demo and in tests.
	clock func() time.Time

	// claimAttention replaces the attention claim at the event's service in
	// tests.
	claimAttention func(ctx context.Context, tab sessionTab, id string) (bool, error)

	// changeCounts holds the changed and untracked files per writing worker,
	// counted off the update loop. countLoads marks the counts under way, and
	// wasBusy remembers which workers had a request in progress, so the end of
	// a request starts a new count.
	changeCounts map[string]changeCount
	countLoads   map[string]bool
	wasBusy      map[string]bool

	// detail is the open worker detail view, which replaces the conversation
	// below the header.
	detail *workerDetail

	// help is the open key help, which replaces the main screen's body.
	help *keyHelp

	// compact is the layout of the main screen in this terminal.
	compact bool

	// inboxOpen shows the Inbox instead of the main screen.
	// inboxNeedsReading limits its table to the workers that need reading.
	inboxOpen         bool
	inboxNeedsReading bool

	// rawConversations holds the workers whose conversation shows the text as
	// it was written instead of rendered Markdown.
	rawConversations map[string]bool
	markdown         *markdownCache

	// scope limits the view to one repository until the user shows all of them.
	scope   *local.RepositoryScope
	showAll bool
	hidden  int
	// allTabs holds every discovered session before the scope is applied.
	allTabs []sessionTab

	// Discovery is incomplete when a candidate was inaccessible or did not answer.
	discoverIncomplete bool
	// Only a refresh for the selected session confirms that it is empty.
	sessionEmpty bool

	sessions           []sessionTab
	current            string
	requested          string
	discovered         bool
	discoverErr        error
	openOldest         bool
	tabSelections      map[string]sessionSelection
	selectedNative     string
	nativeConversation string
	selectionLost      bool

	question         *questionReview
	questionDrafts   map[questionTarget]*questionReview
	focusedResult    string
	readResults      map[string]bool
	readingResults   map[string]bool
	attentionVisited map[attentionVisit]bool
	attentionNotice  string
	// mouseFree is true while mouse capture is off, so that the terminal's own
	// text selection works. clipboard receives text copied from the TUI.
	mouseFree         bool
	clipboard         clipboardFunc
	announcedClosures map[string]bool
	closureNotices    []string
	nextClosureNotice time.Time
	// ignoreEnterUntil swallows an Enter meant for a dialog that closed itself.
	ignoreEnterUntil time.Time
}

type snapshotMessage struct {
	unchanged bool
	view      *local.SnapshotView
	sessionID string
	client    *local.Client
	data      core.Snapshot
	err       error
}

type sessionSelection struct {
	read     map[string]bool
	workerID string
	focus    workerListSelection
}

type discoveryMessage struct {
	sessions   []sessionTab
	ended      map[serviceIdentity]bool
	err        error
	incomplete bool
}

type refreshMessage struct{ tick uint64 }

type discoverMessage struct{}

// Run opens the TUI on running services and recent Claude sessions. An explicit
// sessionID opens a single tab at a time. A non-empty repository limits
// the view to the workers of that Git repository and its worktrees.
func Run(ctx context.Context, sessionID, repository string) error {
	var scope *local.RepositoryScope
	if repository != "" {
		resolved, err := local.ResolveRepositoryScope(repository)
		if err != nil {
			return fmt.Errorf("--repo %s: not a Git repository: %w", repository, err)
		}
		scope = &resolved
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	return runTerminal(startModel(ctx, sessionID, scope))
}

func runTerminal(initial model) error {
	_, err := terminalProgram(initial).Run()
	return err
}

func terminalProgram(initial model) *tea.Program {
	return tea.NewProgram(initial,
		tea.WithContext(initial.ctx), tea.WithAltScreen(), tea.WithMouseCellMotion(), tea.WithReportFocus(), tea.WithoutSignalHandler())
}

// startModel is the TUI as it starts: with the saved settings, on the screen
// that was open when the TUI last closed.
func startModel(ctx context.Context, sessionID string, scope *local.RepositoryScope) model {
	initial := newTerminalModel(ctx)
	initial.requested, initial.scope = sessionID, scope
	initial.executable = executable()
	initial.conversation = &conversationWatch{}
	initial.attention, initial.terminal = newAttentionWatches(terminalShowsNotifications(os.Getenv)), os.Stdout
	initial.frame = &terminalFrame{}
	initial.historyCache = &liveHistoryCache{}
	initial.loadSettings()
	initial.inboxOpen = initial.settings != nil && initial.settings.Screen == local.ScreenInbox
	initial.inboxNeedsReading = initial.settings != nil && initial.settings.InboxFilter == local.InboxNeedsReading
	return initial
}

func newTerminalModel(ctx context.Context) model {
	return model{
		keys: currentNotation(),
		ctx:  ctx, width: 80, height: 24,
		messageSession: newMessageSession(),
		focusedGroups:  make(map[string]toolGroupKey), expandedGroups: make(map[toolGroupKey]bool),
		markdown: newMarkdownCache(),
	}
}

func (m model) Init() tea.Cmd {
	if m.demo != nil {
		return nil
	}

	return tea.Batch(m.discoverCommand(), m.attention.listen())
}

func (m model) discoverCommand() tea.Cmd {
	// The command reads the saved service identities while Update can switch
	// tabs. The drafts and actions themselves stay on the update loop.
	m.otherMessages = stdmaps.Clone(m.otherMessages)
	return m.discover
}

func (m model) discover() tea.Msg {
	infos, rejected, err := local.SessionsForDiscovery()
	if err != nil {
		return discoveryMessage{err: err}
	}
	tabs := make([]sessionTab, len(infos))
	alive := make([]bool, len(infos))
	done := make(chan int, len(infos))
	for index, info := range infos {
		tabs[index] = sessionTab{info: info}
		go func() {
			defer func() { done <- index }()
			ctx, cancel := context.WithTimeout(m.ctx, time.Second)
			defer cancel()
			client, socket, err := local.DiscoveredClient(info)
			if err != nil {
				return
			}
			tabs[index].client, tabs[index].socket = client, socket
			var previous local.SnapshotView
			for _, old := range m.allTabs {
				if old.identity() == tabs[index].identity() && old.view != nil {
					previous = *old.view
					tabs[index].process = old.process
					break
				}
			}
			view, err := m.discoveryView(ctx, tabs[index], previous)
			if err != nil {
				return
			}
			if tabs[index].process == (local.SocketProcess{}) {
				tabs[index].process = local.DiscoveredSocketProcess(info, socket)
			}
			alive[index] = true
			tabs[index].view = &view
			snapshot := view.Data
			// Resolve repositories here so the update loop finds them cached.
			if m.scopeActive() {
				m.scopeSnapshot(snapshot)
			}
			tabs[index].data = snapshot
			tabs[index].workers = len(snapshot.Workers)
			tabs[index].planLimits = snapshot.PlanLimits
			for _, worker := range snapshot.Workers {
				switch worker.Status {
				case "awaiting approval":
					tabs[index].approvals++
				case "working", "queued":
					tabs[index].working++
				}
			}
		}()
	}
	for range infos {
		<-done
	}
	var live []sessionTab
	for index, tab := range tabs {
		if alive[index] {
			live = append(live, tab)
		}
	}
	now := time.Now()
	native, lifetime := m.claudeSessions(now)
	if m.scopeActive() {
		// Resolve the sessions' directories here so the update loop finds them cached.
		for _, session := range native {
			m.scope.ContainsDirectory(session.Directory)
		}
	}
	return discoveryMessage{
		sessions:   withClaudeSubagents(live, native, now, lifetime),
		ended:      m.endedMessageServices(live),
		incomplete: rejected > 0 || len(live) < len(infos),
	}
}

// claudeSessions reads the hook logs with the auto-close delay the TUI shows,
// off while the TUI has no preferences. While auto-close is off, a session
// without a service still leaves a day after its last event, so the lifetime is
// returned for withClaudeSubagents.
func (m model) claudeSessions(now time.Time) ([]local.ClaudeSubagentSession, time.Duration) {
	var delay time.Duration
	if m.settings != nil {
		delay = m.settings.AutoClose.Duration()
	}

	native, _ := local.ClaudeSubagentSessionsAt(now, delay)
	if delay > 0 {
		return native, 0
	}
	return native, nativeSessionLifetime
}

// Update handles a message, then follows the conversation the next frame
// shows.
func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	m.unchangedUI = false
	next, cmd := m.update(msg)
	updated := next.(model)
	// A refresh can move the selection under the user's fingers. Require
	// deliberate focus before accepting more text or a delivery key.
	before, after := m.refreshTarget(), updated.refreshTarget()
	if before.session != after.session || before.worker != after.worker {
		_, key := msg.(tea.KeyMsg)
		_, click := msg.(tea.MouseMsg)
		filterChanged := m.inboxNeedsReading != updated.inboxNeedsReading || m.scopeActive() != updated.scopeActive()
		if (key || click) && !filterChanged {
			updated.composerPaused = false
		} else if before.worker != "" && (len(m.drafts[before.worker].text) > 0 || len(updated.drafts[after.worker].text) > 0) {
			updated.composerPaused = true
		}
	}
	notice := updated.attentionNotice
	updated.showNextClosureNotice()
	if !updated.unchangedUI || updated.attentionNotice != notice {
		updated.reconcileAttentionNotice()
	}
	updated.unchangedUI = updated.unchangedUI && updated.attentionNotice == notice
	var refresh tea.Cmd
	if before != after && (updated.liveView != nil || m.liveRefresh.cancel != nil) {
		refresh = updated.startRefresh()
	}
	watch := updated.updateConversationWatch()
	return updated, tea.Batch(cmd, refresh, watch)
}

func (m model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.FocusMsg:
		m.blurred = false
	case tea.BlurMsg:
		m.blurred = true
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case discoveryMessage:
		m.discovered = true
		m.discoverErr = msg.err
		m.discoverIncomplete = msg.incomplete
		if msg.err == nil {
			m.forgetDeparted(msg.sessions, msg.ended)
			for _, tab := range msg.sessions {
				for _, old := range m.sessions {
					if old.identity() == tab.identity() {
						m.noticeClosedWorkers(old.data.Workers, tab.data)
					}
				}
			}
			m.allTabs = msg.sessions
			m.updateSessions(m.scopeTabs(msg.sessions))
			m.attention.update(m.ctx, msg.sessions)
		}
		next := tea.Tick(discoveryInterval, func(time.Time) tea.Msg { return discoverMessage{} })
		// Recount before returning m: the recount records its time in m.
		recount := m.recountClosedWorkers(msg.sessions, time.Now())
		return m, tea.Batch(next, recount)
	case discoverMessage:
		m.loadSettings()
		return m, m.discoverCommand()
	case snapshotMessage:
		return m.updateLiveSnapshot(msg)
	case changeCountMessage:
		m.finishChangeCount(msg)
	case refreshMessage:
		m.unchangedUI = true
		if msg.tick != m.liveRefresh.tick {
			return m, nil
		}
		refresh := m.startRefresh()
		return m, refresh
	case attentionMessage:
		claim := m.noticeWorkerAttention(msg)
		return m, tea.Batch(claim, m.attention.listen())
	case attentionClaimMessage:
		return m, m.showClaimedAttention(msg)
	case approvalAnswer:
		// A successful decision closes the review when the snapshot confirms it.
		if msg.err != nil && m.review != nil && m.review == msg.review {
			m.review = nil
			m.expireDecision("Approval failed")
			m.approvalError = clean(msg.err.Error())
		}
		return m, nil
	case questionAnswered:
		if m.question == msg.review && msg.err != nil {
			m.question.submitting, m.question.err = false, msg.err
		}
	case questionDeclined:
		if m.question == msg.review {
			if msg.err != nil {
				m.question.submitting, m.question.err = false, msg.err
			} else {
				m.question = nil
				m.expireDecision("Question declined")
			}
		}
	case resultReadMessage:
		if msg.service != (serviceIdentity{}) && msg.service != m.currentService() {
			return m, nil
		}
		delete(m.readingResults, msg.requestID)
		if msg.err == nil {
			m.rememberReadResult(msg.requestID)
		} else {
			m.attentionNotice = clean(msg.err.Error())
		}
	case worktreeChangesMessage:
		if m.changes != nil && m.changes.load == msg.load {
			m.changes.data, m.changes.inspection = msg.data, msg.inspection
			m.changes.err, m.changes.load = msg.err, nil
			if msg.err == nil {
				m.rememberChangeCount(m.changes.workerID, msg.data)
				m.rememberConversationCheckDifference(msg.inspection)
			}
		}
	case githubPRMessage:
		if m.changes != nil && m.changes.github.load == msg.load {
			review := &m.changes.github
			review.load, review.err = nil, msg.err
			if msg.err == nil {
				review.summary = msg.summary
			}
		}
	case cleanupPreviewMessage:
		if m.cleanup == msg.review {
			m.cleanup.preview, m.cleanup.err, m.cleanup.pending = msg.preview, msg.err, false
		}
	case sectionClosePreviewMessage:
		m.finishSectionClosePreview(msg)
	case cleanupResultMessage:
		refreshArchive := m.archive != nil && m.cleanup == msg.review && msg.err == nil
		m.finishCleanup(msg)
		if refreshArchive {
			cmd := m.refreshArchive()
			return m, cmd
		}
	case modelOptionsMessage:
		if m.modelPicker == msg.picker {
			m.modelPicker.load(msg.catalog, msg.err)
		}
	case retryMessage:
		m.finishRetry(msg)
	case restartResult:
		if m.restart == msg.dialog {
			if msg.err == nil {
				m.restart, m.modelNotice = nil, restartNotice
			} else {
				m.restart.pending, m.restart.err = false, msg.err
			}
		}
	case runningRestartMessage:
		m.finishRunningRestart(msg)
	case modelSavedMessage:
		if m.modelPicker == msg.picker {
			if msg.err == nil {
				m.modelNotice = "Model change queued"
				if m.modelPicker.restart {
					m.modelNotice = restartNotice
				}
				m.modelPicker = nil
			} else {
				m.modelPicker.saving, m.modelPicker.err = false, msg.err
			}
		}
	case copyResultMessage:
		m.finishCopy(msg)
	case canceledMessage:
		cmd := m.finishCancellation(msg)
		return m, cmd
	case workerClosedMessage:
		m.finishWorkerClose(msg)
		if msg.err == nil && m.archive != nil {
			cmd := m.refreshArchive()
			return m, cmd
		}
	case archiveLoaded:
		m.finishArchiveLoad(msg)
	case quotasLoaded:
		m.finishQuotasLoad(msg)
	case closedWorkersCounted:
		if msg.generation == m.closedCount.generation {
			m.closedWorkers = msg.count
		}
	case settingsSaved:
		cmd := m.finishSettingsSave(msg)
		return m, cmd
	case dismissResult:
		if m.dismiss == msg.dialog {
			if msg.err == nil {
				m.dismiss, m.attentionNotice = nil, "Finding dismissed"
			} else {
				m.dismiss.pending, m.dismiss.err = false, msg.err
			}
		}
	case renameResult:
		if m.rename == msg.dialog {
			if msg.err == nil {
				if m.rename.ownerID != "" {
					m.attentionNotice = "Conversation renamed to " + clean(msg.label)
				}
				m.rename = nil
			} else {
				m.rename.pending, m.rename.err = false, msg.err
			}
		}
	case submittedMessage:
		cmd := m.finishSubmission(msg)
		return m, cmd
	case tea.MouseMsg:
		if msg.Action == tea.MouseActionPress {
			m.openOldest = false
		}
		return m.mouse(msg)
	case tea.KeyMsg:
		m.openOldest = false
		return m.key(msg)
	}

	return m, nil
}

func (m *model) applySnapshot(data core.Snapshot) {
	defer m.reconcileRunningRestart()
	// Keep the selected worker when workers are added before it, and return
	// to the worker that was selected when the user last left this session.
	data, m.hidden = m.scopeSnapshot(data)
	previous := m.tabSelections[m.current].workerID
	hadSelection := m.hasSelectedWorker()
	var neighbours []string
	if m.selected < len(m.data.Workers) {
		previous = m.data.Workers[m.selected].ID
		if !slices.ContainsFunc(data.Workers, func(w core.Worker) bool { return w.ID == previous }) {
			neighbours = m.screenNeighbours()
		}
	}
	m.data = data
	m.reconcileConversationChecks()
	m.reconcileSendNow()
	m.clearUnavailableCloseConfirmation()
	m.selected = min(m.selected, max(0, len(m.data.Workers)-1))
	if index := slices.IndexFunc(m.data.Workers, func(w core.Worker) bool { return w.ID == previous }); previous != "" && index >= 0 {
		m.selected = index
		if hadSelection && m.showsSectionHeaders() {
			delete(m.foldedSections, m.sectionKey(index))
		}
	} else if index := m.firstWorkerOf(neighbours); previous != "" && index >= 0 {
		// The selected worker left: the one shown below it takes over.
		m.selected = index
	} else if previous == "" && m.selectedNative == "" && m.focusedSection == nil {
		for _, section := range m.workerSections() {
			if len(section.workers) > 0 {
				m.selected = section.workers[0].index
				break
			}
		}
	}
	m.reconcileWorkerSections()
	if m.changes != nil {
		if !m.hasSelectedWorker() {
			m.changes = nil
		} else if worker := m.data.Workers[m.selected]; worker.ID != m.changes.workerID || worker.Closed || worker.WorktreeRemoved {
			m.changes = nil
		} else {
			if worker.WorktreeHold != "" {
				m.changes.holdObserved = true
			}
			if m.changes.checkTarget != m.conversationCheckTarget(worker) {
				m.changes.checkTarget = conversationCheckTarget{}
			}
		}
	}
	if m.changes == nil && m.decisionInspection.back == decisionDiff {
		m.decisionInspection.back = decisionForm
	}
	if m.changes == nil && m.decisionInspection.view == decisionDiff {
		m.backFromDecisionInspection()
	}
	if m.review != nil && !m.approvalStillPending() {
		notice := "Approval no longer pending"
		if m.review.submitting {
			notice = "Approval review ended"
		}
		m.review = nil
		m.expireDecision(notice)
	}
	m.refreshQuestion()
}

func (m *model) updateSessions(tabs []sessionTab) {
	m.sessions = tabs
	if tab, ok := m.currentTab(); ok {
		m.observeMessageService(tab)
		if (m.client == nil) != (tab.client == nil) {
			m.clearConversationChecks()
			m.client, m.err, m.liveView = tab.client, nil, tab.view
			m.sessionEmpty = false
			m.modelPicker, m.rename, m.dismiss = nil, nil, nil
			if m.archive == nil {
				m.cleanup = nil
			}

			m.applySnapshot(tab.data)
		}

		if m.selectedNative != "" && !slices.ContainsFunc(tab.subagents, func(agent local.ClaudeSubagent) bool {
			return agent.ID == m.selectedNative && agent.ConversationID == m.nativeConversation
		}) {
			m.selectedNative, m.offset = "", 0
			m.selectionLost = true
			m.reconcileWorkerSections()
		}

		return
	}
	lost := m.selectionLost
	defer func() {
		if lost {
			m.selectionLost = true
			m.focusedSection, m.selectedNative = nil, ""
		}
	}()
	if m.requested != "" {
		if slices.ContainsFunc(tabs, func(tab sessionTab) bool { return tab.info.ID == m.requested }) {
			m.switchSession(m.requested)
		} else {
			m.switchSession("")
		}
		return
	}
	if len(tabs) == 0 {
		m.switchSession("")
		return
	}
	if !m.inboxShown() && m.workerGrouping() == local.GroupByConversation {
		for _, tab := range tabs {
			if len(tab.data.Workers) > 0 || len(tab.subagents) > 0 {
				m.switchSession(tab.info.ID)
				return
			}
		}
	}
	m.switchSession(tabs[0].info.ID)
}

func (m *model) switchSession(id string) {
	if id == m.current {
		return
	}
	if m.question != nil || m.review != nil {
		m.decisionExpired = "Session changed during a decision"
	}
	if m.current != "" && !m.selectionLost {
		selection := sessionSelection{focus: m.currentListSelection(), read: m.readResults}
		if m.selected < len(m.data.Workers) {
			selection.workerID = m.data.Workers[m.selected].ID
		}
		if m.tabSelections == nil {
			m.tabSelections = make(map[string]sessionSelection)
		}
		m.tabSelections[m.current] = selection
	}
	if m.client != nil || m.tabSelections[id].read != nil {
		m.readResults = m.tabSelections[id].read
	}
	m.readingResults = nil
	m.changeCounts, m.countLoads, m.wasBusy = nil, nil, nil
	m.selectionLost = false
	m.switchMessages(id)
	m.current, m.client, m.err, m.liveView = id, nil, nil, nil
	m.sessionEmpty = false
	m.clearConversationChecks()
	m.setupOffset = 0
	m.data, m.selected, m.offset, m.hidden = core.Snapshot{}, 0, 0, 0
	m.selectedNative = ""
	m.focusedSection = nil
	m.review, m.rename, m.restart, m.dismiss, m.approvalError = nil, nil, nil, nil, ""
	if m.archive == nil {
		m.cleanup = nil
	}
	m.modelPicker, m.modelNotice = nil, ""
	m.question, m.focusedResult = nil, ""
	m.changes, m.detail = nil, nil
	m.decisionOrigin = nil
	m.clearDecisionInspection()
	m.closeConfirmation = nil
	m.openOldest = false
	for _, tab := range m.sessions {
		if tab.info.ID == id {
			m.client, m.liveView = tab.client, tab.view
			focus := m.tabSelections[id].focus
			switch focus.kind {
			case sectionRow:
				m.focusedSection = &focus.section
			case subagentRow:
				if slices.ContainsFunc(tab.subagents, func(agent local.ClaudeSubagent) bool {
					return agent.ID == focus.id && agent.ConversationID == focus.conversationID
				}) {
					m.selectedNative, m.nativeConversation = focus.id, focus.conversationID
				}
			}
			m.applySnapshot(tab.snapshot())
			// Pin the implicit first selection of a hook-only tab before a
			// different conversation can take its place on the next discovery.
			if agent, ok := m.selectedClaudeSubagent(); ok {
				m.selectedNative, m.nativeConversation = agent.ID, agent.ConversationID
			}
			break
		}
	}
}

func (m model) currentTab() (sessionTab, bool) {
	for _, tab := range m.sessions {
		if tab.info.ID == m.current {
			return tab, true
		}
	}
	return sessionTab{}, false
}

func (m model) otherSessionApprovals() bool {
	return slices.ContainsFunc(m.sessions, func(tab sessionTab) bool { return tab.info.ID != m.current && tab.approvals > 0 })
}

// earlyKeyActions are the keys that work in every view except the cleanup
// review, where only attention and the archive stay reachable.
var earlyKeyActions = map[tea.KeyType]string{
	tea.KeyF1: "close-worker", tea.KeyF2: "worker-layout", tea.KeyF3: "attention",
	tea.KeyF11: "archive", tea.KeyCtrlY: "archive", tea.KeyCtrlK: "cancel", tea.KeyCtrlA: "quotas",
}

// mainKeyActions are the keys of the main screen. The key help lists every one
// of them, and a test keeps both in step.
var mainKeyActions = map[string]string{
	"f12": "scope", "f4": "review", "ctrl+r": "retry", "f5": "oldest", "f6": "cleanup", "f7": "rename", "f8": "model-picker", "f9": "settings", "f10": "changes", "ctrl+c": "quit",
	"up": "up", "down": "down", "pgup": "pgup", "pgdown": "pgdown",
	// left and right only run these while a section header is focused; with a
	// worker selected they move the draft cursor.
	"left": "section-fold", "right": "section-unfold",
	"ctrl+p": "group-prev", "ctrl+n": "group-next", "ctrl+o": "toggle-group", "ctrl+g": "fold", "ctrl+t": "toggle-raw",
	"ctrl+e": "details", "ctrl+l": "inbox", "ctrl+x": "close-failed", "alt+x": "close-finished", "ctrl+w": "copy-reply",
	"alt+d": "dismiss-finding", "alt+h": "help", "alt+v": "toggle-compact",
	"alt+1": "history-prompt", "alt+2": "history-timeline", "alt+3": "history-reasoning", "alt+4": "history-reply",
	// ctrl+q is handled first in key(), in every view; the entry is here so
	// that the help lists it and its click runs the action.
	"ctrl+q": "mouse",
	"alt+up": "group-prev", "alt+down": "group-next", "alt+enter": "toggle-group",
	"tab": "next-session", "shift+tab": "previous-session",
	// Interrupt & send is not on Ctrl+J: that is a bare line feed, which
	// Shift+Enter mappings and pastes can produce. A Mac terminal types a
	// character for Option unless it sends Option as Meta, so both deliveries
	// also have a Control key.
	"ctrl+b": "interrupt-send", "alt+i": "interrupt-send",
	"ctrl+s": "send-now", "alt+n": "send-now",
}

func (m model) key(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.Paste && msg.Type != tea.KeyRunes && msg.Type != tea.KeySpace {
		return m, nil
	}
	if msg.String() == "ctrl+q" && !msg.Paste {
		return m.toggleMouse()
	}

	if msg.Type == tea.KeyEnter && m.now().Before(m.ignoreEnterUntil) {
		return m, nil
	}

	if m.help != nil {
		return m.helpKey(msg)
	}

	if m.closeConfirmation != nil {
		return m.closeConfirmationKey(msg)
	}
	if m.archive != nil && m.cleanup != nil {
		return m.cleanupKey(msg)
	}
	if m.archive != nil {
		actions := map[string]string{
			"f11": "archive", "ctrl+y": "archive", "esc": "esc", "ctrl+c": "quit", "enter": "archive-open",
			"f6": "cleanup",
			"up": "up", "down": "down", "pgup": "pgup", "pgdown": "pgdown",
			"ctrl+u": "pgup", "ctrl+d": "pgdown",
			"ctrl+p": "group-prev", "ctrl+n": "group-next", "ctrl+o": "toggle-group", "ctrl+t": "toggle-raw",
			"alt+1": "history-prompt", "alt+2": "history-timeline", "alt+3": "history-reasoning", "alt+4": "history-reply",
		}
		return m.archiveAction(actions[msg.String()])
	}
	if m.quotas != nil {
		return m.quotasKey(msg)
	}
	if m.settingsDialog != nil {
		return m.settingsKey(msg)
	}

	if m.modelPicker != nil {
		actions := map[string]string{"ctrl+c": "quit", "esc": "esc", "up": "up", "down": "down",
			"left": "left", "right": "right", "enter": "apply-model", "ctrl+r": "restart-running"}
		return m.modelPickerAction(actions[msg.String()])
	}

	m.modelNotice, m.attentionNotice = "", ""
	if m.rename != nil {
		return m.renameKey(msg)
	}
	if m.restart != nil {
		return m.restartKey(msg)
	}
	if m.dismiss != nil {
		return m.dismissKey(msg)
	}

	key := msg.String()
	if key == "alt+h" && !msg.Paste {
		return m.trigger("help")
	}
	if key == "esc" && m.decisionExpired != "" && m.question == nil && m.review == nil && m.changes == nil {
		m.decisionExpired = ""
		m.composerPaused = false
		return m, nil
	}
	switch key {
	case "ctrl+u":
		key = "pgup"
	case "ctrl+d":
		key = "pgdown"
	}

	if m.decisionInspecting() {
		if key == "?" && !msg.Paste {
			return m.trigger("help")
		}
		return m.trigger(map[string]string{"esc": "esc", "ctrl+c": "quit", "f6": "decision-check", "f10": "decision-diff",
			"up": "up", "down": "down", "pgup": "pgup", "pgdown": "pgdown"}[key])
	}
	if m.question != nil || m.review != nil {
		switch key {
		case "f6":
			return m.trigger("decision-check")
		case "f10":
			return m.trigger("decision-diff")
		}
	}
	if action, ok := earlyKeyActions[msg.Type]; ok && (m.cleanup == nil || action == "attention" || action == "archive") {
		return m.trigger(action)
	}
	if m.changes != nil {
		return m.worktreeChangesKey(key, msg)
	}
	if m.cleanup != nil {
		return m.cleanupKey(msg)
	}
	if m.question != nil {
		return m.questionKey(msg)
	}
	if m.review != nil {
		switch key {
		case "ctrl+c":
			return m.trigger("quit")
		case "esc":
			return m.trigger("esc")
		case "pgup", "up":
			return m.trigger("pgup")
		case "pgdown", "down":
			return m.trigger("pgdown")
		case "a", "d", "w", "r":
			if msg.Paste {
				return m, nil
			}
			return m.trigger(map[string]string{"a": core.DecisionAllow, "d": core.DecisionDeny, "w": core.DecisionAllowForWorker, "r": core.DecisionTrustRepository}[key])
		}
		return m, nil
	}

	if key == "esc" && !msg.Paste && m.composerPaused {
		m.composerPaused = false
		return m, nil
	}
	if key == "ctrl+p" && !msg.Paste && m.setupShown() {
		preview := m.directPreviewLines()
		return m, m.copyText(directPreviewLabel, preview[0]+"; "+strings.Join(preview[1:], " "))
	}
	if m.inboxShown() {
		return m.inboxKey(key, msg)
	}

	if key == "esc" && m.detail != nil && !m.compactShown() {
		m.detail = nil
		return m, nil
	}

	if key == "?" && m.helpMayOpen(msg) {
		return m.trigger("help")
	}
	if m.compactShown() {
		if !msg.Paste {
			return m.trigger(mainKeyActions[key])
		}
		return m, nil
	}
	// Ctrl+U, which terminals send for Command+Backspace, deletes the start
	// of a message being typed; otherwise, and while the worker details are
	// open, it scrolls.
	if msg.Type == tea.KeyCtrlU && !m.detailOpen() && m.hasSelectedWorker() {
		workerID := m.data.Workers[m.selected].ID
		if draft := m.drafts[workerID]; len(draft.text) > 0 && !draft.pending && !m.closingWorkers[workerID] {
			return m, m.editDraft(msg)
		}
	}
	if action, ok := mainKeyActions[key]; ok && (m.focusedSection != nil || (key != "left" && key != "right")) {
		return m.trigger(action)
	}
	if !m.hasSelectedWorker() {
		return m, nil
	}

	cmd := m.editDraft(msg)
	return m, cmd
}

// trigger runs an action from the keyboard or a mouse click.
func (m model) trigger(action string) (tea.Model, tea.Cmd) {
	if action == "mouse" {
		return m.toggleMouse()
	}

	if m.help != nil {
		return m.helpAction(action)
	}
	if m.closeConfirmation != nil {
		return m.closeConfirmationAction(action)
	}
	if m.archive != nil && m.cleanup != nil {
		return m.updateCleanup(action)
	}
	if m.archive != nil {
		return m.archiveAction(action)
	}
	if m.quotas != nil {
		return m.quotasAction(action)
	}
	if m.settingsDialog != nil {
		return m.updateSettings(action)
	}

	if m.rename != nil {
		return m.updateRename(action)
	}
	if m.restart != nil {
		return m.updateRestart(action)
	}
	if m.dismiss != nil {
		return m.updateDismiss(action)
	}

	m.attentionNotice = ""
	if m.demo != nil && demoNeedsService(action) {
		m.attentionNotice = demoActionNotice
		return m, nil
	}
	if action == "help" {
		m.openHelp()
		return m, nil
	}
	if m.decisionInspecting() ||
		((m.question != nil || m.review != nil) && (action == "decision-check" || action == "decision-diff")) {
		if (m.question != nil && m.question.submitting) || (m.review != nil && m.review.submitting) {
			return m, nil
		}
		return m.decisionInspectionAction(action)
	}

	if id, ok := strings.CutPrefix(action, "session:"); ok {
		// A decision or removal in flight keeps its dialog open.
		if id != m.current && (m.review == nil || !m.review.submitting) && (m.cleanup == nil || !m.cleanup.pending) &&
			(m.modelPicker == nil || !m.modelPicker.saving) && (m.question == nil || !m.question.submitting) {
			m.preserveQuestionDraft()
			m.switchSession(id)
		}
		return m, nil
	}

	if m.modelPicker != nil {
		return m.modelPickerAction(action)
	}

	if action == "archive" {
		cmd := m.openArchive()
		return m, cmd
	}
	if action == "quotas" {
		cmd := m.openQuotas()
		return m, cmd
	}
	if m.cleanup != nil {
		return m.updateCleanup(action)
	}
	if action == "toggle-compact" {
		if !m.inboxOpen && m.changes == nil && m.question == nil && m.review == nil && !m.setupShown() {
			m.compact = !m.compact
		}
		return m, nil
	}
	if m.compactShown() {
		if _, historyAction := sectionActions[action]; historyAction {
			return m, nil
		}
		switch action {
		case "send", "send-now", "interrupt-send", "group-prev", "group-next", "toggle-group", "toggle-raw":
			return m, nil
		case "fold":
			action = "fold-section"
		case "pgup", "pgdown":
			step := max(1, (m.geometry().workers.h-2)/workerEntryRows)
			if action == "pgup" {
				step = -step
			}
			m.moveListSelection(step)
			return m, nil
		}
	}
	if action == "worker-layout" {
		cmd := m.toggleWorkerLayout()
		return m, cmd
	}

	if action == "attention" {
		cmd := m.jumpToAttention()
		return m, cmd
	}
	if m.setupShown() {
		switch action {
		case "copy-reply":
			return m, m.copyText("Claude Code command", m.claudeRegistration())
		case "up", "inbox-up":
			m.scrollSetup(-1)
			return m, nil
		case "down", "inbox-down":
			m.scrollSetup(1)
			return m, nil
		case "pgup":
			m.scrollSetup(-setupPageSize(m.geometry().body))
			return m, nil
		case "pgdown":
			m.scrollSetup(setupPageSize(m.geometry().body))
			return m, nil
		}
	}
	if action == "inbox" || strings.HasPrefix(action, "inbox-") {
		if m.review != nil || m.question != nil {
			return m, nil
		}
		return m.inboxAction(action)
	}
	if action == "rename" && m.focusedSection != nil {
		// A section header has no worker; F7 renames its conversation.
		m.openConversationRename()
		return m, nil
	}
	if !m.hasSelectedWorker() {
		switch action {
		case "cancel", "review", "model-picker", "changes", "test-source",
			"cleanup", "rename", "send", "interrupt-send", "send-now", "group-prev", "group-next", "toggle-group", "toggle-raw", "details", "copy-reply", "dismiss-finding":
			return m, nil
		case "oldest":
			if _, ok := m.selectedClaudeSubagent(); ok {
				return m, nil
			}
		}
	}

	if action == "close-worker" {
		cmd := m.confirmClose(m.client)
		return m, cmd
	}
	if action == "close-failed" || action == "close-finished" {
		if _, native := m.selectedClaudeSubagent(); native || m.selectionLost {
			return m, nil
		}
		selection := closeFailedWorkers
		if action == "close-finished" {
			selection = closeFinishedWorkers
		}
		cmd := m.confirmBulkClose(m.client, selection)
		return m, cmd
	}
	if m.question != nil && action != "cancel" && action != "quit" {
		return m.questionAction(action)
	}
	if m.review != nil && action != "cancel" && action != "quit" {
		return m.updateReview(action)
	}
	if m.conversationLoading() && m.actionNeedsConversation(action) {
		m.attentionNotice = loadingConversation
		return m, nil
	}
	if section, ok := sectionActions[action]; ok {
		if m.hasSelectedWorker() && !m.detailOpen() {
			area := m.historyArea()
			lines := m.historyLines(area.w)
			if key, row := m.toggleVisibleHistorySection(section, lines, m.historyStart(lines), area.h); key.request != "" {
				after := m.historyLines(area.w)
				m.keepHistoryLine(after, after.sectionIndex(key), row)
			}
		}
		return m, nil
	}

	switch action {
	case "quit":
		return m, tea.Quit
	case "cancel":
		cmd := m.askCancelSelected()
		return m, cmd
	case "review":
		if _, requestID, a := m.oldestPendingApproval(m.data.Workers[m.selected : m.selected+1]); a.ID != "" {
			m.openApproval(m.selected, requestID, a)
		} else if question, ok := m.selectedQuestion(); ok {
			m.openQuestion(question.requestID, question.id)
		}
	case "oldest":
		if !m.openOldestApproval() {
			for _, tab := range m.sessions {
				if tab.info.ID != m.current && tab.approvals > 0 {
					m.switchSession(tab.info.ID)
					m.openOldest = !m.openOldestApproval()
					break
				}
			}
		}
	case "scope":
		m.toggleScope()
	case "settings":
		m.openSettings()
	case "model-picker":
		cmd := m.openModelPicker()
		return m, cmd
	case "changes":
		cmd := m.openWorktreeChanges()
		return m, cmd
	case "details":
		if m.compactShown() {
			m.compact = false
			if !m.detailOpen() {
				m.toggleDetail()
			}
		} else {
			m.toggleDetail()
		}
	case "close-changes":
		m.changes = nil
	case "test-source":
		m.jumpToTestSource()
	case "cleanup":
		cmd := m.openCleanup()
		return m, cmd
	case "rename":
		m.openRename()
	case "dismiss-finding":
		m.openDismiss()
	case "retry":
		cmd := m.retrySelected()
		return m, cmd
	case "send":
		if len(m.data.Workers) > 0 {
			cmd := m.editDraft(tea.KeyMsg{Type: tea.KeyEnter})
			return m, cmd
		}
	case "interrupt-send":
		m.askInterrupt(m.data.Workers[m.selected])
		return m, nil
	case "send-now":
		cmd := m.sendDraft(m.data.Workers[m.selected].ID, core.DeliveryNow)
		return m, cmd
	case "up":
		m.moveListSelection(-1)
	case "down":
		m.moveListSelection(1)
	case "pgup":
		m.scrollPane(-1)
	case "pgdown":
		m.scrollPane(1)
	case "group-prev":
		m.focusGroup(-1)
	case "group-next":
		m.focusGroup(1)
	case "toggle-group":
		m.toggleGroup()
	case "toggle-raw":
		m.toggleRaw(m.data.Workers[m.selected].ID)
	case "copy-reply":
		cmd := m.copyLastReply()
		return m, cmd
	case "fold":
		if m.toggleRefutedFindings() {
			return m, nil
		}
		fallthrough
	case "fold-section", "section-toggle":
		m.toggleSelectedSection()
	case "section-fold", "section-unfold":
		m.setFocusedSectionFolded(action == "section-fold")
	case "next-session", "previous-session":
		if len(m.sessions) > 1 && (m.review == nil || !m.review.submitting) {
			index := slices.IndexFunc(m.sessions, func(tab sessionTab) bool { return tab.info.ID == m.current })
			step := 1
			if action == "previous-session" {
				step = len(m.sessions) - 1
			}
			m.switchSession(m.sessions[(index+step)%len(m.sessions)].info.ID)
		}
	}
	return m, nil
}

func (m *model) selectWorker(index int) {
	if len(m.data.Workers) == 0 {
		return
	}

	m.selectionLost = false
	selected := min(max(index, 0), len(m.data.Workers)-1)
	if m.showsSectionHeaders() {
		delete(m.foldedSections, m.sectionKey(selected))
	}
	if selected != m.selected || m.selectedNative != "" || m.focusedSection != nil {
		m.detail = nil
		m.selected = selected
		m.selectedNative = ""
		m.focusedSection = nil
		m.focusedResult = ""
		m.changes = nil
		m.offset = 0
		m.followGroup = true
	}
}

func (m model) renderFrame() string {
	s := m.theme()

	width, height := max(1, m.width), max(1, m.height)
	var body []string
	g := m.geometry()
	switch {
	case m.help != nil:
		body = s.box("All keys", m.helpBody(), g.body.w, g.body.h, true)
	case m.closeConfirmation != nil:
		body = s.box(m.closeConfirmationTitle(), m.closeConfirmationLines(max(1, g.body.w-4)), g.body.w, g.body.h, true)
	case m.archive != nil && m.cleanup == nil:
		body = s.box(m.archiveTitle(), m.archiveBody(), g.body.w, g.body.h, true)
	case m.quotas != nil:
		body = s.box("Account quotas", m.quotasBody(), g.body.w, g.body.h, true)
	case m.settingsDialog != nil:
		body = s.box("Settings", m.settingsLines(g.body.w-4, g.body.h-2), g.body.w, g.body.h, true)
	case m.modelPicker != nil:
		title := "Worker model"
		if m.modelPicker.restart {
			title = "Restart failed request"
		}
		body = s.box(title, m.modelPickerLines(), g.body.w, g.body.h, true)
	case m.rename != nil:
		title := "Rename worker"
		if m.rename.ownerID != "" {
			title = "Rename conversation"
		}
		body = s.box(title, m.rename.lines(s, g.body.w-4, g.body.h-2, m.keys), g.body.w, g.body.h, true)
	case m.restart != nil:
		body = s.box(m.restart.title(), m.restartLines(g.body.w-4), g.body.w, g.body.h, true)
	case m.dismiss != nil:
		body = s.box("Dismiss review finding", m.dismiss.lines(s, g.body.w-4), g.body.w, g.body.h, true)
	case m.cleanup != nil:
		body = s.box("Review worktree cleanup", m.visible(m.cleanupLines(), m.cleanup.offset), g.body.w, g.body.h, true)
	case m.decisionInspection.view == decisionCheck:
		body = s.box(m.decisionTitle("Check", g.body.w), m.visible(m.decisionCheckLines(), m.decisionInspection.checkOffset), g.body.w, g.body.h, true)
	case m.decisionInspection.view == decisionDiff:
		body = s.box(m.decisionTitle("Worktree changes", g.body.w), m.visibleWorktreeChanges(g.body), g.body.w, g.body.h, true)
	case m.question != nil:
		body = s.box(m.questionTitle(g.body.w), m.questionBody(), g.body.w, g.body.h, true)
	case m.review != nil:
		body = s.box(m.decisionTitle("Review approval", g.body.w), m.visible(m.reviewLines(), m.review.offset), g.body.w, g.body.h, true)
	case m.discoverErr != nil:
		body = s.box("Better Orchestrator", wrapStyled(clean(m.discoverErr.Error()), g.body.w-4, s.failure), g.body.w, g.body.h, true)
	case !m.discovered:
		body = s.box("Better Orchestrator", []string{s.muted.Render(spinner() + " Looking for sessions…")}, g.body.w, g.body.h, true)
	case m.setupShown():
		body = s.box("Better Orchestrator", m.visibleSetup(g.body), g.body.w, g.body.h, true)
	case m.current == "" && m.requested != "":
		body = s.box("Session only", wrapStyled("Waiting for session "+oneLine(m.requested), g.body.w-4, s.muted), g.body.w, g.body.h, true)
	case m.current == "" && m.discoverIncomplete:
		body = s.box("Better Orchestrator", wrapStyled("Could not reach every session; retrying.", g.body.w-4, s.muted), g.body.w, g.body.h, true)
	case m.current == "":
		body = s.box("Better Orchestrator", wrapStyled(emptyScopeHint, g.body.w-4, s.muted), g.body.w, g.body.h, true)
	case m.err != nil && !m.combinedConversations():
		// The TUI polls the session again on its own; workers keep running meanwhile.
		notice := "Lost the connection to this session; retrying. Workers keep running."
		lines := append(wrapStyled(notice, g.body.w-4, s.muted), wrapStyled(clean(m.err.Error()), g.body.w-4, s.failure)...)
		body = s.box("Better Orchestrator", lines, g.body.w, g.body.h, true)
	case m.inboxShown():
		body = append(m.inboxTop(g.body.w, g.body.h).lines, m.historyFrame(g.history)...)
	case g.compact:
		body = m.workerListFrame(g)
		if g.preview.h > 0 {
			body = append(body, m.compactTaskPreview(g.preview)...)
		}
	default:
		workers := m.workerListFrame(g)
		var history []string
		if m.err != nil {
			history = s.box("Session unavailable", wrapStyled("Lost the connection to this session. Retrying…", g.history.w-4, s.failure), g.history.w, g.history.h, true)
		} else if m.changes != nil {
			history = s.box("Worktree changes · "+m.data.Workers[m.selected].DisplayName(), m.visibleWorktreeChanges(g.history), g.history.w, g.history.h, true)
		} else {
			history = m.historyFrame(g.history)
		}
		if g.narrow {
			body = append(workers, history...)
		} else {
			body = joinColumns(workers, history)
		}
	}

	lines := append([]string{m.header()}, m.headerStatusLines()...)
	lines = append(lines, body...)
	footer := m.footer()
	footerStart := height - len(footer)
	for len(lines) < footerStart {
		lines = append(lines, "")
	}
	lines = append(lines[:footerStart], footer...)
	for index, line := range lines {
		lines[index] = s.paintBase(ansi.Truncate(line, width, ""), width)
	}
	return strings.Join(lines, "\n")
}

func (m model) workerListFrame(g geometry) []string {
	s := m.theme()
	w, h := g.workers.w, g.workers.h
	prefix := ""
	if g.compact {
		prefix = "Compact · "
	}
	title := prefix + m.workersTitle(boxTitleRoom(w)-lipgloss.Width(prefix))
	workers := s.box(title, m.workerList(w-4, g), w, h, g.compact)
	if len(m.data.Workers) > 0 && len(workers) > 0 {
		controls := s.renderBar(m.workerListControls(w-4), w-4, "")
		workers[len(workers)-1] = s.border.Render("╰─") + controls + s.border.Render("─╯")
	}
	return workers
}

func executable() string {
	path, err := os.Executable()
	if err != nil {
		return "better-orchestrator"
	}
	return path
}

func (m model) visible(lines []string, offset int) []string {
	start := min(offset, max(0, len(lines)-m.reviewHeight()))
	end := min(len(lines), start+m.reviewHeight())
	return lines[start:end]
}

// historyFrame is the conversation box. Above a selected worker's conversation
// the title is the one-line header.
func (m model) historyFrame(area rect) []string {
	s := m.theme()

	if m.hasSelectedWorker() {
		header := m.conversationHeader(m.data.Workers[m.selected], area.w-4)
		return s.framed(header, m.historyBody(), area.w, area.h, true)
	}

	return s.box(m.historyTitle(), m.historyBody(), area.w, area.h, true)
}

func (m model) historyTitle() string {
	if _, ok := m.selectedClaudeSubagent(); ok {
		return "Claude subagent"
	}

	if !m.hasSelectedWorker() {
		return "Conversation"
	}
	worker := m.data.Workers[m.selected]
	return worker.DisplayName() + " · " + worker.Role
}

func (m model) historyBody() []string {
	area, status := m.historyLayout()
	var body []string
	if m.detailOpen() {
		body = m.detailBody(area.w, area.h)
		for len(body) < area.h {
			body = append(body, "")
		}
	} else {
		body = m.historyViewport(area)
	}
	if !m.hasSelectedWorker() {
		return body
	}

	// Use the divider's row so current activity never consumes history space.
	body = append(body, m.conversationActivity(m.data.Workers[m.selected], area.w))
	body = append(body, strings.Split(m.composer(area.w), "\n")...)
	return append(status, body...)
}

func (m model) historyViewport(area rect) []string {
	s := m.theme()
	lines := m.historyLines(area.w)
	start := m.historyStart(lines)
	end := min(len(lines.text), start+area.h)
	body := slices.Clone(lines.text[start:end])
	if len(body) == 0 && !m.hasSelectedWorker() {
		return body
	}
	for len(body) < area.h {
		body = append(body, "")
	}
	if start > 0 {
		body[0] = fit(body[0], max(0, area.w-2)) + s.muted.Render(" ↑")
	}
	if end < len(lines.text) {
		body[len(body)-1] = fit(body[len(body)-1], max(0, area.w-2)) + s.muted.Render(" ↓")
	}
	return body
}

func (m model) conversationActivity(worker core.Worker, width int) string {
	s := m.theme()
	status := m.conversationStatus(worker)
	if activity := workerActivity(worker); activity != "" {
		status += s.muted.Render(" · " + activity)
	}
	if m.rawConversations[worker.ID] {
		status += s.muted.Render(" · raw text · " + m.keys.ctrl("T") + " renders")
	}
	return fit(status, width)
}

// lineTarget is what a click on a history line acts on.
type lineTarget struct {
	group           toolGroupKey
	approval        bool
	pendingQuestion string
	requestID       string
	resultID        string
	section         historySectionKey
	sectionButton   bool
	preview         bool
	reasoningItem   toolGroupKey
}

type historyView struct {
	text    []string
	targets []lineTarget
	focused int
	section historySectionKey
	preview bool
}

func (h *historyView) add(target lineTarget, lines ...string) {
	target.section = h.section
	h.text = append(h.text, lines...)
	for range lines {
		h.targets = append(h.targets, target)
	}
}

// A grant never lets Codex run a command outside its sandbox: Better
// Orchestrator declines the escalation and the worker runs the command again
// inside the sandbox. The conversation says so instead of "declined".
const (
	codexSandboxRerun     = "rerun in Codex sandbox"
	codexSandboxRerunNote = "Not run outside the sandbox. The worker runs it again inside the Codex sandbox, " +
		"where it can still fail without network, sockets or paths outside the worktree."
)

func isGrantedCodexEscalation(runtime core.Runtime, approval core.Approval) bool {
	return (runtime == core.RuntimeCodex || runtime == "") &&
		approval.Kind == "command" && approval.State == "allowed" && approval.Reason != ""
}

func (m model) renderHistory(width int) historyView {
	s := m.theme()

	view := historyView{focused: -1}
	if m.selectionLost {
		view.add(lineTarget{}, wrapStyled("Selection cleared. The session or agent changed.", width, s.warning)...)
		view.add(lineTarget{}, wrapStyled("Press ↓ or click an agent to select it.", width, s.text)...)
		return view
	}
	if agent, ok := m.selectedClaudeSubagent(); ok {
		view.add(lineTarget{}, m.claudeSubagentDetails(agent, width)...)
		return view
	}

	if !m.hasSelectedWorker() {
		view.add(lineTarget{}, s.muted.Render("Select a worker to see its conversation."))
		return view
	}

	worker := m.data.Workers[m.selected]
	if m.archive == nil && m.liveView != nil && !m.liveView.HasConversation(worker.ID) {
		view.add(lineTarget{}, s.muted.Render(loadingConversation))
		return view
	}
	roots, raw := workerMarkdownRoots(worker), m.rawConversations[worker.ID]
	focus, _ := m.focusedKey(worker)
	if m.archive != nil {
		view.add(lineTarget{}, m.conversationActivity(worker, width))
	}
	if m.archive != nil && worker.ClosedBy != "" {
		view.add(lineTarget{}, wrapStyled("Closed by the "+string(worker.ClosedBy), width, s.muted)...)
		if worker.CloseReason != "" {
			view.add(lineTarget{}, wrapStyled(oneLine(worker.CloseReason), width, s.muted)...)
		}
	}
	if worker.Worktree != nil && !worker.WorktreeRemoved {
		view.add(lineTarget{}, wrapPath("Worktree "+clean(worker.Worktree.Path), width, s.muted)...)
	}
	if approval, ok := m.selectedApproval(); ok && m.archive == nil {
		view.add(lineTarget{}, "")
		view.add(lineTarget{approval: true}, wrapStyled("◆ Approval needed · F4 review "+approval.ID+" · "+approval.Kind, width, s.warning)...)
	}

	for _, requestID := range worker.RequestIDs {
		request, ok := m.historyRequest(worker.ID, requestID)
		if !ok {
			view.section = m.historyKey(worker.ID, requestID, historyPrompt)
			view.add(lineTarget{}, s.muted.Render("Request details unavailable"))
			continue
		}
		view.section = historySectionKey{}
		if requestID != worker.RequestIDs[0] || (len(view.text) > 0 && !m.compactConversation() && m.historyHeight() > 3) {
			view.add(lineTarget{}, "")
		}
		view.section = m.historyKey(worker.ID, requestID, historyPrompt)
		m.promptSection(&view, request, width, roots, raw)

		timeline := historyView{focused: -1}
		if summary := request.CancelSummary(); summary != "" {
			timeline.add(lineTarget{}, wrapStyled("Request "+summary, width, s.muted)...)
		}
		if note := request.WIPSummary(); note != "" {
			timeline.add(lineTarget{}, wrapStyled(note, width, s.muted)...)
		}
		m.addToolGroups(&timeline, worker, requestID, request, focus, width)

		for _, approval := range request.Approvals {
			summary := "◆ Approval " + approval.State + " · " + approval.Kind
			switch {
			case approval.Reason != "" && approval.State == "denied":
				summary = "◆ Denied automatically · " + approval.Kind + " · " + clean(approval.Command) + " · " + approval.Reason
			case approval.Reason != "":
				// A grant or the repository's trusted commands allowed it.
				summary = "◆ Approval " + approval.State + " · " + approval.Kind + " · " + clean(approval.Command) + " · " + approval.Reason
			}
			if isGrantedCodexEscalation(worker.Runtime, approval) && (approval.Result == "" || approval.Result == "declined") {
				summary = ansi.Wrap(summary+"\n"+codexSandboxRerunNote, width, "")
			} else if approval.Result != "" {
				summary += " · Result " + approval.Result
			}
			timeline.add(lineTarget{}, wrapStyled(summary, width, lipgloss.NewStyle().Foreground(s.statusColor(approval.State)))...)
		}

		for _, question := range request.Questions {
			summary := "? Worker question · " + questionOutcome(question)
			target := lineTarget{}
			if len(question.Prompts) != 0 {
				if m.archive == nil {
					target = lineTarget{requestID: requestID, pendingQuestion: question.ID}
				}
				if question.State == "pending" {
					summary += " · " + oneLine(question.Prompts[0].Question)
				}
			}
			timeline.add(target, wrapStyled(clean(summary), width, lipgloss.NewStyle().Foreground(s.statusColor(question.State)))...)
			for _, answer := range questionAnswerLines(question) {
				timeline.add(target, wrapStyled(clean(answer), width, s.text)...)
			}
		}

		if request.Status != "queued" || len(timeline.text) > 0 {
			label := "History"
			if len(timeline.text) == 0 && !m.hasSummary(requestID, request) && len(request.ToolGroups)+len(m.data.Thinking[requestID]) == 0 {
				label += " · no recorded activity"
			}
			m.addHistorySection(&view, historyTimeline, label, s.bold, timeline, 0, width, "")
			m.reasoningSection(&view, requestID, width)
		}
		unread := m.archive == nil && !request.ResultRead && !m.readResults[requestID]
		m.replySection(&view, requestID, request, width, roots, raw)
		view.section = m.historyKey(worker.ID, requestID, historyReply)

		for _, line := range m.conversationCheckLines(worker, requestID, request.Check) {
			view.add(lineTarget{}, wrapStyled(clean(line), width, s.text)...)
		}

		for _, review := range m.conversationReviewPanels(request) {
			for _, line := range m.reviewPanelLines(review) {
				view.add(lineTarget{}, wrapStyled(clean(line), width, s.text)...)
			}
		}

		if request.Correction != nil {
			for _, line := range correctionLines(request.Correction, nil) {
				view.add(lineTarget{}, wrapStyled(clean(line), width, s.text)...)
			}
		}

		if request.Error != "" {
			label, target := "✕ ", lineTarget{}
			if request.HasResult() {
				target.resultID = requestID
				if unread {
					label += "Unread failure · "
				}
			}

			view.add(target, m.failureTextLines(request, label, width, raw)...)
			if request.ModelRefused {
				view.add(lineTarget{}, wrapStyled(core.RefusalRetryNote, width, s.muted)...)
			}
		}
	}

	return view
}

// messageLines shows a task or a reply below a colored bar: rendered as
// Markdown, or as the text was written when raw is set.
func (m model) messageLines(text string, width int, bar lipgloss.Style, roots markdownRoots, raw bool) []string {
	if raw {
		return quoted(clean(text), width, bar, m.theme().text)
	}

	prefix := bar.Render("│") + " "
	var lines []string
	for _, line := range m.markdownLines(text, max(1, width-2), roots) {
		lines = append(lines, prefix+line)
	}

	return lines
}

// toggleRaw switches one worker's conversation between rendered Markdown and
// the raw text.
func (m *model) toggleRaw(workerID string) {
	if m.rawConversations == nil {
		m.rawConversations = make(map[string]bool)
	}

	if m.rawConversations[workerID] {
		delete(m.rawConversations, workerID)
	} else {
		m.rawConversations[workerID] = true
	}
}

// quoted wraps text below a colored bar.
func quoted(text string, width int, bar, style lipgloss.Style) []string {
	var lines []string
	for _, line := range strings.Split(ansi.Hardwrap(text, max(1, width-2), true), "\n") {
		lines = append(lines, bar.Render("│")+" "+style.Render(line))
	}
	return lines
}

// wrapPath wraps a line that holds a path after the path's slashes, so that a
// name which fits a line is not broken in two. A name longer than the width
// still wraps inside.
func wrapPath(text string, width int, style lipgloss.Style) []string {
	var lines []string
	line := ""
	for _, piece := range strings.SplitAfter(text, "/") {
		if line != "" && lipgloss.Width(line+piece) > width {
			lines = append(lines, wrapStyled(line, width, style)...)
			line = ""
		}

		line += piece
	}

	return append(lines, wrapStyled(line, width, style)...)
}

func wrapStyled(text string, width int, style lipgloss.Style) []string {
	var lines []string
	for _, line := range strings.Split(ansi.Hardwrap(text, max(1, width), true), "\n") {
		lines = append(lines, style.Render(line))
	}
	return lines
}

const defaultModelSetting = "default"

func modelSettingLabel(value string) string {
	if value == "" {
		return defaultModelSetting
	}

	return oneLine(value)
}

func senderLabel(sender core.Sender) string {
	switch sender {
	case core.User:
		return "User"
	case core.Coordinator:
		return "Coordinating agent"
	case core.ServiceActor:
		return "Service"
	default:
		return "Sender unavailable"
	}
}

func (m model) historyStart(lines historyView) int {
	maxStart := max(0, len(lines.text)-m.historyHeight())
	if _, ok := m.selectedClaudeSubagent(); ok {
		return min(maxStart, m.offset)
	}

	if m.focusedResult != "" {
		index := slices.IndexFunc(lines.targets, func(target lineTarget) bool { return target.resultID == m.focusedResult })
		if index >= 0 {
			return min(maxStart, index)
		}
	}
	if m.followGroup && lines.focused >= 0 {
		return min(maxStart, lines.focused)
	}
	if m.offset > 0 && m.hasSelectedWorker() {
		key := m.historyKey(m.data.Workers[m.selected].ID, "", "")
		if index := m.historyAnchor.start(lines, key); index >= 0 {
			return min(maxStart, index)
		}
	}

	return max(0, maxStart-m.offset)
}

func (m *model) scrollHistory(direction int) {
	m.scrollLines(direction * m.historyHeight())
}

func (m *model) scrollLines(delta int) {
	lines := m.historyLines(m.historyArea().w)
	start := m.historyStart(lines)
	m.focusedResult = ""
	maxStart := max(0, len(lines.text)-m.historyHeight())
	next := min(max(start+delta, 0), maxStart)
	if _, ok := m.selectedClaudeSubagent(); ok {
		m.offset = next
	} else {
		m.rememberHistoryPosition(lines, next, next)
	}

	m.followGroup = false
}

func oneLine(text string) string {
	return strings.Join(strings.Fields(clean(text)), " ")
}

// clean is untrusted text cleaned for the terminal, with tabs as spaces.
func clean(text string) string {
	return cleanUntrusted(text, false)
}
