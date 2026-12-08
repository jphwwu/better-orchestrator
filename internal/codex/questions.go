package codex

import (
	"encoding/json"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// QuestionPrompt is one structured prompt a worker asks in place.
type QuestionPrompt = worker.QuestionPrompt

// QuestionOption is one selectable answer of a QuestionPrompt.
type QuestionOption = worker.QuestionOption

// QuestionObserver associates structured questions with one request.
type QuestionObserver = worker.QuestionObserver

func (s *Session) handleQuestion(event message, respond func(any) error) error {
	var params struct {
		ThreadID  string           `json:"threadId"`
		TurnID    string           `json:"turnId"`
		Questions []QuestionPrompt `json:"questions"`
	}

	err := json.Unmarshal(event.Params, &params)
	turn := s.turn
	if err != nil || turn == nil || !turn.started || turn.status != "" || turn.questions == nil ||
		params.ThreadID != turn.threadID || params.TurnID != turn.turnID || !validQuestions(params.Questions) {
		return s.send(message{ID: event.ID, Error: &rpcError{Code: -32602, Message: "Invalid or inactive worker question"}})
	}

	turn.questions.Pending(string(event.ID), params.Questions, func(answers worker.QuestionAnswers) error {
		type answer struct {
			Answers []string `json:"answers"`
		}
		response := struct {
			Answers map[string]answer `json:"answers"`
		}{Answers: make(map[string]answer, len(answers))}

		for id, values := range answers {
			response.Answers[id] = answer{Answers: values}
		}

		return respond(response)
	}, nil)

	return nil
}

func validQuestions(prompts []QuestionPrompt) bool {
	if len(prompts) == 0 {
		return false
	}

	ids := make(map[string]bool, len(prompts))
	for _, prompt := range prompts {
		if prompt.ID == "" || prompt.Question == "" || ids[prompt.ID] {
			return false
		}
		ids[prompt.ID] = true
	}

	return true
}
