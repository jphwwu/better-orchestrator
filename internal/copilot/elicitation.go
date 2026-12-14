package copilot

import (
	"encoding/json"
	"errors"

	"github.com/jphwwu/better-orchestrator/internal/elicitation"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func (t *turn) handleElicitation(event message) {
	if len(event.ID) == 0 {
		return
	}
	if t.isCanceled() || t.req.Cancel.Err() != nil {
		_ = t.session.conn.answer(event.ID, object{"action": "cancel"})
		return
	}

	var request struct {
		SessionID       string          `json:"sessionId"`
		Mode            string          `json:"mode"`
		Message         string          `json:"message"`
		RequestedSchema json.RawMessage `json:"requestedSchema"`
	}
	if !decode(event.Params, &request) || request.SessionID != t.session.sessionID {
		_ = t.session.conn.answer(event.ID, object{"action": "decline"})
		return
	}

	observer := t.req.Questions
	id := string(event.ID)
	form, err := elicitation.Parse(request.Message, request.RequestedSchema, "")
	if t.req.Descriptor.NoQuestions || request.Mode != "form" || err != nil || observer == nil || observer.Pending == nil {
		_ = t.session.conn.answer(event.ID, object{"action": "decline"})
		if observer != nil && observer.Rejected != nil {
			observer.Rejected(id, []worker.QuestionPrompt{{ID: "form", Header: "Declined form", Question: request.Message}})
		}
		return
	}

	form.LeadWith(request.Message)

	t.formsMu.Lock()
	if _, repeated := t.forms[id]; repeated {
		t.formsMu.Unlock()
		return
	}
	if t.forms == nil {
		t.forms = make(map[string]bool)
	}
	t.forms[id] = true
	t.formsMu.Unlock()

	observer.Pending(id, form.Prompts(), func(answers worker.QuestionAnswers) error {
		content, err := form.Content(answers)
		if err != nil {
			return err
		}
		return t.answerForm(id, object{"action": "accept", "content": content})
	}, func() error {
		return t.answerForm(id, object{"action": "decline"})
	})
}

// answerForm and endForms serialize form responses. The service calls
// answerForm under its own lock, so the turn never holds formsMu when
// publishing a question through the observer.
func (t *turn) answerForm(id string, result object) error {
	t.formsMu.Lock()
	defer t.formsMu.Unlock()
	if !t.forms[id] || t.req.Cancel.Err() != nil {
		return errors.New("the Copilot CLI form is no longer pending")
	}
	t.forms[id] = false
	return t.session.conn.answer(json.RawMessage(id), result)
}

func (t *turn) endForms(action string) {
	t.formsMu.Lock()
	defer t.formsMu.Unlock()
	for id, pending := range t.forms {
		if pending {
			_ = t.session.conn.answer(json.RawMessage(id), object{"action": action})
		}
	}
	t.forms = nil
}
