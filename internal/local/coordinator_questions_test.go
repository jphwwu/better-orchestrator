package local

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestCoordinatorQuestionAgainstOldServiceGivesUpdateHint(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/questions/question/answer" {
			t.Errorf("answer path = %q", r.URL.Path)
		}
		writeError(w, http.StatusForbidden, errors.New("only the TUI can answer worker questions"))
	})
	client := &Client{actor: coordinator, http: &http.Client{Transport: profileTestTransport{Handler: handler}}}

	err := client.AnswerCoordinatorQuestion(t.Context(), core.AnswerQuestionInput{
		RequestID: "request", QuestionID: "question", Answers: worker.QuestionAnswers{"db": {"pg"}},
	})
	if err == nil || !strings.Contains(err.Error(), "the shared service runs an older build; update it") {
		t.Fatalf("old service error = %v", err)
	}
}
