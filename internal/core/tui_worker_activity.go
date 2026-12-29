package core

import (
	"strings"
	"time"
)

// TUIWorkerActivity describes the request the worker row can actually show.
// The active request can differ from LatestRequestID, which follows the queue.
// Times describe service observations and never use the time of a snapshot read.
type TUIWorkerActivity struct {
	RequestID      string    `json:"request_id,omitempty"`
	Task           string    `json:"task,omitempty"`
	ObservedAt     time.Time `json:"observed_at,omitzero"`
	TestStartedAt  time.Time `json:"test_started_at,omitzero"`
	HasCoordinator bool      `json:"has_coordinator,omitempty"`
}

type toolActivityEvidence struct {
	request *requestRun
	text    string
	at      time.Time
}

// Do not re-date a label on output chunks or polls that leave it unchanged.
func (s *Service) noteActivityLocked(run *workerRun, activity string) {
	if run.active != nil && activity != "" &&
		(run.activityEvidence.request != run.active || run.activityEvidence.text != activity) {
		run.activityEvidence = toolActivityEvidence{request: run.active, text: activity, at: s.currentTime()}
	}
}

func (s *Service) tuiWorkerActivityLocked(run *workerRun, activity string) *TUIWorkerActivity {
	row := &TUIWorkerActivity{HasCoordinator: s.privateSession || run.worker.OwnerID != ""}
	request := run.active
	if request == nil && len(run.queue) > 0 {
		request = run.queue[0]
	}
	if request == nil {
		request = s.requests[run.worker.LatestRequestID]
	}
	if request == nil {
		return row
	}

	r := request.request
	row.RequestID, row.Task = r.RequestID, tuiTaskLabel(r.Task)
	switch {
	case run.worker.Closed:
		return row
	case r.finished() && activity == finishedRequestActivity(r.Status):
		row.ObservedAt = r.FinishedAt
	case request == run.active:
		evidence := run.activityEvidence
		switch {
		case activity == "Starting request":
			row.ObservedAt = r.StartedAt
		case evidence.request == request && evidence.text == activity:
			row.ObservedAt = evidence.at
		}
		if r.Status == working && !request.isCanceled() {
			for _, group := range r.ToolGroups {
				if group.foregroundRunning() && (group.Kind == "exec" || group.Kind == "bash") &&
					!group.StartedAt.IsZero() && group.StartedAt.After(row.TestStartedAt) &&
					identifyTestCommand(group.shellCommand()).identified {
					row.TestStartedAt = group.StartedAt
				}
			}
		}
	}
	return row
}

// tuiTaskLabel makes a short task label from common action and subject words.
// It only emits words from this vocabulary, so arguments, paths, credentials,
// names and arbitrary prompt passages stay in the selected conversation.
func tuiTaskLabel(task string) string {
	const maxWords = 7
	const maxBytes = 512
	task = task[:min(len(task), maxBytes)]
	for line := range strings.SplitSeq(task, "\n") {
		words := strings.Fields(strings.ToLower(strings.TrimLeft(line, "# ")))
		if len(words) < 2 {
			continue
		}
		if label := taskLabelWords(words[:min(len(words), maxWords)]); label != "" {
			return label
		}
	}
	return ""
}

func taskLabelWords(words []string) string {
	// German task names often end with the action. Keep the same closed
	// vocabulary rule for either word order and never copy unknown text.
	const verbs = " ändere ändern prüfe prüfen prüft korrigiere korrigieren teste testen kürzen kürze löse lösen speichern speichere finden finde beheben behebe untersuchen untersuche aktualisieren aktualisiere vergleiche vergleichen vereinfachen dokumentieren dokumentiere "
	const nouns = " doppelteinträge termine kalender sync-konflikte import export daten dateien test tests eingabe status verlauf tastenhilfe scorekarte handicap inbox inbox-filter versand versandkosten fehler änderungen anzeige start anmeldung auftrag prüfung rechnung "
	const modifiers = " die den das der ein eine einen im beim und von auf doppelte offline "
	german := make([]string, 0, len(words))
	hasVerb, hasNoun := false, false
	for _, w := range words {
		w = strings.TrimSuffix(w, ".")
		switch {
		case w == "":
			return ""
		case strings.Contains(verbs, " "+w+" "):
			hasVerb = true
		case strings.Contains(nouns, " "+w+" "):
			hasNoun = true
			w = strings.ToUpper(string([]rune(w)[0])) + string([]rune(w)[1:])
		case strings.Contains(modifiers, " "+w+" "):
		default:
			if hasVerb && hasNoun {
				return strings.Join(german, " ")
			}
			return englishTaskLabel(words)
		}
		if len(german) == 0 {
			w = strings.ToUpper(string([]rune(w)[0])) + string([]rune(w)[1:])
		}
		german = append(german, w)
	}
	if hasVerb && hasNoun {
		return strings.Join(german, " ")
	}
	return englishTaskLabel(words)
}

func englishTaskLabel(words []string) string {
	action := words[0]
	const actions = " add analyze build check compare correct diagnose document find fix implement inspect investigate read refactor remove resolve review run save test trace update verify "
	if !strings.Contains(actions, " "+action+" ") {
		return ""
	}
	const subjects = " a an the and api approval approvals branch build cache calendar changes check checks cleanup code command commands conflict conflicts connection database deliveries delivery docs duplicate duplicates error errors event events failure failures files filter filters history import inbox input keys layout list logs message messages model offline output permissions queue refresh regression release rendering reply repository request requests results review runtime session sessions snapshots state storage sync test tests timeline tool tui view worker workers "
	label := []string{strings.ToUpper(action[:1]) + action[1:]}
	for _, word := range words[1:] {
		word = strings.TrimSuffix(word, ".")
		if word == "" || !strings.Contains(subjects, " "+word+" ") {
			break
		}
		label = append(label, word)
	}
	for len(label) > 1 {
		switch label[len(label)-1] {
		case "a", "an", "the", "and":
			label = label[:len(label)-1]
			continue
		}
		return strings.Join(label, " ")
	}
	return ""
}
