package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

// readTaskFile fills task from --task-file, preserving the file or stdin text.
func readTaskFile(flags *flag.FlagSet, task *string) error {
	var file *flag.Flag
	var hasTask bool
	flags.Visit(func(option *flag.Flag) {
		switch option.Name {
		case "task-file":
			file = option
		case "task":
			hasTask = true
		}
	})
	if file == nil {
		return nil
	}
	if hasTask {
		return errors.New("--task and --task-file exclude each other")
	}

	path := file.Value.String()
	var content []byte
	var err error
	if path == "-" {
		content, err = io.ReadAll(os.Stdin)
	} else {
		content, err = os.ReadFile(path)
	}
	if err != nil {
		return fmt.Errorf("read task file: %w", err)
	}
	text := string(content)
	if strings.TrimSpace(text) == "" {
		return errors.New("task file is empty")
	}
	*task = text
	return nil
}
