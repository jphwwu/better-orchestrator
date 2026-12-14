package copilot

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestCopilotFormAdvertisesAndDeliversAnAnswer(t *testing.T) {
	f := newFixture(t)
	session, d := f.openWorker(t)
	var seen observed
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	req := seen.request(f, d, copilottest.QuestionTask, ctx)
	var prompts []worker.QuestionPrompt
	var answerErr error
	req.Questions = &worker.QuestionObserver{Pending: func(_ string, p []worker.QuestionPrompt, answer func(worker.QuestionAnswers) error, _ func() error) {
		prompts = p
		answerErr = answer(worker.QuestionAnswers{"branch": {"dev"}})
	}}
	_, reply, err := (Backend{}).Run(session, req)
	if err != nil || answerErr != nil || reply != "Continuing after the form." {
		t.Fatalf("turn = %q, %v; answer error = %v", reply, err, answerErr)
	}
	if len(prompts) != 1 || prompts[0].ID != "branch" || prompts[0].Question != "Which branch should I use?\nChoose one branch." ||
		len(prompts[0].Options) != 2 || prompts[0].Options[1].Label != "Development branch" || prompts[0].Options[1].Answer() != "dev" {
		t.Errorf("question prompts = %+v", prompts)
	}
	checkFormWire(t, f, true, "{\"action\":\"accept\",\"content\":{\"branch\":\"dev\"}}")
}

func TestCopilotNoQuestionsOmitsTheCapabilityAndDeclinesAnUnexpectedForm(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor("gpt-6.2-sol")
	d.NoQuestions = true
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	var seen observed
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	req := seen.request(f, d, copilottest.EnumQuestionTask, ctx)
	var pending, rejected bool
	req.Questions = &worker.QuestionObserver{
		Pending: func(string, []worker.QuestionPrompt, func(worker.QuestionAnswers) error, func() error) {
			pending = true
		},
		Rejected: func(string, []worker.QuestionPrompt) { rejected = true },
	}
	_, reply, err := (Backend{}).Run(session, req)
	if err != nil || reply != "Continuing after the form." || pending || !rejected {
		t.Fatalf("turn = %q, %v; pending = %t, rejected = %t", reply, err, pending, rejected)
	}
	checkFormWire(t, f, false, `{"action":"decline"}`)
}

func checkFormWire(t *testing.T, f *fixture, advertised bool, answer string) {
	t.Helper()
	var form json.RawMessage
	var answers []string
	var initialized bool
	for _, event := range f.entries() {
		switch {
		case event.Method == "initialize":
			initialized = true
			var params struct {
				ClientCapabilities struct {
					Elicitation struct{ Form json.RawMessage }
				}
			}
			if err := json.Unmarshal(event.Params, &params); err != nil {
				t.Fatal(err)
			}
			form = params.ClientCapabilities.Elicitation.Form
		case event.Method == "" && event.Result != nil:
			answers = append(answers, string(event.Result))
		}
	}
	if !initialized || (advertised && string(form) != "{}") || (!advertised && form != nil) {
		t.Errorf("form capability = %s, want advertised = %t", form, advertised)
	}
	if len(answers) != 1 || answers[0] != answer {
		t.Errorf("answers to the form = %q, want %s", answers, answer)
	}
}
