package local

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/heavyslots"
	"golang.org/x/sys/unix"
)

const DefaultContextWarningThreshold = 80

const tuiSettingsFile = "settings.json"
const tuiSettingsLock = "settings.lock"

var errInvalidTUISettings = errors.New("invalid terminal settings")

type TUITheme string

const (
	ThemeAuto     TUITheme = ""
	ThemeMidnight TUITheme = "midnight"
	ThemeEmber    TUITheme = "ember"
	ThemeForest   TUITheme = "forest"
	ThemePaper    TUITheme = "paper"
)

type WorkerGrouping string

const (
	GroupByConversation WorkerGrouping = "conversation"
	GroupByRun          WorkerGrouping = "run"
	GroupByState        WorkerGrouping = "state"
	GroupFlat           WorkerGrouping = "flat"
)

func (grouping WorkerGrouping) valid() bool {
	switch grouping {
	case GroupByConversation, GroupByRun, GroupByState, GroupFlat:
		return true
	}

	return false
}

// TUIScreen is the screen the TUI opens on: the main screen with one
// conversation, or the Inbox.
type TUIScreen string

const (
	ScreenMain  TUIScreen = ""
	ScreenInbox TUIScreen = "inbox"
)

func (screen TUIScreen) valid() bool {
	return screen == ScreenMain || screen == ScreenInbox
}

// InboxFilter is which workers the Inbox's table lists: all of them, or only
// those with something to read or answer and those at work.
type InboxFilter string

const (
	InboxAllWorkers   InboxFilter = ""
	InboxNeedsReading InboxFilter = "needs-reading"
)

func (filter InboxFilter) valid() bool {
	return filter == InboxAllWorkers || filter == InboxNeedsReading
}

// AutoCloseDelay is saved with the account preferences. The zero value is
// the default for new installations and settings written by older versions.
type AutoCloseDelay string

const (
	AutoCloseDay  AutoCloseDelay = ""
	AutoCloseOff  AutoCloseDelay = "off"
	AutoCloseHour AutoCloseDelay = "1h"
	AutoCloseWeek AutoCloseDelay = "7d"
)

// Duration is how long finished work stays before it closes; zero means never.
func (delay AutoCloseDelay) Duration() time.Duration {
	switch delay {
	case AutoCloseDay:
		return 24 * time.Hour
	case AutoCloseHour:
		return time.Hour
	case AutoCloseWeek:
		return 7 * 24 * time.Hour
	default:
		return 0
	}
}

func (delay AutoCloseDelay) valid() bool {
	return delay == AutoCloseOff || delay.Duration() > 0
}

func finishedWorkerDelay() time.Duration {
	settings, err := ReadTUISettings()
	if err != nil {
		return 0
	}
	return settings.AutoClose.Duration()
}

type TUISettings struct {
	DesktopNotificationsDisabled bool `json:"desktop_notifications_disabled,omitempty"`
	// WorkerSounds plays a sound when a worker needs the user or finishes. It
	// is off until the user switches it on.
	WorkerSounds            bool           `json:"worker_sounds,omitempty"`
	AutoClose               AutoCloseDelay `json:"auto_close_finished,omitempty"`
	ContextWarningThreshold int            `json:"context_warning_threshold"`
	Theme                   TUITheme       `json:"theme,omitempty"`
	WorkerGrouping          WorkerGrouping `json:"worker_grouping"`
	Screen                  TUIScreen      `json:"screen,omitempty"`
	InboxFilter             InboxFilter    `json:"inbox_filter,omitempty"`
	// HiddenWorkerColumns lists the optional columns of the worker table the
	// user turned off in F9, as ids separated by commas ("branch,context").
	// Every column shows by default, so a settings file from an older version
	// keeps the full table. Ids the TUI does not know are kept and ignored.
	HiddenWorkerColumns WorkerColumns `json:"hidden_worker_columns,omitempty"`
	// HeavyCommandLimit is how many heavy commands (xcodebuild, simctl,
	// checks) run at once on this machine, across every service of the
	// state root; 0 means heavyslots.DefaultLimit. Services read it at each
	// slot request.
	HeavyCommandLimit int `json:"heavy_command_limit,omitempty"`
}

// HeavyLimit is the heavy-command limit in effect.
func (settings TUISettings) HeavyLimit() int {
	if heavyslots.ValidLimit(settings.HeavyCommandLimit) {
		return settings.HeavyCommandLimit
	}
	return heavyslots.DefaultLimit
}

// heavyCommandLimit reads the limit for one slot request, so a change in F9
// applies to every service without a restart.
func heavyCommandLimit() int {
	settings, err := ReadTUISettings()
	if err != nil {
		return heavyslots.DefaultLimit
	}
	return settings.HeavyLimit()
}

func (settings TUISettings) validThreshold() bool {
	return settings.ContextWarningThreshold >= 0 && settings.ContextWarningThreshold <= 100
}

func (theme TUITheme) valid() bool {
	switch theme {
	case ThemeAuto, ThemeMidnight, ThemeEmber, ThemeForest, ThemePaper:
		return true
	default:
		return false
	}
}

func ReadTUISettings() (TUISettings, error) {
	defaults := TUISettings{ContextWarningThreshold: DefaultContextWarningThreshold, WorkerGrouping: GroupByConversation}
	root, err := StateDirectory()
	if err != nil {
		return defaults, err
	}

	if err := checkPrivate(root, os.ModeDir, 0o700); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return defaults, nil
		}
		return defaults, err
	}

	return readTUISettings(filepath.Join(root, tuiSettingsFile))
}

func readTUISettings(path string) (TUISettings, error) {
	defaults := TUISettings{ContextWarningThreshold: DefaultContextWarningThreshold, WorkerGrouping: GroupByConversation}
	if err := checkPrivate(path, 0, 0o600); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return defaults, nil
		}
		return defaults, err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return defaults, err
	}

	// Decode the old switch on read only. The next settings write saves the mode.
	settings := &struct {
		TUISettings
		FlatWorkerList bool `json:"flat_worker_list"`
	}{TUISettings: TUISettings{ContextWarningThreshold: DefaultContextWarningThreshold}}
	if err := json.Unmarshal(data, &settings); err != nil {
		return defaults, fmt.Errorf("%w: read %s: %v", errInvalidTUISettings, tuiSettingsFile, err)
	}

	if settings == nil || !settings.validThreshold() {
		return defaults, fmt.Errorf("%w: %s must contain a context warning threshold from 0 to 100", errInvalidTUISettings, tuiSettingsFile)
	}

	if !settings.AutoClose.valid() {
		return defaults, fmt.Errorf("%w: unknown automatic closure delay %q", errInvalidTUISettings, settings.AutoClose)
	}

	if !settings.Theme.valid() {
		settings.Theme = ThemeAuto
	}

	settings.HiddenWorkerColumns = ParseWorkerColumns(settings.HiddenWorkerColumns.String())

	if settings.WorkerGrouping == "" && settings.FlatWorkerList {
		settings.WorkerGrouping = GroupFlat
	}

	if !settings.WorkerGrouping.valid() {
		settings.WorkerGrouping = GroupByConversation
	}

	if !settings.Screen.valid() {
		settings.Screen = ScreenMain
	}

	if !settings.InboxFilter.valid() {
		settings.InboxFilter = InboxAllWorkers
	}

	if !heavyslots.ValidLimit(settings.HeavyCommandLimit) {
		settings.HeavyCommandLimit = 0
	}

	return settings.TUISettings, nil
}

func UpdateTUISettings(original, revised TUISettings) (TUISettings, error) {
	if !revised.validThreshold() {
		return TUISettings{}, errors.New("context warning threshold must be from 0 to 100")
	}
	if !revised.Theme.valid() {
		return TUISettings{}, fmt.Errorf("unknown terminal theme %q", revised.Theme)
	}

	root, err := StateDirectory()
	if err != nil {
		return TUISettings{}, err
	}

	if err := ensurePrivateDirectory(root); err != nil {
		return TUISettings{}, err
	}

	lockPath := filepath.Join(root, tuiSettingsLock)
	lock, err := unix.Open(lockPath, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		return TUISettings{}, fmt.Errorf("open settings lock: %w", err)
	}
	defer unix.Close(lock)
	if err := checkPrivate(lockPath, 0, 0600); err != nil {
		return TUISettings{}, err
	}
	if err := unix.Flock(lock, unix.LOCK_EX); err != nil {
		return TUISettings{}, fmt.Errorf("lock settings: %w", err)
	}

	path := filepath.Join(root, tuiSettingsFile)
	if err := checkPrivate(path, 0, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
		return TUISettings{}, err
	}

	// A private file with invalid contents can be repaired from the dialog.
	settings, err := readTUISettings(path)
	if err != nil && !errors.Is(err, errInvalidTUISettings) {
		return TUISettings{}, err
	}
	if revised.ContextWarningThreshold != original.ContextWarningThreshold {
		settings.ContextWarningThreshold = revised.ContextWarningThreshold
	}
	if revised.Theme != original.Theme {
		settings.Theme = revised.Theme
	}
	if revised.DesktopNotificationsDisabled != original.DesktopNotificationsDisabled {
		settings.DesktopNotificationsDisabled = revised.DesktopNotificationsDisabled
	}
	if revised.WorkerSounds != original.WorkerSounds {
		settings.WorkerSounds = revised.WorkerSounds
	}
	if revised.WorkerGrouping != original.WorkerGrouping {
		if !revised.WorkerGrouping.valid() {
			return TUISettings{}, fmt.Errorf("unknown worker grouping %q", revised.WorkerGrouping)
		}

		settings.WorkerGrouping = revised.WorkerGrouping
	}
	if revised.AutoClose != original.AutoClose {
		if !revised.AutoClose.valid() {
			return TUISettings{}, fmt.Errorf("unknown automatic closure delay %q", revised.AutoClose)
		}
		settings.AutoClose = revised.AutoClose
	}
	if revised.Screen != original.Screen {
		if !revised.Screen.valid() {
			return TUISettings{}, fmt.Errorf("unknown screen %q", revised.Screen)
		}

		settings.Screen = revised.Screen
	}
	if revised.InboxFilter != original.InboxFilter {
		if !revised.InboxFilter.valid() {
			return TUISettings{}, fmt.Errorf("unknown Inbox filter %q", revised.InboxFilter)
		}

		settings.InboxFilter = revised.InboxFilter
	}

	if revised.HeavyCommandLimit != original.HeavyCommandLimit {
		if revised.HeavyCommandLimit != 0 && !heavyslots.ValidLimit(revised.HeavyCommandLimit) {
			return TUISettings{}, fmt.Errorf("heavy-command limit must be from %d to %d", heavyslots.MinLimit, heavyslots.MaxLimit)
		}
		settings.HeavyCommandLimit = revised.HeavyCommandLimit
	}

	if revised.HiddenWorkerColumns != original.HiddenWorkerColumns {
		// Another TUI may have hidden other columns since this one read the
		// file; only the ids this edit changed are applied.
		settings.HiddenWorkerColumns = settings.HiddenWorkerColumns.Merge(original.HiddenWorkerColumns, revised.HiddenWorkerColumns)
	}

	return settings, writeTUISettings(path, settings)
}

func writeTUISettings(path string, settings TUISettings) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".settings-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()

	if err := file.Chmod(0o600); err != nil {
		return err
	}

	if err := json.NewEncoder(file).Encode(settings); err != nil {
		return err
	}

	if err := file.Sync(); err != nil {
		return err
	}

	if err := file.Close(); err != nil {
		return err
	}

	return os.Rename(file.Name(), path)
}
