package tui

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type questionReview struct {
	question   core.Question
	workerID   string
	requestID  string
	answers    worker.QuestionAnswers
	selected   map[int]bool
	draft      draft
	prompt     int
	option     int
	offset     int
	submitting bool
	err        error
}

type questionDraftKey struct {
	sessionID, workerID, requestID, questionID string
}

type questionAnswered struct {
	review *questionReview
	err    error
}

type questionDeclined struct {
	review *questionReview
	err    error
}

func (m model) selectedQuestion() (attentionItem, bool) {
	if m.hasSelectedWorker() {
		for _, item := range m.workerAttention(m.current, m.data, m.data.Workers[m.selected]) {
			if item.kind == questionAttention {
				return item, true
			}
		}
	}

	return attentionItem{}, false
}

func (m *model) openQuestion(requestID, questionID string) {
	question, found := m.findQuestion(requestID, questionID)
	if found && len(question.Prompts) != 0 && m.hasSelectedWorker() && m.decisionRequestMatches(m.data.Workers[m.selected], requestID) {
		workerID := m.data.Workers[m.selected].ID
		key := questionDraftKey{m.current, workerID, requestID, questionID}
		m.question = m.questionDrafts[key]
		delete(m.questionDrafts, key)
		if m.question == nil || question.State != "pending" {
			m.question = &questionReview{question: question, workerID: workerID, requestID: requestID,
				answers: make(worker.QuestionAnswers)}
		}
		m.decisionExpired = ""
	}
}

func (m *model) preserveQuestionDraft() {
	q := m.question
	if q == nil || q.submitting || q.question.State != "pending" {
		return
	}
	if m.questionDrafts == nil {
		m.questionDrafts = make(map[questionDraftKey]*questionReview)
	}
	m.questionDrafts[questionDraftKey{m.current, q.workerID, q.requestID, q.question.ID}] = q
}

func (m model) findQuestion(requestID, questionID string) (core.Question, bool) {
	for _, question := range m.data.Requests[requestID].Questions {
		if question.ID == questionID {
			return question, true
		}
	}

	return core.Question{}, false
}

func (m *model) refreshQuestion() {
	for key := range m.questionDrafts {
		if key.sessionID == m.current {
			question, found := m.findQuestion(key.requestID, key.questionID)
			if !found || question.State != "pending" || !m.decisionRequestAvailable(key.workerID, key.requestID) {
				delete(m.questionDrafts, key)
			}
		}
	}
	if m.question == nil {
		return
	}

	review := m.question
	question, found := m.findQuestion(review.requestID, review.question.ID)
	if !found || (review.question.State == "pending" &&
		(question.State != "pending" || !m.decisionRequestAvailable(review.workerID, review.requestID))) {
		notice := "Question no longer pending"
		if found && question.State != "pending" {
			notice = "Question " + questionOutcome(question)
		}
		m.question = nil
		m.expireDecision(notice)
	}
}

func questionOutcome(question core.Question) string {
	switch {
	case question.State == "answered":
		return "answered by " + question.Answerer()
	case question.State == "declined" && question.AnsweredBy != "":
		return "declined by " + question.Answerer()
	case question.EndReason != "":
		return question.State + " · " + question.EndReason
	default:
		return question.State
	}
}

func questionAnswerLines(question core.Question) []string {
	var lines []string
	for _, prompt := range question.Prompts {
		if prompt.IsSecret {
			continue
		}

		var values []string
		for _, value := range question.Answers[prompt.ID] {
			for _, option := range prompt.Options {
				if option.Answer() == value {
					value = option.Label
					break
				}
			}
			values = append(values, value)
		}
		if len(values) == 0 {
			continue
		}

		line := strings.Join(values, ", ")
		if prompt.Header != "" {
			line = prompt.Header + ": " + line
		}
		lines = append(lines, line)
	}
	return lines
}

func (q *questionReview) current() codex.QuestionPrompt {
	return q.question.Prompts[q.prompt]
}

// hasOtherRow reports whether the prompt takes typed text, next to its
// options or alone.
func hasOtherRow(prompt codex.QuestionPrompt) bool {
	return prompt.IsOther || len(prompt.Options) == 0
}

// hasSkipRow reports whether an optional prompt that takes no text needs its
// own row to be left empty. A prompt with a text row is skipped by leaving
// the text empty.
func hasSkipRow(prompt codex.QuestionPrompt) bool {
	return prompt.Optional && !hasOtherRow(prompt)
}

func (q *questionReview) optionCount() int {
	prompt := q.current()
	if hasOtherRow(prompt) || hasSkipRow(prompt) {
		return len(prompt.Options) + 1
	}

	return len(prompt.Options)
}

// chosen returns the values answering the current prompt. It reports false
// when the prompt still needs an answer.
func (q *questionReview) chosen() (worker.QuestionAnswer, bool) {
	prompt := q.current()
	text := strings.TrimSpace(string(q.draft.text))
	if !prompt.Multiple {
		switch {
		case q.option < len(prompt.Options):
			return worker.QuestionAnswer{prompt.Options[q.option].Answer()}, true
		case hasSkipRow(prompt):
			return nil, true
		case text != "":
			// Check a typed number here: the service validates all answers
			// only at the final submit, when an earlier prompt can no longer
			// be corrected.
			if prompt.Kind.IsNumeric() {
				if _, _, err := prompt.Kind.ParseNumber(prompt.Header, text); err != nil {
					q.err = err
					return nil, false
				}
			}
			return worker.QuestionAnswer{text}, true
		}

		if prompt.Optional {
			return nil, true
		}
		switch {
		case len(prompt.Options) == 0:
			q.err = errors.New("Type an answer.")
		case hasOtherRow(prompt):
			q.err = errors.New("Choose an answer or type your own.")
		default:
			q.err = errors.New("Choose an answer.")
		}

		return nil, false
	}

	var values worker.QuestionAnswer
	for i, option := range prompt.Options {
		if q.selected[i] {
			values = append(values, option.Answer())
		}
	}
	if text != "" && hasOtherRow(prompt) {
		values = append(values, text)
	}
	if len(values) == 0 && !prompt.Optional {
		q.err = errors.New("Select at least one answer with Space.")
		return nil, false
	}

	return values, true
}

func (m model) questionKey(key tea.KeyMsg) (tea.Model, tea.Cmd) {
	q := m.question
	if q.question.State != "pending" {
		switch key.String() {
		case "ctrl+c", "esc", "pgup", "pgdown", "ctrl+u", "ctrl+d":
		default:
			return m, nil
		}
	}

	switch key.String() {
	case "ctrl+c":
		return m.trigger("quit")
	case "esc":
		return m.trigger("esc")
	case "enter":
		return m.trigger("answer-question")
	case "ctrl+x":
		if !q.question.Declinable {
			return m, nil
		}
		return m.trigger("decline-question")
	case "pgup", "ctrl+u":
		return m.trigger("pgup")
	case "pgdown", "ctrl+d":
		return m.trigger("pgdown")
	case "up", "down":
		step := 1
		if key.Type == tea.KeyUp {
			step = -1
		}
		if !q.submitting {
			m.chooseQuestionOption(q.option + step)
		}
	default:
		prompt := q.current()
		switch {
		case q.submitting:
		case key.String() == " " && prompt.Multiple && q.option < len(prompt.Options):
			if q.selected == nil {
				q.selected = make(map[int]bool)
			}
			q.selected[q.option] = !q.selected[q.option]
		case q.option == len(prompt.Options) && hasOtherRow(prompt):
			q.draft.editText(key)
			m.revealQuestionLine(len(m.questionLines()) - 1)
		}
	}

	return m, nil
}

func (m model) questionAction(action string) (tea.Model, tea.Cmd) {
	q := m.question
	if q.submitting {
		return m, nil
	}

	switch action {
	case "esc":
		m.preserveQuestionDraft()
		m.question = nil
		m.returnFromDecision()
	case "pgup":
		m.scrollQuestion(-m.reviewHeight())
	case "pgdown":
		m.scrollQuestion(m.reviewHeight())
	case "answer-question":
		if q.question.State != "pending" {
			return m, nil
		}
		cmd := m.answerQuestion()
		return m, cmd
	case "decline-question":
		if q.question.State != "pending" {
			return m, nil
		}
		cmd := m.declineQuestion()
		return m, cmd
	}

	return m, nil
}

func (m *model) answerQuestion() tea.Cmd {
	q := m.question
	prompt := q.current()
	values, answered := q.chosen()
	if !answered {
		return nil
	}

	if len(values) != 0 {
		q.answers[prompt.ID] = values
	} else {
		delete(q.answers, prompt.ID)
	}

	q.err = nil
	if q.prompt+1 < len(q.question.Prompts) {
		q.prompt++
		q.option, q.offset, q.draft, q.selected = 0, 0, draft{}, nil
		return nil
	}

	q.submitting, q.err = true, nil
	client, baseCtx := m.client, m.ctx
	if client == nil {
		q.submitting, q.err = false, errors.New("Session is unavailable")
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(baseCtx, 4*time.Second)
		defer cancel()
		err := client.AnswerQuestionForRequest(ctx, q.workerID, q.requestID, q.question.ID, q.answers)
		return questionAnswered{review: q, err: err}
	}
}

func (m *model) declineQuestion() tea.Cmd {
	q := m.question
	if q.submitting {
		return nil
	}

	q.submitting, q.err = true, nil
	client, baseCtx := m.client, m.ctx
	if client == nil {
		q.submitting, q.err = false, errors.New("Session is unavailable")
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(baseCtx, 4*time.Second)
		defer cancel()
		err := client.DeclineQuestionForRequest(ctx, q.workerID, q.requestID, q.question.ID)
		return questionDeclined{review: q, err: err}
	}
}

type questionLine struct {
	text   string
	option int
}

func (m model) questionLines() []questionLine {
	s, q := m.theme(), m.question
	width := m.reviewWidth()
	var lines []questionLine
	if q.question.State != "pending" {
		for _, text := range append([]string{questionOutcome(q.question)}, questionAnswerLines(q.question)...) {
			for _, line := range wrapStyled(clean(text), width, s.text) {
				lines = append(lines, questionLine{text: line, option: -1})
			}
		}
		return lines
	}

	prompt := q.current()
	for _, line := range wrapStyled(clean(prompt.Question), width, s.bold) {
		lines = append(lines, questionLine{text: line, option: -1})
	}
	if len(q.question.Prompts) > 1 {
		progress := strconv.Itoa(q.prompt+1) + "/" + strconv.Itoa(len(q.question.Prompts))
		lines = append(lines, questionLine{text: s.muted.Render(progress), option: -1})
	}
	if hint := questionHint(prompt); hint != "" {
		for _, line := range wrapStyled(hint, width, s.muted) {
			lines = append(lines, questionLine{text: line, option: -1})
		}
	}
	if q.err != nil {
		for _, line := range wrapStyled(clean(q.err.Error()), width, s.failure) {
			lines = append(lines, questionLine{text: line, option: -1})
		}
	}

	for i, option := range prompt.Options {
		marker, style := "  ", s.text
		if q.option == i {
			marker, style = "› ", s.accent
		}
		if prompt.Multiple {
			box := "[ ] "
			if q.selected[i] {
				box = "[x] "
			}
			marker += box
		}
		for _, line := range wrapStyled(marker+clean(option.Label), width, style) {
			lines = append(lines, questionLine{text: line, option: i})
		}
		if option.Description != "" {
			for _, line := range wrapStyled("  "+clean(option.Description), width, s.muted) {
				lines = append(lines, questionLine{text: line, option: i})
			}
		}
	}

	if q.optionCount() > len(prompt.Options) {
		index := len(prompt.Options)
		text := "  Other answer"
		switch {
		case hasSkipRow(prompt):
			text = "  Skip this question"
			if index == q.option {
				text = "› Skip this question"
			}
		case index == q.option:
			input := q.draft
			if prompt.IsSecret {
				input.text = []rune(strings.Repeat("•", len(input.text)))
			}
			text = "› " + input.inputText(s, max(0, width-2))
			if len(input.text) == 0 {
				placeholder := "Type your answer"
				if prompt.Optional {
					placeholder += ", or leave it empty to skip"
				}
				text += s.muted.Render(placeholder)
			}
		case len(q.draft.text) != 0 && !prompt.IsSecret:
			text += ": " + string(q.draft.text)
		}
		lines = append(lines, questionLine{text: fit(text, width), option: index})
	}

	return lines
}

// questionHint explains how to answer a prompt that is not a plain choice.
func questionHint(prompt codex.QuestionPrompt) string {
	var hints []string
	if prompt.Multiple {
		hints = append(hints, "Space selects an option")
	}
	switch prompt.Kind {
	case "number":
		hints = append(hints, "Enter a number")
	case "integer":
		hints = append(hints, "Enter a whole number")
	}
	if prompt.Optional {
		hints = append(hints, "optional")
	}
	if len(hints) == 0 {
		return ""
	}

	hint := strings.Join(hints, " · ")
	return strings.ToUpper(hint[:1]) + hint[1:]
}

func (m model) questionBody() []string {
	lines := m.questionLines()
	start := min(m.question.offset, max(0, len(lines)-m.reviewHeight()))
	end := min(len(lines), start+m.reviewHeight())
	body := make([]string, 0, end-start)
	for _, line := range lines[start:end] {
		body = append(body, line.text)
	}

	return body
}

func (m *model) chooseQuestionOption(option int) {
	q := m.question
	q.option = min(max(option, 0), q.optionCount()-1)
	index := slices.IndexFunc(m.questionLines(), func(line questionLine) bool { return line.option == q.option })
	m.revealQuestionLine(index)
}

func (m *model) revealQuestionLine(index int) {
	if index < 0 {
		return
	}
	m.question.offset = min(index, max(m.question.offset, index-m.reviewHeight()+1))
}

func (m *model) scrollQuestion(lines int) {
	q := m.question
	q.offset = min(max(0, q.offset+lines), max(0, len(m.questionLines())-m.reviewHeight()))
}

func (m model) clickQuestion(y int) (tea.Model, tea.Cmd) {
	lines := m.questionLines()
	offset := min(m.question.offset, max(0, len(lines)-m.reviewHeight()))
	index := offset + y - m.geometry().body.y - 1
	if index >= offset && index < min(len(lines), offset+m.reviewHeight()) && lines[index].option >= 0 && !m.question.submitting {
		m.chooseQuestionOption(lines[index].option)
	}

	return m, nil
}
