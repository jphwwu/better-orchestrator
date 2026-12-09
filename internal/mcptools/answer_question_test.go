package mcptools

import (
	"context"
	"reflect"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/worker"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type questionCoordinator struct {
	Coordinator
	input core.AnswerQuestionInput
}

func (c *questionCoordinator) AnswerCoordinatorQuestion(_ context.Context, input core.AnswerQuestionInput) error {
	c.input = input
	return nil
}

func TestMCPAnswerQuestionAcceptsStringsAndArrays(t *testing.T) {
	coordinator := &questionCoordinator{}
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	host, err := newServer(coordinator, nil, nil).Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()

	client, err := mcp.NewClient(&mcp.Implementation{Name: "question-fixture", Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "answer_question",
		Arguments: map[string]any{
			"request_id": "request", "question_id": "question",
			"answers": map[string]any{"db": "Postgres", "extras": []string{"A", "B"}},
		},
	})
	want := core.AnswerQuestionInput{
		RequestID: "request", QuestionID: "question",
		Answers: worker.QuestionAnswers{"db": {"Postgres"}, "extras": {"A", "B"}},
	}
	if err != nil || result.IsError || !reflect.DeepEqual(coordinator.input, want) {
		t.Fatalf("answer result = %+v, %v; input = %+v, want %+v", result, err, coordinator.input, want)
	}
}
