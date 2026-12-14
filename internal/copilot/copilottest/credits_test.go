package copilottest

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
)

func TestFakeCopilotFinishesEachModelCallBeforeOnePromptCheckpoint(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COPILOT_HOME", dir)
	t.Setenv(ScenarioVariable, "")
	t.Setenv(LogVariable, "")
	var output bytes.Buffer
	s := &server{
		out: json.NewEncoder(&output), config: map[string]string{"model": "gpt-6.2-sol"},
		sessionID: "credits", directory: dir,
	}
	edit := Step{Edit: filepath.Join(dir, "outside-the-write-grants")}
	task := Steps(edit, edit, edit, edit)
	params, err := json.Marshal(packet{"prompt": []packet{{"text": task}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.prompt(incoming{ID: json.RawMessage("1"), Params: params}); err != nil {
		t.Fatal(err)
	}

	var got, want []string
	d := json.NewDecoder(&output)
	for d.More() {
		var event struct {
			Params struct{ Type string } `json:"params"`
			Result json.RawMessage       `json:"result"`
		}
		if err := d.Decode(&event); err != nil {
			t.Fatal(err)
		}
		switch kind := event.Params.Type; kind {
		case "model.call_start", "model.call_finished", "session.usage_checkpoint", "assistant.idle", "session.idle":
			got = append(got, kind)
		default:
			if event.Result != nil {
				got = append(got, "answer")
			}
		}
	}
	for range 5 {
		want = append(want, "model.call_start", "model.call_finished")
	}
	want = append(want, "session.usage_checkpoint", "assistant.idle", "session.idle", "answer")
	if !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}
