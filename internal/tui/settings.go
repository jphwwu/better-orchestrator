package tui

import (
	"errors"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/heavyslots"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

type settingsDialog struct {
	draft
	original              local.TUISettings
	themeIndex            int
	autoCloseIndex        int
	notificationsDisabled bool
	sounds                bool
	// heavyLimit is how many heavy commands run at once on this machine.
	heavyLimit int
	// hiddenColumns holds the optional worker columns turned off.
	hiddenColumns local.WorkerColumns
}

const settingsThemeRow = 2
const settingsAutoCloseRow = 3
const settingsNotificationsRow = 4
const settingsSoundsRow = 5
const settingsHeavyRow = 6
const settingsConfirmRow = 7

// The confirm line's two parts are click targets of their own.
const (
	settingsSaveHint      = "Enter save"
	settingsCancelHint    = "Esc cancel"
	settingsHintSeparator = " · "
	settingsConfirmHint   = settingsSaveHint + settingsHintSeparator + settingsCancelHint
)

var autoCloseOptions = []struct {
	label string
	delay local.AutoCloseDelay
}{
	{"Off", local.AutoCloseOff},
	{"1 hour", local.AutoCloseHour},
	{"24 hours", local.AutoCloseDay},
	{"7 days", local.AutoCloseWeek},
}

type settingsEdit struct {
	dialog   *settingsDialog
	original local.TUISettings
	revised  local.TUISettings
}

type settingsSaved struct {
	edit     *settingsEdit
	settings local.TUISettings
	err      error
}

func (m model) contextWarningThreshold() int {
	if m.settings == nil {
		return local.DefaultContextWarningThreshold
	}

	return m.settings.ContextWarningThreshold
}

func (m *model) loadSettings() {
	if len(m.pendingSettings) != 0 {
		return
	}

	settings, err := local.ReadTUISettings()
	m.applySettings(settings, err)
}

func (m *model) applySettings(settings local.TUISettings, err error) {
	// A normal mode switch restores folded headers. A worker-specific
	// view must keep its target visible, especially while cancel is active.
	viewingWorker := m.review != nil || m.question != nil || m.changes != nil || m.cleanup != nil
	keepWorkerSelected := viewingWorker && settings.WorkerGrouping != m.workerGrouping() && m.hasSelectedWorker()
	m.settings, m.settingsError = &settings, err
	if section := m.sectionClose(); section != nil && section.key.mode != m.workerGrouping() {
		m.closeConfirmation = nil
	}
	if keepWorkerSelected && m.showsSectionHeaders() {
		delete(m.foldedSections, m.sectionKey(m.selected))
	}
	m.reconcileWorkerSections()
}

func (m *model) toggleWorkerLayout() tea.Cmd {
	original := local.TUISettings{ContextWarningThreshold: m.contextWarningThreshold()}
	if m.settings != nil {
		original = *m.settings
	}

	original.WorkerGrouping = m.workerGrouping()
	for _, edit := range m.pendingSettings {
		if edit.dialog == nil {
			original.WorkerGrouping = edit.revised.WorkerGrouping
		}
	}

	revised := original
	switch original.WorkerGrouping {
	case local.GroupByConversation:
		revised.WorkerGrouping = local.GroupByRun
	case local.GroupByRun:
		revised.WorkerGrouping = local.GroupByState
	case local.GroupByState:
		revised.WorkerGrouping = local.GroupFlat
	case local.GroupFlat:
		revised.WorkerGrouping = local.GroupByConversation
	}

	return m.queueSettingsEdit(&settingsEdit{original: original, revised: revised})
}

func (m *model) queueSettingsEdit(edit *settingsEdit) tea.Cmd {
	if m.demo != nil {
		m.applySettings(edit.revised, nil)
		if edit.dialog != nil {
			m.settingsDialog = nil
		}
		return nil
	}

	m.pendingSettings = append(m.pendingSettings, edit)
	if len(m.pendingSettings) == 1 {
		return edit.save
	}
	return nil
}

func (edit *settingsEdit) save() tea.Msg {
	saved, err := local.UpdateTUISettings(edit.original, edit.revised)
	return settingsSaved{edit: edit, settings: saved, err: err}
}

func (m *model) finishSettingsSave(msg settingsSaved) tea.Cmd {
	if len(m.pendingSettings) == 0 || m.pendingSettings[0] != msg.edit {
		return nil
	}
	m.pendingSettings = m.pendingSettings[1:]
	if msg.err == nil {
		m.applySettings(msg.settings, nil)
	}

	dialog := msg.edit.dialog
	if dialog != nil && m.settingsDialog == dialog {
		if msg.err == nil {
			m.settingsDialog = nil
		} else {
			dialog.pending, dialog.err = false, msg.err
		}
	} else if dialog == nil && msg.err != nil {
		what := "worker layout"
		if msg.edit.revised.Screen != msg.edit.original.Screen {
			what = "screen"
		}
		m.attentionNotice = "Could not save the " + what + ": " + clean(msg.err.Error())
	}

	if len(m.pendingSettings) != 0 {
		return m.pendingSettings[0].save
	}
	return nil
}

func (m *model) openSettings() {
	original := local.TUISettings{ContextWarningThreshold: m.contextWarningThreshold(), Theme: m.theme().id}
	original.WorkerGrouping = m.workerGrouping()
	if m.settings != nil {
		original.AutoClose = m.settings.AutoClose
		original.DesktopNotificationsDisabled = m.settings.DesktopNotificationsDisabled
		original.WorkerSounds = m.settings.WorkerSounds
		original.HiddenWorkerColumns = m.settings.HiddenWorkerColumns
		original.HeavyCommandLimit = m.settings.HeavyCommandLimit
	}
	value := []rune(strconv.Itoa(original.ContextWarningThreshold))
	m.settingsDialog = &settingsDialog{
		draft: draft{text: value, cursor: len(value)}, original: original, themeIndex: themeIndex(original.Theme),
		notificationsDisabled: original.DesktopNotificationsDisabled, sounds: original.WorkerSounds,
		hiddenColumns: original.HiddenWorkerColumns, heavyLimit: original.HeavyLimit(),
	}
	for i, option := range autoCloseOptions {
		if option.delay == original.AutoClose {
			m.settingsDialog.autoCloseIndex = i
		}
	}
}

func (m model) settingsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyCtrlC:
		return m.updateSettings("quit")
	case tea.KeyEsc:
		return m.updateSettings("esc")
	case tea.KeyEnter:
		return m.updateSettings("save-settings")
	case tea.KeyUp:
		return m.updateSettings("previous-theme")
	case tea.KeyTab:
		return m.updateSettings("next-auto-close")
	case tea.KeyCtrlN:
		return m.updateSettings("toggle-notifications")
	case tea.KeyCtrlS:
		return m.updateSettings("toggle-sounds")
	case tea.KeyCtrlT:
		return m.updateSettings("next-heavy-limit")
	case tea.KeyDown:
		return m.updateSettings("next-theme")
	case tea.KeyRunes:
		// Alt+1 to Alt+7 turn the optional columns on and off.
		if msg.Alt && len(msg.Runes) == 1 && msg.Runes[0] >= '1' && int(msg.Runes[0]-'1') < len(optionalColumns) {
			return m.updateSettings("column:" + optionalColumns[msg.Runes[0]-'1'].id)
		}
	}

	dialog := m.settingsDialog
	if !dialog.pending {
		if msg.Type == tea.KeyCtrlU {
			dialog.text, dialog.cursor = nil, 0
		} else {
			dialog.editText(msg)
		}
	}

	return m, nil
}

func (m model) updateSettings(action string) (tea.Model, tea.Cmd) {
	if action == "quit" {
		return m, tea.Quit
	}

	dialog := m.settingsDialog
	if dialog.pending {
		return m, nil
	}

	if name, ok := strings.CutPrefix(action, "theme:"); ok {
		dialog.themeIndex = themeIndex(local.TUITheme(name))
		return m, nil
	}

	if id, ok := strings.CutPrefix(action, "column:"); ok {
		dialog.hiddenColumns = dialog.hiddenColumns.Toggle(id)
		return m, nil
	}

	switch action {
	case "esc":
		m.settingsDialog = nil
	case "previous-theme":
		dialog.themeIndex = (dialog.themeIndex + len(themes) - 1) % len(themes)
	case "next-theme":
		dialog.themeIndex = (dialog.themeIndex + 1) % len(themes)
	case "next-auto-close":
		dialog.autoCloseIndex = (dialog.autoCloseIndex + 1) % len(autoCloseOptions)
	case "toggle-notifications":
		dialog.notificationsDisabled = !dialog.notificationsDisabled
	case "toggle-sounds":
		dialog.sounds = !dialog.sounds
	case "next-heavy-limit":
		dialog.heavyLimit = nextHeavyLimit(dialog.heavyLimit)
	case "save-settings":
		threshold, err := strconv.Atoi(strings.TrimSpace(string(dialog.text)))
		if err != nil || threshold < 0 || threshold > 100 {
			dialog.err = errors.New("Enter a whole number from 0 to 100.")
			return m, nil
		}

		original := dialog.original
		settings := original
		settings.ContextWarningThreshold = threshold
		settings.AutoClose = autoCloseOptions[dialog.autoCloseIndex].delay
		settings.DesktopNotificationsDisabled = dialog.notificationsDisabled
		settings.WorkerSounds = dialog.sounds
		settings.Theme = themes[dialog.themeIndex].id
		settings.HiddenWorkerColumns = dialog.hiddenColumns
		if dialog.heavyLimit != original.HeavyLimit() {
			settings.HeavyCommandLimit = dialog.heavyLimit
		}
		dialog.pending, dialog.err = true, nil
		cmd := m.queueSettingsEdit(&settingsEdit{dialog: dialog, original: original, revised: settings})
		return m, cmd
	}

	return m, nil
}

func (m model) settingsLines(width, rows int) []string {
	lines, _ := m.settingsLayout(width, rows)
	return lines
}

// settingsLayout is the dialog's lines and the index of the first column row.
func (m model) settingsLayout(width, rows int) ([]string, int) {
	s := m.theme()

	var notices []string
	if err := m.settingsDialog.err; err != nil {
		notices = wrapStyled(clean(err.Error()), width, s.failure)
	}
	if m.settingsError != nil {
		notices = append(notices, wrapStyled("Using default settings. "+clean(m.settingsError.Error()), width, s.warning)...)
	}

	prompt := s.text.Render("Context warning (%)") + s.accent.Render("  › ")
	heading := s.bold.Render("Theme") + s.muted.Render(" · ↑/↓ or click to preview")
	autoClose := settingsRow(s, "Close finished workers: "+autoCloseOptions[m.settingsDialog.autoCloseIndex].label, "Tab", width)
	notificationStatus := "On"
	if m.settingsDialog.notificationsDisabled {
		notificationStatus = "Off"
	}
	notifications := settingsRow(s, "macOS notifications: "+notificationStatus, m.keys.ctrl("N"), width)
	soundStatus := "Off"
	if m.settingsDialog.sounds {
		soundStatus = "On"
	}
	sounds := settingsRow(s, "Sounds: "+soundStatus, m.keys.ctrl("S"), width)
	heavy := settingsRow(s, "Heavy commands at once: "+strconv.Itoa(m.settingsDialog.heavyLimit), m.keys.ctrl("T"), width)
	if rows <= settingsAutoCloseRow {
		heading = autoClose
	}
	if rows <= settingsHeavyRow+1 && len(notices) > 0 {
		heading = notices[0]
		notices = notices[1:]
	}

	lines := []string{
		prompt + m.settingsDialog.inputText(s, max(0, width-lipgloss.Width(prompt))),
		heading,
		s.renderBar(m.settingsThemeButtons(width), width, ""),
		autoClose,
		notifications,
		sounds,
		heavy,
	}
	// The line is the last to go when the dialog is short, so that a save
	// error stays visible.
	if rows > settingsHeavyRow+1+len(notices) {
		lines = append(lines, s.muted.Render(settingsConfirmHint))
	}
	lines = append(lines, notices...)
	lines = append(lines,
		s.muted.Render("Set 0 to turn off the warning."),
		s.styledStatus("ready")+"  "+s.styledStatus("awaiting approval")+"  "+s.styledStatus("failed"),
		s.bold.Render("Worker columns")+s.muted.Render(" · click, or "+m.keys.altRange("1", strconv.Itoa(len(optionalColumns)))),
	)
	contextReported := m.anyContextReported()
	first := len(lines)
	for index, column := range optionalColumns {
		box := "[x] "
		if m.settingsDialog.hiddenColumns.Has(column.id) {
			box = "[ ] "
		}
		note := " · " + m.keys.alt(strconv.Itoa(index+1))
		if column.id == "context" && !contextReported && !m.settingsDialog.hiddenColumns.Has(column.id) {
			note = " · shown once a worker reports it"
		}
		lines = append(lines, s.accent.Render(box+column.title)+s.muted.Render(note))
	}

	return lines, first
}

// settingsRow is a row's label followed by its key hint: with the click hint
// when the row is wide enough, and the key alone when not.
func settingsRow(s *theme, label, key string, width int) string {
	hint := settingsHintSeparator + key
	if full := hint + " or click"; lipgloss.Width(label+full) <= width {
		hint = full
	}

	return s.accent.Render(label) + s.muted.Render(hint)
}

func (m model) settingsThemeButtons(width int) []placed {
	s := m.theme()
	buttons := make([]button, 0, len(themes))
	for i, option := range themes {
		label := option.name
		if i == m.settingsDialog.themeIndex {
			label = "▸ " + label
		}
		buttons = append(buttons, button{label: label, action: "theme:" + string(option.id), style: option.brand})
	}

	if choices := s.place(buttons, width, false); len(choices) == len(buttons) {
		return choices
	}

	return s.place([]button{
		{label: "‹", action: "previous-theme", style: s.key},
		buttons[m.settingsDialog.themeIndex],
		{label: "›", action: "next-theme", style: s.key},
	}, width, false)
}

func (m model) clickSettings(x, y int) (tea.Model, tea.Cmd) {
	body := m.geometry().body
	autoCloseRow := settingsAutoCloseRow
	if body.h-2 <= settingsAutoCloseRow && m.settingsDialog.err == nil && m.settingsError == nil {
		autoCloseRow = 1
	}
	if y == body.y+1+autoCloseRow && y < body.y+body.h-1 && x >= body.x+2 && x < body.x+body.w-2 {
		return m.updateSettings("next-auto-close")
	}
	if y == body.y+1+settingsNotificationsRow && y < body.y+body.h-1 && x >= body.x+2 && x < body.x+body.w-2 {
		return m.updateSettings("toggle-notifications")
	}
	if y == body.y+1+settingsSoundsRow && y < body.y+body.h-1 && x >= body.x+2 && x < body.x+body.w-2 {
		return m.updateSettings("toggle-sounds")
	}
	if y == body.y+1+settingsHeavyRow && y < body.y+body.h-1 && x >= body.x+2 && x < body.x+body.w-2 {
		return m.updateSettings("next-heavy-limit")
	}
	if _, first := m.settingsLayout(body.w-4, body.h-2); y >= body.y+1+first && y < body.y+body.h-1 && x >= body.x+2 && x < body.x+body.w-2 {
		if index := y - body.y - 1 - first; index < len(optionalColumns) {
			return m.updateSettings("column:" + optionalColumns[index].id)
		}
	}
	noNotices := m.settingsDialog.err == nil && m.settingsError == nil
	if noNotices && body.h-2 > settingsConfirmRow && y == body.y+1+settingsConfirmRow {
		save := lipgloss.Width(settingsSaveHint)
		cancel := save + lipgloss.Width(settingsHintSeparator)
		switch column := x - body.x - 2; {
		case column >= 0 && column < save:
			return m.updateSettings("save-settings")
		case column >= cancel && column < cancel+lipgloss.Width(settingsCancelHint):
			return m.updateSettings("esc")
		}
	}
	if y == body.y+1+settingsThemeRow && y < body.y+body.h-1 {
		if action := hit(m.settingsThemeButtons(body.w-4), x-body.x-2); action != "" {
			return m.updateSettings(action)
		}
	}

	return m, nil
}

// nextHeavyLimit is the limit after limit, from MaxLimit back to MinLimit.
func nextHeavyLimit(limit int) int {
	if limit < heavyslots.MinLimit || limit >= heavyslots.MaxLimit {
		return heavyslots.MinLimit
	}
	return limit + 1
}
