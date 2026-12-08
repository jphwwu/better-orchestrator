package worker

import (
	"errors"
	"strings"
	"testing"
)

func TestParseNumberReturnsTheSchemaTypeOrAnInvalidAnswer(t *testing.T) {
	for _, test := range []struct {
		kind   AnswerKind
		text   string
		want   any
		reason string
	}{
		{kind: AnswerInteger, text: "3", want: int64(3)},
		{kind: AnswerInteger, text: "-7", want: int64(-7)},
		{kind: AnswerInteger, text: "1.5", reason: "whole number"},
		{kind: AnswerInteger, text: "many", reason: "whole number"},
		{kind: AnswerNumber, text: "0.5", want: 0.5},
		{kind: AnswerNumber, text: "half", reason: "enter a number"},
		{kind: AnswerNumber, text: "NaN", reason: "enter a number"},
		{kind: AnswerNumber, text: "-Inf", reason: "enter a number"},
	} {
		_, value, err := test.kind.ParseNumber("Count", test.text)
		if test.reason == "" {
			if err != nil || value != test.want {
				t.Errorf("%s %q = %v, %v, want %v", test.kind, test.text, value, err, test.want)
			}
			continue
		}

		if !errors.Is(err, ErrInvalidAnswer) || !strings.Contains(err.Error(), test.reason) {
			t.Errorf("%s %q = %v, want an invalid answer mentioning %q", test.kind, test.text, err, test.reason)
		}
	}
}
