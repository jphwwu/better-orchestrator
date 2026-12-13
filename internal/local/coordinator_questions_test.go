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
	if err == nil || !strings.Contains(err.Error(), "the shared service runs an older build; update the service: better-orchestrator update") {
		t.Fatalf("old service error = %v", err)
	}
}

func TestNoQuestionsAgainstOldServiceGivesUpdateHint(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		problem := `json: unknown field "no_questions"`
		if r.Method == http.MethodGet {
			problem = "read worker profiles: " + problem
		}
		writeError(w, http.StatusBadRequest, errors.New(problem))
	})
	client := &Client{actor: coordinator, http: &http.Client{Transport: profileTestTransport{Handler: handler}}}
	enabled := true

	_, startErr := client.Start(t.Context(), core.StartInput{Repository: "/repo", Task: "Review", NoQuestions: &enabled})
	_, previewErr := client.PreviewWorkerStart(t.Context(), core.WorkerStartOptions{NoQuestions: &enabled})
	_, saveErr := client.SaveWorkerProfile(t.Context(), core.WorkerProfileInput{Name: "unattended", NoQuestions: &enabled})
	_, listErr := client.ListWorkerProfiles(t.Context())
	for _, err := range []error{startErr, previewErr, saveErr, listErr} {
		if err == nil || !strings.Contains(err.Error(), "the shared service runs an older build; update the service: better-orchestrator update") {
			t.Fatalf("old service error = %v", err)
		}
	}
}
