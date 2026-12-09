package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func runAnswer(ctx context.Context, args []string) error {
	input, err := parseAnswerArgs(args)
	if err != nil {
		return err
	}

	client, err := sharedClient(ctx)
	if err != nil {
		return err
	}

	return printJSON(struct{}{}, client.AnswerCoordinatorQuestion(ctx, input))
}

func parseAnswerArgs(args []string) (core.AnswerQuestionInput, error) {
	var input core.AnswerQuestionInput
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return input, commandUsageError("answer")
	}

	input.RequestID = args[0]
	flags := answerFlags(&input)
	if err := flags.Parse(args[1:]); err != nil {
		return input, err
	}
	if input.RequestID == "" || flags.NArg() != 0 || (input.Text != nil) == (len(input.Answers) != 0) {
		return input, commandUsageError("answer")
	}

	return input, nil
}

func answerFlags(input *core.AnswerQuestionInput) *flag.FlagSet {
	flags := flag.NewFlagSet("answer", flag.ContinueOnError)
	flags.StringVar(&input.QuestionID, "question", "", "question ID (required when several questions are pending)")
	flags.Func("text", "answer a question with one prompt", func(value string) error {
		if input.Text != nil {
			return errors.New("specify --text only once")
		}

		input.Text = &value
		return nil
	})
	flags.Func("answer", "PROMPT_ID=VALUE (repeat for each prompt or multiple choice)", func(argument string) error {
		id, value, found := strings.Cut(argument, "=")
		if !found || id == "" {
			return fmt.Errorf("invalid answer %q; use PROMPT_ID=VALUE", argument)
		}

		if input.Answers == nil {
			input.Answers = make(worker.QuestionAnswers)
		}
		input.Answers[id] = append(input.Answers[id], value)

		return nil
	})
	return flags
}
