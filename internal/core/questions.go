package core

import (
	"crypto/rand"
	"errors"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type Question struct {
	ID          string    `json:"id"`
	RequestedAt time.Time `json:"requested_at"`
	State       string    `json:"state"`
	// Declinable reports whether the worker's runtime accepts an explicit
	// decline for this question. Codex questions cannot be declined.
	Declinable bool                    `json:"declinable,omitempty"`
	Prompts    []worker.QuestionPrompt `json:"prompts"`
}

type pendingQuestion struct {
	worker  *workerRun
	request *requestRun
	index   int
	respond func(worker.QuestionAnswers) error
	decline func() error
}

func (s *Service) questionObserver(run *workerRun, request *requestRun) *worker.QuestionObserver {
	ids := make(map[string]string)
	return &worker.QuestionObserver{
		Pending: func(serverID string, prompts []worker.QuestionPrompt, respond func(worker.QuestionAnswers) error, decline func() error) {
			s.mu.Lock()
			defer s.mu.Unlock()

			if request.isCanceled() || ids[serverID] != "" {
				return
			}

			question := Question{ID: "question_" + rand.Text(), RequestedAt: time.Now(), State: "pending", Declinable: decline != nil, Prompts: prompts}
			ids[serverID] = question.ID
			index := len(request.request.Questions)
			request.request.Questions = append(slices.Clone(request.request.Questions), question)
			pending := pendingQuestion{worker: run, request: request, index: index, respond: respond, decline: decline}
			s.pendingQuestions[question.ID] = pending
			s.updateBlockingStatus(run)

			if err := s.persist(run.worker, request.request); err != nil {
				log.Printf("record pending question %s: %v", question.ID, err)
				// A decline lets the worker continue. An empty answer is
				// refused by forms with a required field and would leave
				// the runtime waiting.
				if decline != nil {
					_ = decline()
				} else {
					_ = respond(nil)
				}
				s.finishQuestion(question.ID, pending, "expired")
				return
			}

			s.announceAttentionLocked(run.worker, AttentionQuestion)
		},
		Rejected: func(serverID string, prompts []worker.QuestionPrompt) {
			s.mu.Lock()
			defer s.mu.Unlock()

			if request.isCanceled() || ids[serverID] != "" {
				return
			}

			question := Question{ID: "question_" + rand.Text(), RequestedAt: time.Now(), State: "declined", Prompts: prompts}
			ids[serverID] = question.ID
			request.request.Questions = append(slices.Clone(request.request.Questions), question)
			s.persistProgress(run, request)
		},
		Resolved: func(serverID string) {
			s.mu.Lock()
			defer s.mu.Unlock()

			id := ids[serverID]
			if pending, exists := s.pendingQuestions[id]; exists {
				s.finishQuestion(id, pending, "expired")
			}
			delete(ids, serverID)
		},
	}
}

func (s *Service) AnswerQuestion(id string, answers worker.QuestionAnswers) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	pending, exists := s.pendingQuestions[id]
	if !exists {
		return errors.New("question is no longer pending")
	}

	question := pending.request.request.Questions[pending.index]
	answers, err := validateAnswers(question, answers)
	if err != nil {
		return err
	}

	// An ambiguous write failure retires the callback rather than sending twice.
	// A refused answer was never sent, so the user can correct it.
	if err := pending.respond(answers); err != nil {
		if errors.Is(err, worker.ErrInvalidAnswer) {
			return err
		}

		s.finishQuestion(id, pending, "expired")
		return err
	}

	s.finishQuestion(id, pending, "answered")
	return nil
}

// DeclineQuestion explicitly declines a pending question on runtimes that
// support it. The waiting request continues without an answer.
func (s *Service) DeclineQuestion(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	pending, exists := s.pendingQuestions[id]
	if !exists {
		return errors.New("question is no longer pending")
	}
	if pending.decline == nil {
		return errors.New("the worker's runtime does not support declining a question; answer it instead")
	}

	if err := pending.decline(); err != nil {
		s.finishQuestion(id, pending, "expired")
		return err
	}

	s.finishQuestion(id, pending, "declined")
	return nil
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
			values[i] = strings.TrimSpace(value)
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
	for id, pending := range s.pendingQuestions {
		if pending.request == request {
			s.finishQuestion(id, pending, "expired")
		}
	}
}

func (s *Service) finishQuestion(id string, pending pendingQuestion, state string) {
	delete(s.pendingQuestions, id)
	pending.request.request.Questions = slices.Clone(pending.request.request.Questions)
	pending.request.request.Questions[pending.index].State = state
	s.updateBlockingStatus(pending.worker)
	s.persistProgress(pending.worker, pending.request)
}

func (s *Service) updateBlockingStatus(worker *workerRun) {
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
	}
}
