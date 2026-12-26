package core

import (
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/redact"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type Question struct {
	ID          string    `json:"id"`
	RequestedAt time.Time `json:"requested_at"`
	State       string    `json:"state"`
	// Declinable reports whether the worker's runtime accepts an explicit
	// decline for this question. Codex questions cannot be declined.
	Declinable              bool                    `json:"declinable,omitempty"`
	Prompts                 []worker.QuestionPrompt `json:"prompts"`
	Secret                  bool                    `json:"secret,omitempty"`
	AnsweredBy              string                  `json:"answered_by,omitempty"`
	AnswerConversationLabel string                  `json:"answer_conversation_label,omitempty"`
	AnsweredAt              time.Time               `json:"answered_at,omitzero"`
	Answers                 worker.QuestionAnswers  `json:"answers,omitempty"`
	EndReason               string                  `json:"end_reason,omitempty"`
}

const (
	questionAnsweredByUser        = "user"
	questionAnsweredByCoordinator = "coordinating agent"
	questionAnsweredAutomatically = "no-questions"
	questionWithdrawn             = "withdrawn by the worker"
	questionRequestEnded          = "request ended"
	questionWriteFailed           = "answer could not be written to the runtime"
	questionRecordFailed          = "question could not be recorded"
	questionUnsupported           = "the runtime declined an unsupported question"
)

var (
	ErrQuestionNotFound      = errors.New("question not found")
	ErrQuestionAnswerRefused = errors.New("worker question answer refused")
)

type AnswerQuestionInput struct {
	RequestID  string                 `json:"request_id" jsonschema:"ID of the request that is waiting for the answer"`
	QuestionID string                 `json:"question_id,omitempty" jsonschema:"Question ID; can be omitted when exactly one question is pending"`
	Answers    worker.QuestionAnswers `json:"answers" jsonschema:"Map of prompt IDs to a string or an array of strings. Use the option label or value for a choice."`
	Text       *string                `json:"text,omitempty" jsonschema:"Shorthand answer for a question with one prompt"`
}

// Answerer describes the recorded source without revealing a conversation ID.
func (q Question) Answerer() string {
	switch q.AnsweredBy {
	case questionAnsweredByUser:
		return "the user in the TUI"
	case questionAnsweredByCoordinator:
		if q.AnswerConversationLabel != "" {
			return "conversation " + q.AnswerConversationLabel
		}
		return "the coordinating agent"
	case questionAnsweredAutomatically:
		return "no-questions"
	default:
		return "an unknown source"
	}
}

func (q Question) hasSecretPrompt() bool {
	return q.Secret || slices.ContainsFunc(q.Prompts, func(prompt worker.QuestionPrompt) bool { return prompt.IsSecret })
}

func (q Question) coordinatorView() Question {
	q.Secret = q.hasSecretPrompt()
	q.Prompts = slices.Clone(q.Prompts)
	for i, prompt := range q.Prompts {
		if prompt.IsSecret {
			q.Prompts[i] = worker.QuestionPrompt{ID: prompt.ID, Header: prompt.Header, IsSecret: true}
			continue
		}

		if slices.ContainsFunc(prompt.Options, func(option worker.QuestionOption) bool { return option.Value == nil }) {
			prompt.Options = slices.Clone(prompt.Options)
			for i, option := range prompt.Options {
				if option.Value == nil {
					value := option.Label
					prompt.Options[i].Value = &value
				}
			}
			q.Prompts[i] = prompt
		}
	}
	return q
}

func (q Question) summary() string {
	if len(q.Prompts) == 0 {
		return ""
	}

	first := q.Prompts[0]
	title := first.Question
	if first.IsSecret || q.Secret {
		title = first.Header
	}

	suffix := ""
	if q.hasSecretPrompt() {
		suffix += " (secret · TUI only)"
	}
	if more := len(q.Prompts) - 1; more != 0 {
		suffix += fmt.Sprintf(" (+%d more)", more)
	}

	return OneLineActivity(title, MaxListedActivity-len([]rune(suffix))) + suffix
}

type pendingQuestion struct {
	worker  *workerRun
	request *requestRun
	index   int
	// Only the pending callback needs the runtime's original IDs and choices.
	original []worker.QuestionPrompt
	filter   redact.Filter
	respond  func(worker.QuestionAnswers) error
	decline  func() error
	// confirmedBy holds the conversations that confirmed the question with
	// the ack of a wait that returned it. A confirmed question is not returned to that
	// conversation again. This state disappears when the runtime's callback
	// is retired.
	confirmedBy map[string]bool
}

func (s *Service) questionObserver(run *workerRun, request *requestRun) *worker.QuestionObserver {
	ids := make(map[string]string)
	return &worker.QuestionObserver{
		Pending: func(serverID string, prompts []worker.QuestionPrompt, respond func(worker.QuestionAnswers) error, decline func() error) {
			s.mu.Lock()
			defer s.mu.Unlock()

			if request.isCanceled() || request.request.finished() || ids[serverID] != "" {
				return
			}

			question := Question{ID: "question_" + rand.Text(), RequestedAt: time.Now(), State: "pending", Declinable: decline != nil,
				Prompts: request.output.recordedPrompts(prompts)}
			ids[serverID] = question.ID
			index := len(request.request.Questions)
			request.request.Questions = append(slices.Clone(request.request.Questions), question)
			pending := pendingQuestion{worker: run, request: request, index: index, original: prompts, filter: request.output.Filter,
				respond: respond, decline: decline, confirmedBy: make(map[string]bool)}
			s.pendingQuestions[question.ID] = pending
			s.updateBlockingStatus(run)

			if err := s.checkpoint(&request.request); err != nil {
				log.Printf("record pending question %s: %v", question.ID, err)
				// A decline lets the worker continue. An empty answer is
				// refused by forms with a required field and would leave
				// the runtime waiting.
				if decline != nil {
					_ = decline()
				} else {
					_ = respond(nil)
				}
				s.finishQuestion(pending, "expired", questionRecordFailed, "", "", nil)
				return
			}

			if run.worker.NoQuestions && s.handleQuestionAutomatically(question, pending) {
				return
			}

			s.notifyDeliveryLocked()
			s.announceAttentionLocked(run.worker, AttentionQuestion, func() bool {
				_, pending := s.pendingQuestions[question.ID]
				return pending
			})
		},
		Rejected: func(serverID string, prompts []worker.QuestionPrompt) {
			s.mu.Lock()
			defer s.mu.Unlock()

			if request.isCanceled() || request.request.finished() || ids[serverID] != "" {
				return
			}

			question := Question{ID: "question_" + rand.Text(), RequestedAt: time.Now(), State: "declined",
				Prompts: request.output.recordedPrompts(prompts), EndReason: questionUnsupported}
			if run.worker.NoQuestions {
				question.AnsweredBy, question.AnsweredAt = questionAnsweredAutomatically, time.Now()
			}
			ids[serverID] = question.ID
			request.request.Questions = append(slices.Clone(request.request.Questions), question)
			s.persistProgress(request)
		},
		Resolved: func(serverID string) {
			s.mu.Lock()
			defer s.mu.Unlock()

			id := ids[serverID]
			if pending, exists := s.pendingQuestions[id]; exists {
				s.finishQuestion(pending, "expired", questionWithdrawn, "", "", nil)
			}
			delete(ids, serverID)
		},
	}
}

const automaticQuestionAnswer = "Decide yourself and name the assumption in your reply."

// handleQuestionAutomatically returns whether the callback was retired. A
// Codex question with any incompatible prompt remains pending. With ACP,
// optional incompatible fields can be omitted and forms with secrets or
// incompatible required fields can be declined.
func (s *Service) handleQuestionAutomatically(question Question, pending pendingQuestion) bool {
	if question.hasSecretPrompt() {
		return s.declineQuestionAutomatically(question.ID, pending)
	}

	answers := make(worker.QuestionAnswers)
	for _, prompt := range question.Prompts {
		if !prompt.Kind.IsNumeric() && (prompt.IsOther || len(prompt.Options) == 0) {
			answers[prompt.ID] = worker.QuestionAnswer{automaticQuestionAnswer}
			continue
		}
		if pending.decline == nil {
			return false
		}
		if !prompt.Optional {
			return s.declineQuestionAutomatically(question.ID, pending)
		}
	}

	err := s.answerPendingQuestion(pending, answers, questionAnsweredAutomatically, "")
	if errors.Is(err, worker.ErrInvalidAnswer) {
		return s.declineQuestionAutomatically(question.ID, pending)
	}
	if err != nil {
		log.Printf("automatically answer question %s: %v", question.ID, err)
	}

	return true
}

func (s *Service) declineQuestionAutomatically(id string, pending pendingQuestion) bool {
	if pending.decline == nil {
		return false
	}
	if err := s.declinePendingQuestion(pending, questionAnsweredAutomatically, ""); err != nil {
		log.Printf("automatically decline question %s: %v", id, err)
	}

	return true
}

// AnswerQuestion answers from the TUI, which can address any worker.
func (s *Service) AnswerQuestion(id string, answers worker.QuestionAnswers) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	pending, exists := s.pendingQuestions[id]
	if !exists {
		return s.closedQuestionErrorLocked(id)
	}

	return s.answerPendingQuestion(pending, answers, questionAnsweredByUser, "")
}

// DecideQuestionForRequest applies a TUI decision to the exact question it showed.
func (s *Service) DecideQuestionForRequest(workerID, requestID, id string, answers worker.QuestionAnswers, decline bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	request, exists := s.requests[requestID]
	if !exists || request.request.WorkerID != workerID {
		return ErrQuestionNotFound
	}
	question, err := request.request.questionToAnswer(id)
	if err != nil {
		return err
	}
	pending, exists := s.pendingQuestions[id]
	if !exists || pending.request != request || pending.worker.worker.Closed || request.isCanceled() || RequestFinished(request.request.Status) {
		return question.endedError(request.request.Status)
	}
	if decline {
		return s.declinePendingQuestion(pending, questionAnsweredByUser, "")
	}
	return s.answerPendingQuestion(pending, answers, questionAnsweredByUser, "")
}

func (s *Service) AnswerOwnedQuestion(input AnswerQuestionInput, owner WorkerOwner) error {
	return s.answerCoordinatorQuestion(input, owner.normalized(), false)
}

func (s *Service) AnswerSessionQuestion(input AnswerQuestionInput, label string) error {
	return s.answerCoordinatorQuestion(input, WorkerOwner{OwnerLabel: label}, true)
}

func (s *Service) answerCoordinatorQuestion(input AnswerQuestionInput, owner WorkerOwner, private bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	request, exists := s.requests[input.RequestID]
	if !exists {
		return ErrRequestNotFound
	}

	label := owner.OwnerLabel
	run, err := s.workerLocked(request.request.WorkerID)
	if err == nil {
		caller := workerCaller{ownerID: owner.OwnerID, allWorkers: private}
		if reason := caller.refusal(run.worker.OwnerID, answerQuestionAction); reason != "" {
			return fmt.Errorf("%w: %s", ErrQuestionAnswerRefused, reason)
		}
		if run.worker.OwnerID != "" {
			label = run.worker.WorkerOwner.normalized().OwnerLabel
		}
	}

	question, err := request.request.questionToAnswer(input.QuestionID)
	if err != nil {
		return err
	}
	if question.State != "pending" {
		return question.endedError(request.request.Status)
	}
	if question.hasSecretPrompt() {
		return fmt.Errorf("%w: answer this secret question in the TUI", ErrQuestionAnswerRefused)
	}

	answers := input.Answers
	if input.Text != nil {
		if len(input.Answers) != 0 || len(question.Prompts) != 1 {
			return worker.InvalidAnswer("use text alone for one prompt; use answers keyed by prompt ID for several prompts")
		}
		answers = worker.QuestionAnswers{question.Prompts[0].ID: {*input.Text}}
	}

	pending, exists := s.pendingQuestions[question.ID]
	if !exists {
		return question.endedError(request.request.Status)
	}

	return s.answerPendingQuestion(pending, answers, questionAnsweredByCoordinator, label)
}

func (r Request) questionToAnswer(id string) (Question, error) {
	if id != "" {
		for _, question := range r.Questions {
			if question.ID == id {
				return question, nil
			}
		}
		return Question{}, ErrQuestionNotFound
	}

	var ids []string
	var selected Question
	for _, question := range r.Questions {
		if question.State == "pending" {
			ids = append(ids, question.ID)
			selected = question
		}
	}
	switch len(ids) {
	case 1:
		return selected, nil
	case 0:
		return Question{}, errors.New("no pending questions; supply the question ID to check a past question")
	default:
		return Question{}, fmt.Errorf("specify a question ID; pending questions: %s", strings.Join(ids, ", "))
	}
}

func (s *Service) closedQuestionErrorLocked(id string) error {
	for _, request := range s.requests {
		for _, question := range request.request.Questions {
			if question.ID == id {
				return question.endedError(request.request.Status)
			}
		}
	}
	return ErrQuestionNotFound
}

func (q Question) endedError(requestStatus string) error {
	switch q.State {
	case "answered":
		return fmt.Errorf("question already answered by %s", q.Answerer())
	case "declined":
		switch {
		case q.AnsweredBy == questionAnsweredAutomatically:
			return errors.New("question declined by no-questions")
		case q.EndReason == questionUnsupported:
			return errors.New(questionUnsupported)
		default:
			return errors.New("question declined by the user")
		}
	case "expired":
		switch q.EndReason {
		case questionWriteFailed:
			return errors.New("question expired: answer could not be written to the runtime; send the answer as a follow-up when the request ends")
		case questionRecordFailed:
			return errors.New(questionRecordFailed)
		case questionWithdrawn:
			return errors.New("question withdrawn by the worker")
		}
	}

	if requestStatus == canceling {
		requestStatus = canceled
	}
	if RequestFinished(requestStatus) {
		return fmt.Errorf("the request ended (%s) before an answer", requestStatus)
	}

	return errors.New("question is no longer pending")
}

// Keep the order of prompts and choices so even two credentials that both
// become "[redacted]" can be selected independently.
func (o *runtimeOutput) recordedPrompts(original []worker.QuestionPrompt) []worker.QuestionPrompt {
	ids := make(map[string]bool, len(original))
	for _, prompt := range original {
		ids[prompt.ID] = true
	}
	prompts := slices.Clone(original)
	for i := range prompts {
		prompt := &prompts[i]
		prompt.ID = o.recordedName(prompt.ID, i, ids)
		prompt.Header = o.Text(prompt.Header)
		prompt.Question = o.Text(prompt.Question)
		if !prompt.Kind.IsNumeric() {
			prompt.Kind = worker.AnswerKind(o.Text(string(prompt.Kind)))
		}
		choices := make(map[string]bool, len(prompt.Options))
		for _, option := range prompt.Options {
			choices[option.Label], choices[option.Answer()] = true, true
		}
		prompt.Options = slices.Clone(prompt.Options)
		for j := range prompt.Options {
			option := &prompt.Options[j]
			option.Label = o.recordedName(option.Label, j, choices)
			option.Description = o.Text(option.Description)
			if option.Value != nil {
				value := o.recordedName(*option.Value, j, choices)
				option.Value = &value
			}
		}
	}
	return prompts
}

func (o *runtimeOutput) recordedName(name string, index int, reserved map[string]bool) string {
	text := o.Text(name)
	if text == name {
		return name
	}
	// A runtime can also supply a literal label that looks like a masked choice.
	alias := strings.TrimSpace(fmt.Sprintf("[%d] %s", index+1, text))
	for reserved[alias] {
		alias = "_" + alias
	}
	return alias
}

// Accept the displayed identifiers as well as the runtime's originals.
func (pending pendingQuestion) runtimeAnswers(question Question, answers worker.QuestionAnswers) (worker.QuestionAnswers, error) {
	raw := maps.Clone(answers)
	for i, shown := range question.Prompts {
		original := pending.original[i]
		if values, ok := raw[shown.ID]; ok && shown.ID != original.ID {
			if _, duplicate := raw[original.ID]; duplicate {
				return nil, worker.InvalidAnswer("answer each prompt once")
			}
			delete(raw, shown.ID)
			raw[original.ID] = values
		}
		if len(raw[original.ID]) == 0 || len(shown.Options) == 0 {
			continue
		}
		values := slices.Clone(raw[original.ID])
		for k, value := range values {
			value = strings.TrimSpace(value)
			for j, option := range shown.Options {
				switch value {
				case option.Answer():
					values[k] = original.Options[j].Answer()
				case option.Label:
					values[k] = original.Options[j].Label
				}
			}
		}
		raw[original.ID] = values
	}
	return validateAnswers(Question{Prompts: pending.original}, raw)
}

func (q Question) recordedAnswers(filter redact.Filter, original []worker.QuestionPrompt, answers worker.QuestionAnswers) worker.QuestionAnswers {
	if len(answers) == 0 {
		return nil
	}
	recorded := make(worker.QuestionAnswers, len(answers))
	for i, prompt := range original {
		if prompt.IsSecret {
			continue
		}
		shown := q.Prompts[i]
		for _, value := range answers[prompt.ID] {
			text := filter.Text(value)
			for j, option := range prompt.Options {
				if option.Answer() == value {
					text = shown.Options[j].Answer()
					break
				}
			}
			recorded[shown.ID] = append(recorded[shown.ID], text)
		}
	}
	return recorded
}

func (s *Service) answerPendingQuestion(pending pendingQuestion, answers worker.QuestionAnswers, source, label string) error {
	question := pending.request.request.Questions[pending.index]
	checked, err := pending.runtimeAnswers(question, answers)
	if err != nil {
		return withAllowedOptions(question, pending.filter.Error(err))
	}

	// A refused answer was never sent. An ambiguous write failure retires
	// the callback rather than sending twice.
	if err := pending.respond(checked); err != nil {
		err = pending.filter.Error(err)
		if errors.Is(err, worker.ErrInvalidAnswer) {
			return withAllowedOptions(question, err)
		}

		s.finishQuestion(pending, "expired", questionWriteFailed, "", "", nil)
		return fmt.Errorf("%w: %w", pending.request.request.Questions[pending.index].endedError(pending.request.request.Status), err)
	}

	recorded := question.recordedAnswers(pending.filter, pending.original, checked)
	s.finishQuestion(pending, "answered", "", source, pending.filter.Text(label), recorded)
	return nil
}

// DeclineQuestion explicitly declines a pending question on runtimes that
// support it. The waiting request continues without an answer.
func (s *Service) DeclineQuestion(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	pending, exists := s.pendingQuestions[id]
	if !exists {
		return s.closedQuestionErrorLocked(id)
	}
	return s.declinePendingQuestion(pending, questionAnsweredByUser, "")
}

func (s *Service) declinePendingQuestion(pending pendingQuestion, source, reason string) error {
	if pending.decline == nil {
		return errors.New("the worker's runtime does not support declining a question; answer it instead")
	}

	if err := pending.decline(); err != nil {
		s.finishQuestion(pending, "expired", questionWriteFailed, "", "", nil)
		return pending.filter.Error(err)
	}

	s.finishQuestion(pending, "declined", reason, source, "", nil)
	return nil
}

func withAllowedOptions(question Question, err error) error {
	var prompts []string
	for _, prompt := range question.Prompts {
		if len(prompt.Options) == 0 || prompt.IsSecret {
			continue
		}
		var options []string
		for _, option := range prompt.Options {
			description := option.Label
			if value := option.Answer(); value != option.Label {
				description += " (" + value + ")"
			}
			options = append(options, description)
		}
		prompts = append(prompts, prompt.Header+": "+strings.Join(options, ", "))
	}

	if len(prompts) == 0 {
		return err
	}

	return fmt.Errorf("%w; allowed options: %s", err, strings.Join(prompts, "; "))
}

// validateAnswers checks the answers against the prompts and returns them
// without the empty answers of optional prompts.
func validateAnswers(question Question, answers worker.QuestionAnswers) (worker.QuestionAnswers, error) {
	for id := range answers {
		if !slices.ContainsFunc(question.Prompts, func(prompt worker.QuestionPrompt) bool { return prompt.ID == id }) {
			return nil, worker.InvalidAnswer("answer only the prompts shown")
		}
	}

	checked := make(worker.QuestionAnswers, len(question.Prompts))
	for _, prompt := range question.Prompts {
		values := slices.DeleteFunc(slices.Clone(answers[prompt.ID]), func(value string) bool { return strings.TrimSpace(value) == "" })
		for i, value := range values {
			values[i] = optionValue(prompt.Options, strings.TrimSpace(value))
		}
		if len(values) == 0 {
			if !prompt.Optional {
				return nil, worker.InvalidAnswer("answer each prompt")
			}
			continue
		}

		if err := validateAnswer(prompt, values); err != nil {
			return nil, err
		}
		checked[prompt.ID] = values
	}

	return checked, nil
}

func optionValue(options []worker.QuestionOption, value string) string {
	for _, option := range options {
		if option.Answer() == value {
			return value
		}
	}
	for _, option := range options {
		if option.Label == value {
			return option.Answer()
		}
	}
	return value
}

func validateAnswer(prompt worker.QuestionPrompt, values []string) error {
	if len(values) > 1 && !prompt.Multiple {
		return worker.InvalidAnswer("choose one answer for %s", prompt.Header)
	}

	seen := make(map[string]bool, len(values))
	typed := 0
	for _, value := range values {
		if seen[value] {
			return worker.InvalidAnswer("give each answer once for %s", prompt.Header)
		}
		seen[value] = true

		if slices.ContainsFunc(prompt.Options, func(option worker.QuestionOption) bool { return option.Answer() == value }) {
			continue
		}
		if len(prompt.Options) != 0 && !prompt.IsOther {
			return worker.InvalidAnswer("choose an option for %s", prompt.Header)
		}

		typed++
		if prompt.Kind.IsNumeric() {
			if _, _, err := prompt.Kind.ParseNumber(prompt.Header, value); err != nil {
				return err
			}
		}
	}
	if typed > 1 {
		return worker.InvalidAnswer("add at most one answer of your own for %s", prompt.Header)
	}

	return nil
}

func (s *Service) expireQuestionsLocked(request *requestRun) {
	for _, pending := range s.pendingQuestions {
		if pending.request == request {
			s.finishQuestion(pending, "expired", questionRequestEnded, "", "", nil)
		}
	}
}

func (s *Service) finishQuestion(pending pendingQuestion, state, reason, source, label string, answers worker.QuestionAnswers) {
	request := &pending.request.request
	request.Questions = slices.Clone(request.Questions)
	question := &request.Questions[pending.index]
	delete(s.pendingQuestions, question.ID)
	question.State, question.EndReason = state, reason
	question.AnsweredBy, question.AnswerConversationLabel = source, label
	if source != "" {
		question.AnsweredAt = time.Now()
	}
	question.Answers = answers

	s.updateBlockingStatus(pending.worker)
	s.persistProgress(pending.request)
}

func (s *Service) updateBlockingStatus(worker *workerRun) {
	wasWorking := worker.worker.Status == working
	for _, pending := range s.pendingApprovals {
		if pending.worker == worker {
			worker.worker.Status = "awaiting approval"
			return
		}
	}

	for _, pending := range s.pendingQuestions {
		if pending.worker == worker {
			worker.worker.Status = "awaiting answer"
			return
		}
	}

	worker.worker.Status = working
	if worker.active != nil {
		// The wait for the user is over. The model's silence is measured from
		// here, not from the event before the wait.
		s.noteModelEventLocked(worker, worker.active)
		if !wasWorking && worker.active.request.hasForegroundTool() {
			s.advanceToolProgressLocked(worker.active)
			s.notifyDeliveryLocked()
		}
	}
}
