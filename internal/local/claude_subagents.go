package local

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const (
	subagentStart      = "SubagentStart"
	subagentStop       = "SubagentStop"
	hookInputLimit     = 1 << 20
	lastMessageLimit   = 2 << 10
	claudeLogReadLimit = 8 << 20
	// lostSubagentAfter is how long a subagent without a stop event may stay
	// silent before it counts as ended. Claude Code does not report a stop
	// for every subagent.
	lostSubagentAfter = 24 * time.Hour
)

type claudeHookPayload struct {
	Event          string `json:"hook_event_name"`
	SessionID      string `json:"session_id"`
	AgentID        string `json:"agent_id"`
	AgentType      string `json:"agent_type"`
	Directory      string `json:"cwd"`
	LastMessage    string `json:"last_assistant_message"`
	TranscriptPath string `json:"agent_transcript_path"`
	// ConversationPath is the transcript of the conversation, not of the subagent.
	ConversationPath string `json:"transcript_path"`
	BackgroundTasks  []struct {
		ID          string `json:"id"`
		Description string `json:"description"`
	} `json:"background_tasks"`
}

type claudeSubagentEvent struct {
	Event          string    `json:"event"`
	Time           time.Time `json:"time"`
	SessionID      string    `json:"session_id"`
	AgentID        string    `json:"agent_id"`
	AgentType      string    `json:"agent_type,omitempty"`
	Description    string    `json:"description,omitempty"`
	Directory      string    `json:"cwd,omitempty"`
	LastMessage    string    `json:"last_message,omitempty"`
	TranscriptPath string    `json:"agent_transcript_path,omitempty"`
	// ConversationPath is the transcript of the conversation, not of the subagent.
	ConversationPath string `json:"transcript_path,omitempty"`
}

// RecordClaudeHook appends a lifecycle event from Claude Code to its local
// log, which it compacts once the log outgrows the TUI's read window.
func RecordClaudeHook(input io.Reader) error {
	return recordClaudeHook(input, claudeLogReadLimit)
}

// recordClaudeHook compacts the log to its newest half above limit bytes.
func recordClaudeHook(input io.Reader, limit int64) error {
	data, err := io.ReadAll(io.LimitReader(input, hookInputLimit+1))
	if err != nil {
		return err
	}

	var payload claudeHookPayload
	if len(data) > hookInputLimit || json.Unmarshal(data, &payload) != nil ||
		!isSubagentEvent(payload.Event) || payload.SessionID == "" || payload.AgentID == "" {
		return nil
	}

	event := claudeSubagentEvent{
		Event: payload.Event, SessionID: payload.SessionID, AgentID: payload.AgentID,
		AgentType: payload.AgentType, Directory: payload.Directory,
		LastMessage: truncateLastMessage(payload.LastMessage), TranscriptPath: payload.TranscriptPath,
		ConversationPath: payload.ConversationPath,
	}
	for _, task := range payload.BackgroundTasks {
		if task.ID == event.AgentID && task.Description != "" {
			event.Description = task.Description
			break
		}
	}

	root, err := StateDirectory()
	if err != nil {
		return err
	}

	native := filepath.Join(root, "native")
	directory := filepath.Join(native, "claude")
	for _, path := range []string{root, native, directory} {
		if err := ensurePrivateDirectory(path); err != nil {
			return err
		}
	}

	path := filepath.Join(directory, claudeSessionID(event.SessionID)+".jsonl")
	file, err := lockClaudeLog(path)
	if err != nil {
		return err
	}
	defer file.Close()

	event.Time = time.Now().UTC()
	if err := json.NewEncoder(file).Encode(event); err != nil {
		return err
	}

	return compactClaudeLog(path, file, limit)
}

// lockClaudeLog opens the log for appending under its writer lock. A
// compaction replaces the file while other writers wait for the lock, so a
// writer that locked a replaced file opens the log again.
func lockClaudeLog(path string) (*os.File, error) {
	for {
		file, _, err := openClaudeLog(path, unix.O_RDWR|unix.O_CREAT|unix.O_APPEND)
		if err != nil {
			return nil, err
		}
		if err := unix.Flock(int(file.Fd()), unix.LOCK_EX); err != nil {
			file.Close()
			return nil, err
		}

		locked, err := file.Stat()
		if err != nil {
			file.Close()
			return nil, err
		}
		current, err := os.Lstat(path)
		if err == nil && os.SameFile(locked, current) {
			return file, nil
		}
		file.Close()
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
}

// compactClaudeLog keeps the newest half of a log that outgrew limit,
// starting at a line boundary. It writes the kept half to a new file and
// renames it over the log, so a reader without the lock sees either the old
// or the compacted log, never an empty one. The caller holds the writer lock.
func compactClaudeLog(path string, file *os.File, limit int64) error {
	info, err := file.Stat()
	if err != nil || info.Size() <= limit {
		return err
	}

	keep := limit / 2
	tail := make([]byte, keep)
	if _, err := file.ReadAt(tail, info.Size()-keep); err != nil {
		return err
	}
	if newline := bytes.IndexByte(tail, '\n'); newline >= 0 {
		tail = tail[newline+1:]
	}

	// The temporary name does not end in .jsonl, so readers skip it.
	compacted, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".compact-*")
	if err != nil {
		return err
	}
	defer os.Remove(compacted.Name())
	defer compacted.Close()

	if _, err := compacted.Write(tail); err != nil {
		return err
	}
	if err := compacted.Sync(); err != nil {
		return err
	}

	return os.Rename(compacted.Name(), path)
}

func truncateLastMessage(message string) string {
	if len(message) <= lastMessageLimit {
		return message
	}

	end := lastMessageLimit
	for !utf8.RuneStart(message[end]) {
		end--
	}

	return message[:end]
}

// ClaudeSubagent is the latest observed state of one native subagent.
type ClaudeSubagent struct {
	ID          string
	Type        string
	Description string
	StartedAt   time.Time
	LastEventAt time.Time
	FinishedAt  time.Time
	// Lost marks a subagent without a stop event that was silent for
	// lostSubagentAfter. It no longer counts as running.
	Lost           bool
	LastMessage    string
	TranscriptPath string
	// ConversationID, Conversation and Directory name the session the subagent
	// belongs to: its derived ID, its title or else the name of its directory,
	// and that directory.
	ConversationID string
	Conversation   string
	Directory      string
}

// ClaudeSubagentSession holds observations for one Claude session.
type ClaudeSubagentSession struct {
	ID        string
	Directory string
	// ClaudeID is the session ID Claude Code reports, as opposed to the derived ID.
	ClaudeID  string
	LastEvent time.Time
	// TranscriptPath is the conversation's transcript, empty when no hook reported it.
	TranscriptPath string
	// Title names the conversation in the TUI: the transcript's last custom
	// title, else its first prompt cut to a few words, else empty. It is
	// cleaned of control and format characters.
	Title     string
	Subagents []ClaudeSubagent
}

// ClaudeSubagentSessionsAt reads the local hook logs as of now, without
// connecting to a service. A positive delay hides a finished subagent once it
// finished longer ago than the delay, and a session once its last event is
// older than the delay and it has no running subagent left. A subagent that
// never reported its stop is marked Lost once it was silent for
// lostSubagentAfter, and the delay counts from its last event. A delay of zero keeps everything. A log is
// parsed again only when its size or modification time changed, so an old log
// costs a stat per poll while a running subagent in it still keeps its session.
func ClaudeSubagentSessionsAt(now time.Time, delay time.Duration) ([]ClaudeSubagentSession, error) {
	root, err := StateDirectory()
	if err != nil {
		return nil, err
	}

	native := filepath.Join(root, "native")
	directory := filepath.Join(native, "claude")
	for _, path := range []string{root, native, directory} {
		if err := checkPrivate(path, os.ModeDir, 0700); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, nil
			}

			return nil, err
		}
	}

	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil, err
	}

	var sessions []ClaudeSubagentSession
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".jsonl")
		if !ok || len(id) != 2*sessionHashBytes || !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}

		session := readClaudeLogCached(filepath.Join(directory, entry.Name()), id, info)
		if session.LastEvent.IsZero() {
			continue
		}
		for index := range session.Subagents {
			agent := &session.Subagents[index]
			agent.Lost = agent.FinishedAt.IsZero() && now.Sub(agent.LastEventAt) > lostSubagentAfter
		}
		if delay > 0 && !session.expire(now, delay) {
			continue
		}

		session.Title = claudeConversationTitle(session.TranscriptPath)
		session.nameConversation()
		sessions = append(sessions, session)
	}

	return sessions, nil
}

// nameConversation tells every subagent which conversation it belongs to.
func (session *ClaudeSubagentSession) nameConversation() {
	name := session.Title
	if name == "" && session.Directory != "" {
		name = filepath.Base(session.Directory)
	}

	for index := range session.Subagents {
		agent := &session.Subagents[index]
		agent.ConversationID, agent.Conversation, agent.Directory = session.ID, name, session.Directory
	}
}

// expire drops the subagents that ended longer than delay ago. It reports
// whether the session stays: a session with a subagent left, or with an event
// within the delay, stays.
func (session *ClaudeSubagentSession) expire(now time.Time, delay time.Duration) bool {
	session.Subagents = slices.DeleteFunc(session.Subagents, func(agent ClaudeSubagent) bool {
		if agent.Lost {
			return now.Sub(agent.LastEventAt) > delay
		}

		return !agent.FinishedAt.IsZero() && now.Sub(agent.FinishedAt) > delay
	})

	return len(session.Subagents) > 0 || now.Sub(session.LastEvent) <= delay
}

// claudeLogCacheLimit bounds the parsed logs kept between polls.
const claudeLogCacheLimit = 1024

type cachedClaudeLog struct {
	size     int64
	modified time.Time
	session  ClaudeSubagentSession
}

var claudeLogCache = struct {
	sync.Mutex
	logs map[string]cachedClaudeLog
}{logs: make(map[string]cachedClaudeLog)}

// readClaudeLogCached is readClaudeLog, parsed again only when the log's size
// or modification time changed. The caller owns the returned subagents.
func readClaudeLogCached(path, id string, info os.FileInfo) ClaudeSubagentSession {
	claudeLogCache.Lock()
	cached, found := claudeLogCache.logs[path]
	claudeLogCache.Unlock()
	if found && cached.size == info.Size() && cached.modified.Equal(info.ModTime()) {
		session := cached.session
		session.Subagents = slices.Clone(session.Subagents)
		return session
	}

	session := readClaudeLog(path, id)
	claudeLogCache.Lock()
	if len(claudeLogCache.logs) >= claudeLogCacheLimit {
		clear(claudeLogCache.logs)
	}
	claudeLogCache.logs[path] = cachedClaudeLog{size: info.Size(), modified: info.ModTime(), session: session}
	claudeLogCache.Unlock()

	session.Subagents = slices.Clone(session.Subagents)
	return session
}

func readClaudeLog(path, id string) ClaudeSubagentSession {
	session := ClaudeSubagentSession{ID: id}
	file, size, err := openClaudeLog(path, unix.O_RDONLY)
	if err != nil {
		return session
	}
	defer file.Close()

	// Bound each poll to a recent window and allow a concurrent append to finish.
	offset := max(0, size-claudeLogReadLimit)
	reader := bufio.NewReader(io.NewSectionReader(file, offset, size-offset))
	if offset > 0 {
		_, _ = reader.ReadBytes('\n')
	}

	var events []claudeSubagentEvent
	// started holds the subagents with a SubagentStart or an agent type on some
	// event. The others are helpers the Claude app runs after each turn
	// (summaries, titles): they are not listed and are no activity of the
	// session. A real subagent whose start rotated out of the log keeps its
	// type on its stop.
	started := make(map[string]bool)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			break
		}

		var event claudeSubagentEvent
		if json.Unmarshal(line, &event) != nil || event.Time.IsZero() || event.AgentID == "" ||
			event.SessionID == "" || !isSubagentEvent(event.Event) {
			continue
		}

		events = append(events, event)
		if event.Event == subagentStart || event.AgentType != "" {
			started[event.AgentID] = true
		}
	}

	var rawID string
	indices := make(map[string]int)
	for _, event := range events {
		if !started[event.AgentID] {
			continue
		}
		if rawID == "" && claudeSessionID(event.SessionID) == id {
			rawID = event.SessionID
		}
		if event.SessionID != rawID {
			continue
		}

		index, found := indices[event.AgentID]
		if !found {
			index = len(session.Subagents)
			indices[event.AgentID] = index
			session.Subagents = append(session.Subagents, ClaudeSubagent{ID: event.AgentID})
		}

		session.ClaudeID = rawID
		session.Subagents[index].apply(event)
		session.LastEvent = event.Time
		if event.Directory != "" {
			session.Directory = event.Directory
		}
		if path := conversationTranscript(event); path != "" {
			session.TranscriptPath = path
		}
	}

	return session
}

func (agent *ClaudeSubagent) apply(event claudeSubagentEvent) {
	agent.LastEventAt = event.Time
	if event.Event == subagentStart {
		if agent.StartedAt.IsZero() || !agent.FinishedAt.IsZero() {
			agent.StartedAt = event.Time
		}
		agent.FinishedAt = time.Time{}
	} else {
		agent.FinishedAt = event.Time
	}

	if event.AgentType != "" {
		agent.Type = event.AgentType
	}
	if event.Description != "" {
		agent.Description = event.Description
	}
	if event.LastMessage != "" {
		agent.LastMessage = event.LastMessage
	}
	if event.TranscriptPath != "" {
		agent.TranscriptPath = event.TranscriptPath
	}
}

func isSubagentEvent(event string) bool {
	return event == subagentStart || event == subagentStop
}

func openClaudeLog(path string, flags int) (*os.File, int64, error) {
	fd, err := unix.Open(path, flags|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		return nil, 0, err
	}

	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err == nil {
		err = checkPrivateInfo(path, info, 0, 0600)
	}
	if err != nil {
		file.Close()
		return nil, 0, err
	}

	return file, info.Size(), nil
}
