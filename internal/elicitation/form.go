// Package elicitation maps ACP forms to worker questions and back.
package elicitation

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Form is an ACP form schema mapped onto question prompts. Its
// Content method maps the user's answers back onto the JSON types the schema
// asks for.
type Form []formEntry

// formEntry is one prompt and the schema property (and optional custom-answer
// property) behind it.
type formEntry struct {
	prompt    worker.QuestionPrompt
	field     formField
	custom    string
	choices   []formChoice
	valueType string
}

type formChoice struct {
	Const       json.RawMessage `json:"const"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
}

type formItems struct {
	Type  string            `json:"type"`
	Enum  []json.RawMessage `json:"enum"`
	OneOf []formChoice      `json:"oneOf"`
	AnyOf []formChoice      `json:"anyOf"`
}

// formField holds the supported schema keywords. The
// length and count constraints are floats because JSON does not tell 1 from
// 1.0. The value bounds keep their JSON text, so a bound above 2^53 is
// compared exactly instead of rounded.
type formField struct {
	key         string
	Type        string            `json:"type"`
	Title       string            `json:"title"`
	Description string            `json:"description"`
	Enum        []json.RawMessage `json:"enum"`
	OneOf       []formChoice      `json:"oneOf"`
	Items       *formItems        `json:"items"`
	Default     json.RawMessage   `json:"default"`
	Minimum     *schemaBound      `json:"minimum"`
	Maximum     *schemaBound      `json:"maximum"`
	MinLength   *float64          `json:"minLength"`
	MaxLength   *float64          `json:"maxLength"`
	MinItems    *float64          `json:"minItems"`
	MaxItems    *float64          `json:"maxItems"`
}

// formFields decodes the properties object in document order, because the
// order of the questions is the order of their keys.
type formFields []formField

func (f *formFields) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return errors.New("properties must be an object")
	}

	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return err
		}

		var field formField
		if err := decoder.Decode(&field); err != nil {
			return fmt.Errorf("the property %v could not be read", key)
		}

		field.key = key.(string)
		*f = append(*f, field)
	}

	return nil
}

// Parse maps a form schema onto question prompts. An unsupported schema
// returns an error so the caller can decline the form. A nonempty customSuffix
// enables the caller's convention for pairing choices with a text field.
func Parse(message string, schema json.RawMessage, customSuffix string) (Form, error) {
	var form struct {
		Type       string     `json:"type"`
		Properties formFields `json:"properties"`
		Required   []string   `json:"required"`
	}
	if err := json.Unmarshal(schema, &form); err != nil {
		return nil, fmt.Errorf("The form schema could not be read: %w", err)
	}
	if form.Type != "" && form.Type != "object" || len(form.Properties) == 0 {
		return nil, errors.New("The form has no properties.")
	}

	byKey := make(map[string]formField, len(form.Properties))
	for _, field := range form.Properties {
		byKey[field.key] = field
	}
	for _, key := range form.Required {
		if _, known := byKey[key]; !known {
			return nil, fmt.Errorf("The form requires the unknown property %s.", key)
		}
	}

	// A provider may pair a choice or multiselect with a text property
	// for the user's own answer.
	claimed := make(map[string]bool)
	var entries Form
	for _, field := range form.Properties {
		if claimed[field.key] {
			continue
		}

		entry, err := newFormEntry(message, field, slices.Contains(form.Required, field.key))
		if err != nil {
			return nil, err
		}

		if customSuffix != "" && (entry.valueType == "choice" || entry.valueType == "multiple") {
			if custom, found := byKey[field.key+customSuffix]; found && custom.Type == "string" && custom.Enum == nil && custom.OneOf == nil {
				entry.custom = custom.key
				entry.prompt.IsOther = true
				claimed[custom.key] = true
			}
		}

		entries = append(entries, entry)
	}

	return entries, nil
}

func newFormEntry(message string, field formField, required bool) (formEntry, error) {
	prompt := worker.QuestionPrompt{ID: field.key, Header: field.Title, Question: field.Description, Optional: !required}
	if prompt.Header == "" {
		prompt.Header = field.key
	}
	if prompt.Question == "" {
		prompt.Question = message
	}
	if field.hasDefault() {
		prompt.Question += "\nDefault: " + field.defaultText()
	}

	entry := formEntry{prompt: prompt, field: field}
	switch field.Type {
	case "string":
		choices, err := field.choices()
		if err != nil {
			return entry, err
		}

		entry.valueType, entry.choices = "text", choices
		if len(choices) != 0 {
			entry.valueType = "choice"
			entry.prompt.Options = formOptions(choices)
		}
	case "array":
		if field.Items == nil {
			return entry, fmt.Errorf("The property %s is a list without choices.", field.key)
		}

		choices, err := field.Items.choices()
		if err != nil || len(choices) == 0 {
			return entry, fmt.Errorf("The property %s is a list without choices.", field.key)
		}

		entry.valueType, entry.choices = "multiple", choices
		entry.prompt.Multiple, entry.prompt.Options = true, formOptions(choices)
	case "number", "integer":
		entry.valueType, entry.prompt.Kind = field.Type, worker.AnswerKind(field.Type)
	case "boolean":
		yes, no := "true", "false"
		entry.valueType = "boolean"
		entry.prompt.Options = []worker.QuestionOption{{Label: "Yes", Value: &yes}, {Label: "No", Value: &no}}
	default:
		return entry, fmt.Errorf("The property %s has the unsupported type %q.", field.key, field.Type)
	}

	return entry, nil
}

func (f formField) choices() ([]formChoice, error) {
	return choicesOf(f.OneOf, f.Enum)
}

func (i formItems) choices() ([]formChoice, error) {
	if len(i.AnyOf) != 0 {
		return choicesOf(i.AnyOf, nil)
	}

	return choicesOf(i.OneOf, i.Enum)
}

// choicesOf returns the string choices of a oneOf or anyOf list, or of an
// enum when there is no list. Only string choices are supported.
func choicesOf(listed []formChoice, enum []json.RawMessage) ([]formChoice, error) {
	for _, choice := range listed {
		var value string
		if err := json.Unmarshal(choice.Const, &value); err != nil {
			return nil, errors.New("A choice is not a string.")
		}
	}
	if len(listed) != 0 {
		return listed, nil
	}

	for _, raw := range enum {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, errors.New("A choice is not a string.")
		}

		listed = append(listed, formChoice{Const: raw, Title: value})
	}

	return listed, nil
}

func (c formChoice) value() string {
	var value string
	_ = json.Unmarshal(c.Const, &value)
	return value
}

func formOptions(choices []formChoice) []worker.QuestionOption {
	options := make([]worker.QuestionOption, len(choices))
	for i, choice := range choices {
		value := choice.value()
		label := choice.Title
		if label == "" {
			label = value
		}

		options[i] = worker.QuestionOption{Label: label, Value: &value, Description: choice.Description}
	}

	return options
}

func (f formField) hasDefault() bool {
	return len(f.Default) != 0 && string(f.Default) != "null"
}

func (f formField) defaultText() string {
	var text string
	if json.Unmarshal(f.Default, &text) == nil {
		return text
	}

	return string(f.Default)
}

// LeadWith puts the form's message before the first question. A description
// otherwise replaces it, which loses the question of a runtime that asks in
// the message and describes only the field (measured with Copilot CLI
// 1.0.125). OpenCode asks in the description and needs no lead.
func (f Form) LeadWith(message string) {
	if len(f) == 0 || message == "" || strings.HasPrefix(f[0].prompt.Question, message) {
		return
	}
	f[0].prompt.Question = message + "\n" + f[0].prompt.Question
}

// Prompts returns the questions in schema order.
func (f Form) Prompts() []worker.QuestionPrompt {
	prompts := make([]worker.QuestionPrompt, len(f))
	for i, entry := range f {
		prompts[i] = entry.prompt
	}

	return prompts
}

// Content maps the answers onto the form's properties in their schema types.
// A refused answer wraps worker.ErrInvalidAnswer.
func (f Form) Content(answers worker.QuestionAnswers) (map[string]any, error) {
	content := make(map[string]any, len(f))
	for _, entry := range f {
		values := slices.DeleteFunc(slices.Clone(answers[entry.prompt.ID]), func(value string) bool { return value == "" })
		if len(values) == 0 {
			if !entry.prompt.Optional {
				return nil, worker.InvalidAnswer("answer %s", entry.prompt.Header)
			}
			continue
		}

		if err := entry.put(content, values); err != nil {
			return nil, err
		}
	}

	return content, nil
}

func (e formEntry) put(content map[string]any, values []string) error {
	key, header := e.field.key, e.prompt.Header
	if len(values) > 1 && e.valueType != "multiple" {
		return worker.InvalidAnswer("choose one answer for %s", header)
	}

	switch e.valueType {
	case "text":
		length := float64(utf8.RuneCountInString(values[0]))
		if e.field.MinLength != nil && length < *e.field.MinLength {
			return worker.InvalidAnswer("%s needs at least %g characters", header, *e.field.MinLength)
		}
		if e.field.MaxLength != nil && length > *e.field.MaxLength {
			return worker.InvalidAnswer("%s allows at most %g characters", header, *e.field.MaxLength)
		}

		content[key] = values[0]
	case "choice":
		switch {
		case e.isChoice(values[0]):
			content[key] = values[0]
		case e.custom != "":
			content[e.custom] = values[0]
		default:
			return worker.InvalidAnswer("choose an option for %s", header)
		}
	case "multiple":
		var chosen []string
		customs := 0
		for _, value := range values {
			switch {
			case e.isChoice(value):
				chosen = append(chosen, value)
			case e.custom != "" && customs == 0:
				content[e.custom] = value
				customs++
			default:
				return worker.InvalidAnswer("choose options for %s", header)
			}
		}

		count := float64(len(chosen) + customs)
		if e.field.MinItems != nil && count < *e.field.MinItems {
			return worker.InvalidAnswer("choose at least %g answers for %s", *e.field.MinItems, header)
		}
		if e.field.MaxItems != nil && count > *e.field.MaxItems {
			return worker.InvalidAnswer("choose at most %g answers for %s", *e.field.MaxItems, header)
		}
		if len(chosen) != 0 {
			content[key] = chosen
		}
	case "number", "integer":
		number, err := e.number(values[0])
		if err != nil {
			return err
		}

		content[key] = number
	case "boolean":
		switch values[0] {
		case "true":
			content[key] = true
		case "false":
			content[key] = false
		default:
			return worker.InvalidAnswer("choose yes or no for %s", header)
		}
	}

	return nil
}

func (e formEntry) isChoice(value string) bool {
	return slices.ContainsFunc(e.choices, func(choice formChoice) bool { return choice.value() == value })
}

// schemaBound is a minimum or maximum read exactly from its JSON number, so
// that no comparison rounds a bound above 2^53.
type schemaBound struct{ value *big.Rat }

func (b *schemaBound) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var literal any
	if err := decoder.Decode(&literal); err != nil {
		return err
	}
	number, ok := literal.(json.Number)
	if !ok {
		return errors.New("a numeric bound must be a number")
	}

	value, ok := new(big.Rat).SetString(string(number))
	if !ok {
		return fmt.Errorf("unsupported numeric bound %s", number)
	}

	b.value = value
	return nil
}

// String writes the bound without an exponent.
func (b schemaBound) String() string {
	if b.value.IsInt() {
		return b.value.Num().String()
	}

	approximate, _ := b.value.Float64()
	return strconv.FormatFloat(approximate, 'f', -1, 64)
}

// compare compares an answer, an int64 or a float64 as ParseNumber returns
// it, with the bound exactly.
func (b schemaBound) compare(answer any) int {
	exact := new(big.Rat)
	switch answer := answer.(type) {
	case int64:
		exact.SetInt64(answer)
	case float64:
		exact.SetFloat64(answer)
	}

	return exact.Cmp(b.value)
}

func (e formEntry) number(text string) (any, error) {
	_, result, err := e.prompt.Kind.ParseNumber(e.prompt.Header, text)
	if err != nil {
		return nil, err
	}

	if e.field.Minimum != nil && e.field.Minimum.compare(result) < 0 {
		return nil, worker.InvalidAnswer("%s must be at least %s", e.prompt.Header, e.field.Minimum)
	}
	if e.field.Maximum != nil && e.field.Maximum.compare(result) > 0 {
		return nil, worker.InvalidAnswer("%s must be at most %s", e.prompt.Header, e.field.Maximum)
	}

	return result, nil
}
