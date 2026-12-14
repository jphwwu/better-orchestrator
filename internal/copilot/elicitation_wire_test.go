package copilot

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestCopilotInitializeAdvertisesFormsOnlyWithQuestionsEnabled(t *testing.T) {
	for _, test := range []struct {
		name        string
		noQuestions bool
	}{
		{name: "questions allowed"},
		{name: "questions disabled", noQuestions: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			defer writer.Close()

			conn := &connection{input: writer, messages: make(chan message, 1)}
			// A version refusal ends the handshake after initialize.
			conn.messages <- message{ID: json.RawMessage("1"), Result: json.RawMessage(`{"protocolVersion":0}`)}
			session := &Session{conn: conn}
			if err := session.initialize(t.Context(), openOptions{noQuestions: test.noQuestions}, policyInputs{}); err == nil {
				t.Fatal("initialize with unsupported ACP version succeeded")
			}
			var request message
			if err := json.NewDecoder(reader).Decode(&request); err != nil || request.Method != "initialize" {
				t.Fatalf("ACP initialize = %+v, %v", request, err)
			}
			var params struct {
				ClientCapabilities struct {
					Elicitation json.RawMessage
				}
			}
			if err := json.Unmarshal(request.Params, &params); err != nil {
				t.Fatal(err)
			}
			want := `{"form":{}}`
			if test.noQuestions {
				want = ""
			}
			if got := string(params.ClientCapabilities.Elicitation); got != want {
				t.Errorf("elicitation capability = %q, want %q", got, want)
			}
		})
	}
}

// Exercise the ACP callbacks over a pipe without opening a process or a
// sandbox. The process fixture separately checks initialize and a full turn.
func TestCopilotFormRepliesOnACP(t *testing.T) {
	for _, test := range []struct {
		name, schema, want            string
		noQuestions, rejects, cancels bool
	}{
		{name: "accept enum", schema: `{"type":"string","enum":["main","dev"]}`, want: `{"action":"accept","content":{"branch":"dev"}}`},
		{name: "user decline", schema: `{"type":"string","enum":["main","dev"]}`, want: `{"action":"decline"}`},
		{name: "unsupported form", schema: `{"type":"object"}`, rejects: true, want: `{"action":"decline"}`},
		{name: "no questions", schema: `{"type":"string"}`, noQuestions: true, rejects: true, want: `{"action":"decline"}`},
		{name: "cancel before session cancel", schema: `{"type":"string"}`, cancels: true, want: `{"action":"cancel"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			defer writer.Close()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var pending, rejected bool
			var answerErr error
			req := worker.Request{
				Cancel: ctx, Descriptor: worker.Descriptor{StartPolicy: worker.StartPolicy{NoQuestions: test.noQuestions}},
				Questions: &worker.QuestionObserver{
					Pending: func(_ string, _ []worker.QuestionPrompt, respond func(worker.QuestionAnswers) error, decline func() error) {
						pending = true
						switch test.name {
						case "accept enum":
							answerErr = respond(worker.QuestionAnswers{"branch": {"dev"}})
						case "user decline":
							answerErr = decline()
						}
					},
					Rejected: func(string, []worker.QuestionPrompt) { rejected = true },
				},
			}
			turn := &turn{session: &Session{sessionID: "test-session", conn: &connection{input: writer}}, req: req}
			turn.handle(message{Method: "elicitation/create", ID: json.RawMessage("7"), Params: json.RawMessage(
				`{"sessionId":"test-session","mode":"form","message":"Which branch?","requestedSchema":{"type":"object","properties":{"branch":` + test.schema + `},"required":["branch"]}}`,
			)})
			if test.cancels {
				cancel()
				turn.cancel()
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			if pending == test.rejects || rejected != test.rejects || answerErr != nil {
				t.Errorf("pending callback = %t, rejected callback = %t, answer error = %v", pending, rejected, answerErr)
			}
			decoder := json.NewDecoder(reader)
			var answer message
			if err := decoder.Decode(&answer); err != nil || string(answer.ID) != "7" || string(answer.Result) != test.want {
				t.Fatalf("ACP answer = %s (ID %s, error %v), decode error %v; want %s", answer.Result, answer.ID, answer.Error, err, test.want)
			}
			if test.cancels {
				var next message
				if err := decoder.Decode(&next); err != nil || next.Method != "session/cancel" {
					t.Fatalf("message after form cancel = %+v, %v", next, err)
				}
			}
		})
	}
}
