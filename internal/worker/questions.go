package worker

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
)

// QuestionPrompt is one structured prompt a worker asks its coordinating
// agent or user to answer in place.
type QuestionPrompt struct {
	ID       string `json:"id"`
	Header   string `json:"header"`
	Question string `json:"question"`
	// IsOther adds a free-text answer next to the options.
	IsOther  bool `json:"isOther,omitempty"`
	IsSecret bool `json:"isSecret,omitempty"`
	// Multiple lets the answer carry several options. With IsOther it may also
	// carry one free-text answer.
	Multiple bool `json:"multiple,omitempty"`
	// Optional lets the answer stay empty.
	Optional bool `json:"optional,omitempty"`
	// Kind constrains a free-text answer. Empty means any text.
	Kind    AnswerKind       `json:"kind,omitempty"`
	Options []QuestionOption `json:"options,omitempty"`
}

// AnswerKind constrains the free-text answer of a QuestionPrompt.
type AnswerKind string

const (
	AnswerText    AnswerKind = ""
	AnswerNumber  AnswerKind = "number"
	AnswerInteger AnswerKind = "integer"
)

// ParseNumber reads the typed answer of a number or integer prompt. It
// returns the value for range checks and in its JSON type: int64 for an
// integer, float64 for a number. A refused answer wraps ErrInvalidAnswer.
func (k AnswerKind) ParseNumber(header, text string) (float64, any, error) {
	switch k {
	case AnswerInteger:
		integer, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return 0, nil, InvalidAnswer("enter a whole number for %s", header)
		}

		return float64(integer), integer, nil
	case AnswerNumber:
		number, err := strconv.ParseFloat(text, 64)
		if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
			return 0, nil, InvalidAnswer("enter a number for %s", header)
		}

		return number, number, nil
	default:
		return 0, nil, fmt.Errorf("answer kind %q is not numeric", k)
	}
}

// IsNumeric reports whether answers of this kind must be numbers.
func (k AnswerKind) IsNumeric() bool {
	return k == AnswerNumber || k == AnswerInteger
}

// QuestionOption is one selectable answer of a QuestionPrompt.
type QuestionOption struct {
	Label       string  `json:"label"`
	Description string  `json:"description"`
	Value       *string `json:"value,omitempty"`
}

func (o QuestionOption) Answer() string {
	if o.Value != nil {
		return *o.Value
	}

	return o.Label
}

// QuestionAnswer holds the values answering one prompt: one option or text,
// or several options for a multiple prompt. It decodes from a JSON string as
// well as from a JSON array of strings, so single answers keep their
// original wire format.
type QuestionAnswer []string

func (a *QuestionAnswer) UnmarshalJSON(data []byte) error {
	var text string
	if json.Unmarshal(data, &text) == nil {
		*a = QuestionAnswer{text}
		return nil
	}

	var values []string
	if err := json.Unmarshal(data, &values); err != nil {
		return errors.New("an answer must be a string or an array of strings")
	}

	*a = values
	return nil
}

// QuestionAnswers maps a prompt ID to its answer. An optional prompt may be
// absent or empty.
type QuestionAnswers map[string]QuestionAnswer

// ErrInvalidAnswer marks an answer that a runtime refused to deliver. The
// question stays pending so the user can correct it.
var ErrInvalidAnswer = errors.New("invalid answer")

// InvalidAnswer reports why an answer was refused, wrapping ErrInvalidAnswer.
func InvalidAnswer(format string, arguments ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidAnswer, fmt.Sprintf(format, arguments...))
}

// QuestionObserver associates structured questions with one request. The
// respond closure delivers an answer; decline, when supported by the runtime,
// explicitly declines the question. A runtime without decline passes nil.
// Rejected, when set, records a question the runtime declined itself because
// the orchestrator cannot present it.
type QuestionObserver struct {
	Pending  func(serverID string, questions []QuestionPrompt, respond func(QuestionAnswers) error, decline func() error)
	Rejected func(serverID string, questions []QuestionPrompt)
	Resolved func(serverID string)
}
