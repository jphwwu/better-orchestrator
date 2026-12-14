package elicitation

import (
	"encoding/json"
	"testing"
)

// Copilot asks in the message and describes the field; the user needs both.
func TestLeadWithKeepsTheMessageNextToTheDescription(t *testing.T) {
	const described = `{"type":"object","properties":{
		"color":{"type":"string","description":"Choose one color.","enum":["red","green"]},
		"shade":{"type":"string","description":"How dark?"}}}`
	const bare = `{"type":"object","properties":{"color":{"type":"string","enum":["red","green"]}}}`
	for _, test := range []struct {
		name, schema string
		want         []string
	}{
		{"described fields", described, []string{"Which color do you prefer?\nChoose one color.", "How dark?"}},
		{"no description", bare, []string{"Which color do you prefer?"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			const message = "Which color do you prefer?"
			form, err := Parse(message, json.RawMessage(test.schema), "")
			if err != nil {
				t.Fatal(err)
			}
			form.LeadWith(message)
			prompts := form.Prompts()
			if len(prompts) != len(test.want) {
				t.Fatalf("prompts = %+v", prompts)
			}
			for i, want := range test.want {
				if prompts[i].Question != want {
					t.Errorf("question %d = %q, want %q", i, prompts[i].Question, want)
				}
			}
		})
	}
}
