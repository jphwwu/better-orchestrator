package opencode

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/elicitation"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// questionToolSchema is the form OpenCode 2.4.1 sends for its question tool
// with a single choice and a multiple choice, captured from the installed CLI.
const questionToolSchema = `{"type":"object","properties":{
	"q0":{"type":"string","title":"Approach","description":"Which approach?","oneOf":[
		{"const":"Safe","title":"Safe","description":"Careful"},{"const":"Bold","title":"Bold","description":"Fast"}]},
	"q0_custom":{"type":"string","title":"Approach (other)","description":"Type your own answer"},
	"q1":{"type":"array","title":"Extras","description":"Which extras?","items":{"anyOf":[
		{"const":"A","title":"A","description":"a"},{"const":"B","title":"B","description":"b"}]}},
	"q1_custom":{"type":"string","title":"Extras (other)","description":"Add your own answer"}},
	"required":[]}`

func mapForm(t *testing.T, schema string) elicitation.Form {
	t.Helper()
	form, err := elicitation.Parse("Questions", json.RawMessage(schema), customSuffix)
	if err != nil {
		t.Fatal(err)
	}

	return form
}

func contentJSON(t *testing.T, form elicitation.Form, answers worker.QuestionAnswers) string {
	t.Helper()
	content, err := form.Content(answers)
	if err != nil {
		t.Fatal(err)
	}

	data, err := json.Marshal(content)
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func TestQuestionToolFormBecomesOptionalPromptsWithAnOtherAnswer(t *testing.T) {
	prompts := mapForm(t, questionToolSchema).Prompts()
	if len(prompts) != 2 {
		t.Fatalf("prompts = %+v", prompts)
	}

	approach, extras := prompts[0], prompts[1]
	if approach.ID != "q0" || approach.Header != "Approach" || approach.Question != "Which approach?" ||
		!approach.IsOther || !approach.Optional || approach.Multiple || len(approach.Options) != 2 ||
		approach.Options[1].Label != "Bold" || approach.Options[1].Answer() != "Bold" || approach.Options[1].Description != "Fast" {
		t.Fatalf("approach = %+v", approach)
	}
	if extras.ID != "q1" || !extras.IsOther || !extras.Optional || !extras.Multiple || len(extras.Options) != 2 {
		t.Fatalf("extras = %+v", extras)
	}
}

func TestQuestionToolAnswersUseTheOptionOrTheCustomProperty(t *testing.T) {
	form := mapForm(t, questionToolSchema)
	for _, test := range []struct {
		name    string
		answers worker.QuestionAnswers
		want    string
	}{
		{"nothing", worker.QuestionAnswers{}, `{}`},
		{"option", worker.QuestionAnswers{"q0": {"Bold"}}, `{"q0":"Bold"}`},
		{"own answer", worker.QuestionAnswers{"q0": {"Hybrid"}}, `{"q0_custom":"Hybrid"}`},
		{"options", worker.QuestionAnswers{"q1": {"A", "B"}}, `{"q1":["A","B"]}`},
		{"options and own answer", worker.QuestionAnswers{"q1": {"B", "Own"}}, `{"q1":["B"],"q1_custom":"Own"}`},
		{"only own answer", worker.QuestionAnswers{"q1": {"Own"}}, `{"q1_custom":"Own"}`},
		{"empty answers", worker.QuestionAnswers{"q0": {}, "q1": nil}, `{}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := contentJSON(t, form, test.answers); got != test.want {
				t.Fatalf("content = %s, want %s", got, test.want)
			}
		})
	}

	if _, err := form.Content(worker.QuestionAnswers{"q1": {"Own", "Another"}}); !errors.Is(err, worker.ErrInvalidAnswer) {
		t.Fatalf("two own answers = %v", err)
	}
}

func TestFormFieldsKeepTheirOrderAndTypes(t *testing.T) {
	form := mapForm(t, `{"type":"object","properties":{
		"q10":{"type":"string"},"q2":{"type":"integer","title":"Count","minimum":1,"maximum":9},
		"ratio":{"type":"number","description":"How much?","default":0.5},"ok":{"type":"boolean","title":"Confirm"},
		"mode":{"type":"string","enum":["fast","slow"]}},
		"required":["q2","ok"]}`)

	var ids []string
	for _, prompt := range form.Prompts() {
		ids = append(ids, prompt.ID)
	}
	if !slices.Equal(ids, []string{"q10", "q2", "ratio", "ok", "mode"}) {
		t.Fatalf("prompt order = %v", ids)
	}

	prompts := form.Prompts()
	if prompts[0].Kind != "" || len(prompts[0].Options) != 0 || !prompts[0].Optional {
		t.Fatalf("text prompt = %+v", prompts[0])
	}
	if prompts[1].Kind != "integer" || prompts[1].Optional || prompts[1].Header != "Count" {
		t.Fatalf("integer prompt = %+v", prompts[1])
	}
	if prompts[2].Kind != "number" || !strings.Contains(prompts[2].Question, "How much?") || !strings.Contains(prompts[2].Question, "Default: 0.5") {
		t.Fatalf("number prompt = %+v", prompts[2])
	}
	if len(prompts[3].Options) != 2 || prompts[3].Options[0].Answer() != "true" || prompts[3].Options[1].Answer() != "false" {
		t.Fatalf("boolean prompt = %+v", prompts[3])
	}
	if len(prompts[4].Options) != 2 || prompts[4].Options[0].Label != "fast" {
		t.Fatalf("enum prompt = %+v", prompts[4])
	}

	got := contentJSON(t, form, worker.QuestionAnswers{
		"q10": {"free text"}, "q2": {"3"}, "ratio": {"0.25"}, "ok": {"false"}, "mode": {"slow"},
	})
	if want := `{"mode":"slow","ok":false,"q10":"free text","q2":3,"ratio":0.25}`; got != want {
		t.Fatalf("content = %s, want %s", got, want)
	}
	if got := contentJSON(t, form, worker.QuestionAnswers{"q2": {"3"}, "ok": {"true"}}); got != `{"ok":true,"q2":3}` {
		t.Fatalf("content with empty optional fields = %s", got)
	}
}

func TestFormAnswersAreCheckedAgainstTheSchema(t *testing.T) {
	form := mapForm(t, `{"type":"object","properties":{
		"count":{"type":"integer","minimum":1,"maximum":9},"ratio":{"type":"number","maximum":1},
		"ok":{"type":"boolean"},"name":{"type":"string","minLength":2,"maxLength":4},
		"mode":{"type":"string","enum":["fast","slow"]},
		"tags":{"type":"array","items":{"enum":["x","y","z"]},"minItems":1,"maxItems":2}}}`)
	for _, test := range []struct {
		name    string
		answers worker.QuestionAnswers
	}{
		{"fraction for an integer", worker.QuestionAnswers{"count": {"1.5"}}},
		{"text for an integer", worker.QuestionAnswers{"count": {"many"}}},
		{"integer below the minimum", worker.QuestionAnswers{"count": {"0"}}},
		{"integer above the maximum", worker.QuestionAnswers{"count": {"10"}}},
		{"number above the maximum", worker.QuestionAnswers{"ratio": {"1.5"}}},
		{"not a number", worker.QuestionAnswers{"ratio": {"NaN"}}},
		{"not a boolean", worker.QuestionAnswers{"ok": {"yes"}}},
		{"text too short", worker.QuestionAnswers{"name": {"a"}}},
		{"text too long", worker.QuestionAnswers{"name": {"abcde"}}},
		{"unknown option", worker.QuestionAnswers{"mode": {"medium"}}},
		{"own answer without a custom property", worker.QuestionAnswers{"tags": {"x", "free"}}},
		{"too many items", worker.QuestionAnswers{"tags": {"x", "y", "z"}}},
		{"several answers for one value", worker.QuestionAnswers{"mode": {"fast", "slow"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := form.Content(test.answers); !errors.Is(err, worker.ErrInvalidAnswer) {
				t.Fatalf("error = %v, want an invalid answer", err)
			}
		})
	}
}

func TestIntegerBoundsAreCheckedWithoutLosingPrecision(t *testing.T) {
	// 2^53 + 1 is not representable as a float64, so a float comparison
	// would round it down to the maximum and accept it.
	form := mapForm(t, `{"type":"object","properties":{
		"big":{"type":"integer","maximum":9007199254740992}}}`)

	_, err := form.Content(worker.QuestionAnswers{"big": {"9007199254740993"}})

	if !errors.Is(err, worker.ErrInvalidAnswer) {
		t.Fatalf("error = %v, want 2^53+1 refused above a maximum of 2^53", err)
	}
	if err != nil && !strings.Contains(err.Error(), "9007199254740992") {
		t.Fatalf("error = %v, want the bound written without exponent", err)
	}
	if _, err := form.Content(worker.QuestionAnswers{"big": {"9007199254740992"}}); err != nil {
		t.Fatalf("the maximum itself is refused: %v", err)
	}
}

func TestBoundsAboveTwoToThe53AreReadExactly(t *testing.T) {
	// A float64 reads 2^53 + 1 as 2^53, which would refuse the maximum
	// itself and accept 2^53 below a minimum of 2^53 + 1.
	form := mapForm(t, `{"type":"object","properties":{
		"high":{"type":"integer","maximum":9007199254740993},
		"low":{"type":"integer","minimum":9007199254740993},
		"ratio":{"type":"number","minimum":0.1,"maximum":1e3}}}`)

	if _, err := form.Content(worker.QuestionAnswers{"high": {"9007199254740993"}}); err != nil {
		t.Errorf("the exact maximum is refused: %v", err)
	}
	_, err := form.Content(worker.QuestionAnswers{"low": {"9007199254740992"}})
	if !errors.Is(err, worker.ErrInvalidAnswer) || !strings.Contains(err.Error(), "9007199254740993") {
		t.Errorf("error = %v, want 2^53 refused below a minimum of 2^53+1, named exactly", err)
	}
	if _, err := form.Content(worker.QuestionAnswers{"ratio": {"0.1"}}); err != nil {
		t.Errorf("a decimal minimum refuses itself: %v", err)
	}
	if _, err := form.Content(worker.QuestionAnswers{"ratio": {"1000.5"}}); !errors.Is(err, worker.ErrInvalidAnswer) ||
		!strings.Contains(err.Error(), "1000") {
		t.Errorf("error = %v, want 1000.5 refused above a maximum of 1e3", err)
	}
}

func TestRequiredFormPropertiesMustBeAnswered(t *testing.T) {
	form := mapForm(t, `{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`)
	if _, err := form.Content(worker.QuestionAnswers{}); !errors.Is(err, worker.ErrInvalidAnswer) {
		t.Fatalf("error = %v, want an invalid answer", err)
	}
}

func TestCustomPropertyWithoutAChoiceStaysAnOrdinaryField(t *testing.T) {
	prompts := mapForm(t, `{"type":"object","properties":{"name":{"type":"string"},"name_custom":{"type":"string"}}}`).Prompts()
	if len(prompts) != 2 || prompts[0].IsOther {
		t.Fatalf("prompts = %+v", prompts)
	}
}

func TestUnsupportedFormSchemasAreRefused(t *testing.T) {
	for name, schema := range map[string]string{
		"no properties":             `{"type":"object","properties":{}}`,
		"not an object":             `{"type":"string"}`,
		"invalid JSON":              `{`,
		"nested object":             `{"type":"object","properties":{"a":{"type":"object"}}}`,
		"null":                      `{"type":"object","properties":{"a":{"type":"null"}}}`,
		"untyped property":          `{"type":"object","properties":{"a":{}}}`,
		"list without choices":      `{"type":"object","properties":{"a":{"type":"array","items":{"type":"string"}}}}`,
		"list without items":        `{"type":"object","properties":{"a":{"type":"array"}}}`,
		"number choices":            `{"type":"object","properties":{"a":{"type":"string","oneOf":[{"const":1,"title":"One"}]}}}`,
		"number list choices":       `{"type":"object","properties":{"a":{"type":"array","items":{"enum":[1,2]}}}}`,
		"unreadable constraint":     `{"type":"object","properties":{"a":{"type":"integer","minimum":"low"}}}`,
		"bound written as a string": `{"type":"object","properties":{"a":{"type":"integer","maximum":"5"}}}`,
		"required unknown property": `{"type":"object","properties":{"a":{"type":"string"}},"required":["b"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := elicitation.Parse("Questions", json.RawMessage(schema), customSuffix); err == nil {
				t.Fatal("the schema was mapped")
			}
		})
	}
}
