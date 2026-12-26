package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func questionModel(prompts ...codex.QuestionPrompt) model {
	return questionModelAt(80, prompts...)
}

func questionModelAt(width int, prompts ...codex.QuestionPrompt) model {
	m := testModel(width, 30)
	request := m.data.Requests["r2"]
	request.Questions = []core.Question{{ID: "question-one", State: "pending", Prompts: prompts}}
	m.data.Requests["r2"] = request
	m.openQuestion("r2", "question-one")

	return m
}

func typeText(m model, text string) model {
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(text)})
	return next.(model)
}

func space(m model) model {
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}})
	return next.(model)
}

func choices(labels ...string) []codex.QuestionOption {
	options := make([]codex.QuestionOption, len(labels))
	for i, label := range labels {
		options[i] = codex.QuestionOption{Label: label}
	}

	return options
}

func TestMultipleChoiceQuestionCollectsSelectedOptionsAndOwnAnswer(t *testing.T) {
	m := questionModel(
		codex.QuestionPrompt{ID: "extras", Question: "Which extras?", Multiple: true, Optional: true, IsOther: true, Options: choices("A", "B", "C")},
		codex.QuestionPrompt{ID: "last", Question: "Anything else?"},
	)
	find(t, m, "Space selects an option")
	find(t, m, "[ ] A")

	m = space(m)
	m = shortcut(m, tea.KeyDown)
	m = shortcut(m, tea.KeyDown)
	m = space(m)
	find(t, m, "[x] A")
	find(t, m, "[ ] B")
	find(t, m, "[x] C")

	// The text row takes typed spaces instead of toggling.
	m = shortcut(m, tea.KeyDown)
	m = typeText(m, "my")
	m = space(m)
	m = typeText(m, "own")
	find(t, m, "my own")

	m = shortcut(m, tea.KeyEnter)
	if got := m.question.answers["extras"]; len(got) != 3 || got[0] != "A" || got[1] != "C" || got[2] != "my own" {
		t.Fatalf("answers = %v", m.question.answers)
	}
	if m.question.prompt != 1 || len(m.question.selected) != 0 {
		t.Fatalf("the next prompt must start without a selection: prompt %d, selected %v", m.question.prompt, m.question.selected)
	}
}

func TestRequiredMultipleChoiceQuestionNeedsASelection(t *testing.T) {
	m := questionModel(
		codex.QuestionPrompt{ID: "extras", Question: "Which extras?", Multiple: true, Options: choices("A", "B")},
		codex.QuestionPrompt{ID: "last", Question: "Anything else?"},
	)

	m = shortcut(m, tea.KeyEnter)
	if m.question.prompt != 0 || len(m.question.answers) != 0 {
		t.Fatalf("an empty selection advanced: %+v", m.question)
	}
	find(t, m, "Select at least one answer")

	m = space(m)
	m = shortcut(m, tea.KeyEnter)
	if m.question.prompt != 1 || len(m.question.answers["extras"]) != 1 {
		t.Fatalf("a selected option was not accepted: %+v", m.question)
	}
}

func TestOptionalQuestionCanBeLeftEmpty(t *testing.T) {
	for _, test := range []struct {
		name   string
		prompt codex.QuestionPrompt
		keys   []tea.KeyType
		find   string
	}{
		{
			name:   "empty text row",
			prompt: codex.QuestionPrompt{ID: "first", Question: "Pick one.", Optional: true, IsOther: true, Options: choices("A", "B")},
			keys:   []tea.KeyType{tea.KeyDown, tea.KeyDown, tea.KeyEnter},
			find:   "leave it empty to skip",
		},
		{
			name:   "free text",
			prompt: codex.QuestionPrompt{ID: "first", Question: "Say something.", Optional: true},
			keys:   []tea.KeyType{tea.KeyEnter},
			find:   "leave it empty to skip",
		},
		{
			name:   "skip row",
			prompt: codex.QuestionPrompt{ID: "first", Question: "Pick one.", Optional: true, Options: choices("A", "B")},
			keys:   []tea.KeyType{tea.KeyDown, tea.KeyDown, tea.KeyEnter},
			find:   "Skip this question",
		},
		{
			name:   "empty multiple choice",
			prompt: codex.QuestionPrompt{ID: "first", Question: "Pick some.", Optional: true, Multiple: true, Options: choices("A", "B")},
			keys:   []tea.KeyType{tea.KeyEnter},
			find:   "optional",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := questionModel(test.prompt, codex.QuestionPrompt{ID: "last", Question: "Anything else?"})
			for _, key := range test.keys[:len(test.keys)-1] {
				m = shortcut(m, key)
			}
			find(t, m, test.find)
			m = shortcut(m, test.keys[len(test.keys)-1])

			if _, answered := m.question.answers["first"]; answered || m.question.prompt != 1 {
				t.Fatalf("skipping left an answer or stayed on the prompt: prompt %d, answers %v", m.question.prompt, m.question.answers)
			}
		})
	}
}

func TestRequiredQuestionStillNeedsAnAnswer(t *testing.T) {
	m := questionModel(
		codex.QuestionPrompt{ID: "first", Question: "Say something."},
		codex.QuestionPrompt{ID: "last", Question: "Anything else?"},
	)

	m = shortcut(m, tea.KeyEnter)
	if m.question.prompt != 0 {
		t.Fatal("an empty required answer advanced")
	}

	m = typeText(m, "  Hello  ")
	m = shortcut(m, tea.KeyEnter)
	if got := m.question.answers["first"]; len(got) != 1 || got[0] != "Hello" {
		t.Fatalf("answers = %v", m.question.answers)
	}
}

func TestRequiredQuestionExplainsWhyEnterDoesNothing(t *testing.T) {
	tests := []struct {
		name   string
		prompt codex.QuestionPrompt
		want   string
	}{
		{"text only", codex.QuestionPrompt{ID: "a", Question: "Say something."}, "Type an answer."},
		{"options and text row", codex.QuestionPrompt{ID: "a", Question: "Which?", IsOther: true, Options: []codex.QuestionOption{{Label: "One"}}}, "Choose an answer or type your own."},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			m := questionModel(test.prompt)
			// Move off the first option so nothing is selected.
			if len(test.prompt.Options) > 0 {
				m = shortcut(m, tea.KeyDown)
			}
			m = shortcut(m, tea.KeyEnter)
			if m.question.prompt != 0 || m.question.err == nil {
				t.Fatalf("prompt = %d, err = %v", m.question.prompt, m.question.err)
			}
			if text := strings.Join(screen(m), "\n"); !strings.Contains(text, test.want) {
				t.Fatalf("screen lacks %q:\n%s", test.want, text)
			}
		})
	}
}

func TestQuestionFooterOffersDeclineOnlyWhenTheRuntimeSupportsIt(t *testing.T) {
	for _, width := range []int{64, 80, 120} {
		for _, declinable := range []bool{false, true} {
			m := questionModelAt(width, codex.QuestionPrompt{ID: "one", Question: "Which option?"})
			m.question.question.Declinable = declinable

			text := strings.Join(screen(m), "\n")
			if !strings.Contains(text, "Esc back") {
				t.Errorf("%d columns, declinable %v: Esc back left the footer:\n%s", width, declinable, text)
			}
			if got := strings.Contains(text, "Ctrl+X decline"); got != declinable {
				t.Errorf("%d columns, declinable %v: decline shown = %v", width, declinable, got)
			}
		}
	}
}

func TestControlXDeclinesOnlyDeclinableQuestions(t *testing.T) {
	m := questionModel(codex.QuestionPrompt{ID: "one", Question: "Which option?"})
	if next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlX}); cmd != nil || next.(model).question.submitting {
		t.Fatal("ctrl+x tried to decline a question the runtime cannot decline")
	}

	m.question.question.Declinable = true
	// Submission needs a connected client. This test checks the command
	// before execution and never dials a socket.
	m.client = &local.Client{}
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlX})
	if cmd == nil || !next.(model).question.submitting {
		t.Fatal("ctrl+x did not decline a declinable question")
	}
}

func TestInvalidNumberIsCaughtOnItsOwnPrompt(t *testing.T) {
	m := questionModel(
		codex.QuestionPrompt{ID: "count", Header: "Count", Question: "How many?", Kind: worker.AnswerInteger},
		codex.QuestionPrompt{ID: "last", Question: "Anything else?"},
	)

	m = typeText(m, "abc")
	m = shortcut(m, tea.KeyEnter)
	if m.question.prompt != 0 || m.question.err == nil {
		t.Fatalf("an invalid number must keep its prompt open with an error: prompt %d, err %v", m.question.prompt, m.question.err)
	}
	find(t, m, "enter a whole number for Count")

	m = shortcut(m, tea.KeyBackspace)
	m = shortcut(m, tea.KeyBackspace)
	m = shortcut(m, tea.KeyBackspace)
	m = typeText(m, "42")
	m = shortcut(m, tea.KeyEnter)
	if m.question.prompt != 1 || m.question.err != nil || m.question.answers["count"][0] != "42" {
		t.Fatalf("a corrected number must move on: prompt %d, err %v, answers %v", m.question.prompt, m.question.err, m.question.answers)
	}
}

func TestQuestionFormClosesAndHistoryShowsTheCoordinatorAnswer(t *testing.T) {
	m := questionModelAt(120, codex.QuestionPrompt{ID: "format", Header: "Format", Question: "Which output?"})
	m = typeText(m, "My draft")
	snapshot := m.data
	request := snapshot.Requests["r2"]
	request.Questions = []core.Question{{
		ID: "question-one", State: "answered", AnsweredBy: "coordinating agent", AnswerConversationLabel: "Release planning",
		Prompts: request.Questions[0].Prompts, Answers: worker.QuestionAnswers{"format": {"Markdown"}},
	}}
	snapshot.Requests["r2"] = request

	m.applySnapshot(snapshot)

	if m.question != nil {
		t.Fatal("answered question form is still open")
	}
	find(t, m, "answered by conversation Release planning")
	find(t, m, "Format: Markdown")
	view := strings.Join(screen(m), "\n")
	if strings.Contains(view, "My draft") || strings.Contains(view, "send answer") {
		t.Fatalf("answer form is still visible:\n%s", view)
	}

	m = shortcut(m, tea.KeyEsc)
	m = typeText(m, "Follow up")
	if got := string(m.drafts[m.data.Workers[m.selected].ID].text); got != "Follow up" {
		t.Fatalf("message draft = %q", got)
	}

	m.openQuestion("r2", "question-one")
	find(t, m, "Format: Markdown")
}
