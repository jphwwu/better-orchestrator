package core

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/redact"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Diagnosis is everything the service has to analyse one request afterwards,
// in one answer: the request's timeline from its records, the lines the
// service logged for it, and where the runtime's own record of the
// conversation is. It reads what is there and creates no store.
//
// It holds no output of a step: the service cannot recognise an arbitrary
// secret in a tool's output. A step shows with its kind, its title (what the
// TUI shows for it), its status and its time.
type Diagnosis struct {
	RequestID string  `json:"request_id"`
	WorkerID  string  `json:"worker_id"`
	Runtime   Runtime `json:"runtime"`
	Status    string  `json:"status"`
	// CredentialSources comes before the content it warns about. A service
	// that does not report it leaves it nil (UnreportedCredentialSources).
	CredentialSources *CredentialSources `json:"credential_sources,omitempty"`

	Timeline []DiagnosisEvent `json:"timeline"`
	// ServiceLog is the log file the lines come from; LogNote says why there
	// are none when the file cannot be read.
	ServiceLog string   `json:"service_log"`
	LogLines   []string `json:"log_lines"`
	LogNote    string   `json:"log_note,omitempty"`

	SessionRecord SessionRecordView `json:"session_record"`
	// RuntimeLog is the directory the runtime logs to, when it is known.
	RuntimeLog *RuntimeLogView `json:"runtime_log,omitempty"`
	Notes      []string        `json:"notes,omitempty"`
}

// DiagnosisEvent is one entry of a request's timeline.
type DiagnosisEvent struct {
	At   time.Time `json:"at,omitzero"`
	Kind string    `json:"kind"`
	Text string    `json:"text"`
}

// SessionRecordView is the runtime's own record of the request's
// conversation: an OpenCode export, a Claude Code transcript, or none.
type SessionRecordView struct {
	// Kind is export, transcript or none.
	Kind      string `json:"kind"`
	Path      string `json:"path,omitempty"`
	Exists    bool   `json:"exists,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
	// Error says why the record could not be made.
	Error string `json:"error,omitempty"`
	Note  string `json:"note,omitempty"`
}

// RuntimeLogView is the runtime's own log directory.
type RuntimeLogView struct {
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
}

const (
	diagnosisTitleLimit = 160
	diagnosisLogLimit   = 300
	// diagnosisLogRead bounds how much of the end of the log is searched.
	diagnosisLogRead = 8 << 20
	// diagnosisLogSlack widens the time window of a worker's lines.
	diagnosisLogSlack = 2 * time.Minute
)

// Diagnose answers diagnose and the MCP tool diagnose_request.
func (s *Service) Diagnose(requestID string) (Diagnosis, error) {
	status, err := s.Status(requestID)
	if err != nil {
		return Diagnosis{}, err
	}

	request := status.Request
	diagnosis := Diagnosis{
		RequestID: request.RequestID, WorkerID: request.WorkerID, Runtime: status.Runtime.orDefault(), Status: request.Status,
		CredentialSources: status.CredentialSources,
		Timeline:          diagnosisTimeline(status), ServiceLog: filepath.Join(s.stateDir, "service.log"),
	}
	diagnosis.LogLines, diagnosis.LogNote = diagnosisLogLines(diagnosis.ServiceLog, request, s.currentTime())
	diagnosis.SessionRecord, diagnosis.RuntimeLog = sessionRecordView(diagnosis.Runtime, request)
	if diagnosis.Runtime == RuntimeOpenCode {
		diagnosis.Notes = append(diagnosis.Notes, "The service never sees the HTTP status of a provider call. An OpenCode export holds it "+
			"in the error fields (error.status) of the messages that failed, and the runtime log directory is where OpenCode logs.")
	}
	if diagnosis.Runtime == RuntimeCopilot {
		diagnosis.Notes = append(diagnosis.Notes, "A Copilot CLI record is a copy of the session state in the worker's COPILOT_HOME, "+
			"taken from an allow list. Keep it private. It includes prompts and tool output.")
	}

	return diagnosis, nil
}

func diagnosisTimeline(status RequestStatus) []DiagnosisEvent {
	request := status.Request
	var events []DiagnosisEvent
	add := func(at time.Time, kind, text string) {
		events = append(events, DiagnosisEvent{At: at, Kind: kind, Text: text})
	}

	add(request.StartedAt, "request", "request "+itoa(request.Sequence)+" from the "+string(request.Sender)+" started")
	hasTestStartDiagnostic := false
	for _, group := range request.ToolGroups {
		if diagnostic, _ := request.StepDiagnostic(group); diagnostic.TestStart != "" {
			hasTestStartDiagnostic = true
			group.Call = diagnostic.Command
			add(group.StartedAt, "step", stepText(group))
			add(group.StartedAt, "test_start", diagnostic.Reason+" "+diagnostic.NextCheck)
			continue
		}
		add(group.StartedAt, "step", stepText(group))
	}
	if hasTestStartDiagnostic && request.Check != nil {
		add(request.FinishedAt, "writer_check", "Writer check "+request.Check.Status)
	}
	for _, approval := range request.Approvals {
		add(approval.RequestedAt, "approval", approval.Kind+" approval "+approval.State)
	}
	for _, message := range request.SentNow {
		add(message.SentAt, "sent_now", "a message from the "+string(message.Sender)+" went into the running turn")
	}
	if stall := status.Stalled; stall != nil {
		add(stall.Since, "stall", "stalled: the runtime was silent for "+itoa(stall.Seconds)+" s, over its limit of "+itoa(stall.LimitSeconds)+" s")
	}
	if source := request.cancelSource(); source != nil {
		text := "canceled by " + source.Source
		if source.Action != "" {
			text += " (" + source.Action + ")"
		}
		if source.Reason != "" {
			text += ": " + (redact.Filter{}).Text(source.Reason)
		}
		if request.InterruptedBy != "" {
			text += "; interrupted by " + request.InterruptedBy
		}
		add(source.At, "cancel", text)
	}
	if link := request.RestartedAs; link != nil {
		add(time.Time{}, "restart", "restarted as "+link.WorkerID+"/"+link.RequestID)
	}
	if request.RestartOf != "" {
		add(time.Time{}, "restart", "restart of "+request.RestartOf)
	}
	if request.WIPCommit != "" {
		add(time.Time{}, "wip", "partial changes saved as WIP commit "+shortCommit(request.WIPCommit))
	}
	if record := request.RuntimeRecord; record != nil {
		text := "kept the " + record.Kind + ": " + record.Path
		if record.Error != "" {
			text = "no " + record.Kind + ": " + record.Error
		}
		add(record.At, "runtime_record", text)
	}
	if !request.FinishedAt.IsZero() {
		text := "finished " + request.Status
		if request.Error != "" {
			text += ": " + oneLine(request.Error, 300)
		}
		add(request.FinishedAt, "finish", text)
	}

	slices.SortStableFunc(events, func(a, b DiagnosisEvent) int { return a.At.Compare(b.At) })
	return events
}

// stepText is what a step shows: kind, title, status and exit code, never
// its output.
func stepText(group ToolGroup) string {
	title := oneLine(group.Call, diagnosisTitleLimit)
	if title == "" {
		title = "(no title)"
	}
	text := group.Kind + " " + title
	if group.Status != "" {
		text += " [" + group.Status + "]"
	}
	if group.ExitCode != nil {
		text += " exit " + itoa(*group.ExitCode)
	}
	if group.Outcome != "" && group.Outcome != OutcomeRan {
		text += " (" + string(group.Outcome) + ")"
	}
	return text
}

func oneLine(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit]) + "..."
	}
	return text
}

func itoa(number int) string { return strconv.Itoa(number) }

// sessionRecordView says where the runtime's own record of the request is,
// and why there is none when there is none.
func sessionRecordView(kind Runtime, request Request) (SessionRecordView, *RuntimeLogView) {
	record := request.RuntimeRecord
	if record == nil {
		view := SessionRecordView{Kind: "none"}
		switch {
		case kind == RuntimeCodex:
			view.Note = "Codex runs ephemeral threads and leaves no session file, so there is no runtime record. " +
				"The timeline and the log lines are the service's own records."
		case !request.finished():
			view.Note = "Not yet: the service keeps the runtime's record when the request is canceled, restarted or fails."
		case request.Status == "completed":
			view.Note = "The request completed, so no record was kept: the service keeps one only when a request is canceled, restarted or fails."
		default:
			view.Note = "No record was kept for this request (it ended before the service kept records, or its session was gone)."
		}
		return view, nil
	}

	view := SessionRecordView{Kind: record.Kind, Path: record.Path, Error: record.Error}
	if record.Path != "" {
		if info, err := os.Stat(record.Path); err == nil {
			view.Exists, view.SizeBytes = true, info.Size()
		} else if record.Kind == worker.RecordExport {
			view.Note = "The export is gone: exports are removed after 7 days, or oldest first when all together pass 1 GB."
		} else {
			view.Note = "The transcript is not there any more; the runtime or the user removed it."
		}
	}
	if record.Error != "" {
		view.Note = "No " + record.Kind + " exists; the service log carries the same reason."
	}

	var runtimeLog *RuntimeLogView
	if record.LogDirectory != "" {
		_, err := os.Stat(record.LogDirectory)
		runtimeLog = &RuntimeLogView{Path: record.LogDirectory, Exists: err == nil}
	}
	return view, runtimeLog
}

var logIdentity = regexp.MustCompile(`\b(?:request|worker)_[A-Za-z0-9_]+\b`)

// diagnosisLogLines picks the lines of the service log that are about the
// request: those that name it, and those that name only its worker while it
// ran. The lines are the service's own, never a runtime's output.
func diagnosisLogLines(path string, request Request, now time.Time) ([]string, string) {
	file, err := os.Open(path)
	if err != nil {
		return nil, "no service log at " + path + ": " + readableError(err)
	}
	defer file.Close()

	if info, err := file.Stat(); err == nil && info.Size() > diagnosisLogRead {
		_, _ = file.Seek(info.Size()-diagnosisLogRead, io.SeekStart)
	}

	until := request.FinishedAt
	if until.IsZero() {
		until = now
	}
	from, until := request.StartedAt.Add(-time.Second), until.Add(diagnosisLogSlack)

	var lines []string
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.Contains(line, request.RequestID) && !strings.Contains(line, request.WorkerID) {
			continue
		}
		var exact, workerOnly, other bool
		for _, id := range logIdentity.FindAllString(line, -1) {
			switch id {
			case request.RequestID:
				exact = true
			case request.WorkerID:
				workerOnly = true
			default:
				other = true
			}
		}
		if other || !exact && (!workerOnly || request.StartedAt.IsZero() || !withinWindow(line, from, until)) {
			continue
		}
		lines = append(lines, (redact.Filter{}).Text(line))
	}
	if len(lines) > diagnosisLogLimit {
		lines = lines[len(lines)-diagnosisLogLimit:]
	}
	if len(lines) == 0 {
		return nil, "the service log has no line for this request"
	}
	return lines, ""
}

// withinWindow reads the time the standard logger puts in front of a line.
func withinWindow(line string, from, until time.Time) bool {
	const layout = "2006/01/02 15:04:05"
	if len(line) < len(layout) {
		return false
	}
	at, err := time.ParseInLocation(layout, line[:len(layout)], time.Local)
	return err == nil && !at.Before(from.Truncate(time.Second)) && !at.After(until)
}

func readableError(err error) string {
	if os.IsNotExist(err) {
		return "the file does not exist"
	}
	return err.Error()
}
