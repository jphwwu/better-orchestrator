package main

import (
	"reflect"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestCLIAnswerParsesSingleTextOrPromptValues(t *testing.T) {
	input, err := parseAnswerArgs([]string{"request", "--text", "Use SQLite."})
	if err != nil || input.RequestID != "request" || input.Text == nil || *input.Text != "Use SQLite." {
		t.Fatalf("text answer = %+v, %v", input, err)
	}

	input, err = parseAnswerArgs([]string{"request", "--question", "question", "--answer", "db=pg", "--answer", "extras=A", "--answer", "extras=B=2"})
	want := worker.QuestionAnswers{"db": {"pg"}, "extras": {"A", "B=2"}}
	if err != nil || input.QuestionID != "question" || input.Text != nil || !reflect.DeepEqual(input.Answers, want) {
		t.Fatalf("structured answer = %+v, %v; want %v", input, err, want)
	}

	for _, args := range [][]string{
		{"request"}, {"request", "--answer", "invalid"}, {"request", "--answer", "=value"},
		{"request", "--text", "x", "--answer", "db=pg"},
	} {
		if _, err := parseAnswerArgs(args); err == nil {
			t.Errorf("parsed invalid answer %v", args)
		}
	}
}
