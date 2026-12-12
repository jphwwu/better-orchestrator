package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// writeRunSubmitResult prints every worker's outcome and signals any refusal.
func writeRunSubmitResult(out io.Writer, result core.RunSubmitResult, err error) error {
	if err != nil {
		return err
	}
	if err := json.NewEncoder(out).Encode(result); err != nil {
		return err
	}
	if result.Error != "" {
		return errors.New(result.Error)
	}
	var refused int
	for _, entry := range result.Entries {
		if entry.Error != "" {
			refused++
		}
	}
	if refused > 0 {
		return fmt.Errorf("follow-up refused by %d of %d workers", refused, len(result.Entries))
	}
	return nil
}
