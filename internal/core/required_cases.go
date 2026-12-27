package core

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jphwwu/better-orchestrator/internal/redact"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// RequiredCase belongs to the coordinator. Only the invocation, never
// the comparison or the expected output, runs in the disposable checkout.
type RequiredCase struct {
	Version  string `json:"version" jsonschema:"Coordinator's check version"`
	Command  string `json:"command" jsonschema:"Shell command to invoke with input appended as one argument"`
	Input    string `json:"input"`
	Expected string `json:"expected" jsonschema:"Exact stdout excluding one final LF"`
}

func (c RequiredCase) invocation() string {
	return c.Command + " '" + strings.ReplaceAll(c.Input, "'", "'\\''") + "'"
}

func validateRequiredCases(cases []RequiredCase, checks int) error {
	if cases == nil {
		return nil
	}
	if len(cases) == 0 {
		return errors.New("required_cases must contain at least one case")
	}
	if len(cases)+checks > MaxCheckCommands {
		return fmt.Errorf("checks and required cases together take at most %d commands", MaxCheckCommands)
	}
	var filter redact.Filter
	for i, c := range cases {
		for _, value := range []string{c.Version, c.Command, c.Input, c.Expected} {
			if strings.TrimSpace(value) == "" || !utf8.ValidString(value) || strings.ContainsRune(value, 0) || len(value) > MaxCheckCommandBytes {
				return fmt.Errorf("required case %d needs nonempty version, command, input and expected strings of at most %d bytes without NUL", i+1, MaxCheckCommandBytes)
			}
			if filter.Text(value) != value {
				return fmt.Errorf("required case %d contains credential-like text; use synthetic data", i+1)
			}
		}
		if len(c.invocation()) > MaxCheckCommandBytes {
			return fmt.Errorf("required case %d exceeds %d command bytes including input", i+1, MaxCheckCommandBytes)
		}
	}
	return nil
}

// Older services reject an unknown role instead of silently resuming a
// writer without its cases. Bind the command plan to this worker as well,
// so a damaged record cannot substitute a different plan on restore.
const requiredRolePrefix = "required-cases-v1:"

func (w Worker) requiredRole() string {
	data, _ := json.Marshal(struct {
		WorkerID string
		Commands []string
		Cases    []RequiredCase
	}{w.ID, append([]string(nil), w.CheckCommands...), w.RequiredCases})
	return fmt.Sprintf("%s%x", requiredRolePrefix, sha256.Sum256(data))
}

type checkInvocation struct {
	command  string
	required *RequiredCase
}

func checkInvocations(commands []string, cases []RequiredCase) []checkInvocation {
	steps := make([]checkInvocation, 0, len(commands)+len(cases))
	for _, command := range commands {
		steps = append(steps, checkInvocation{command: command})
	}
	for _, c := range cases {
		steps = append(steps, checkInvocation{command: c.invocation(), required: &c})
	}
	return steps
}

func (step checkInvocation) result(out sandbox.CommandRun, duration time.Duration, filter redact.Filter) CheckCommandResult {
	// Decide on the full output. Filtering or shortening it first could
	// turn a wrong answer into the expected value.
	actual := strings.TrimSuffix(out.Stdout, "\n")
	out.Stdout = filter.Text(out.Stdout)
	out.Stderr = filter.Text(out.Stderr)
	r := checkResult(step.command, out, duration)
	for i, line := range r.Denials {
		r.Denials[i] = filter.Text(line)
	}
	if c := step.required; c != nil {
		status := checkPassed
		if r.Failed() || out.Canceled || out.Truncated || actual != c.Expected {
			status = checkFailed
		}
		shown := strings.TrimSuffix(out.Stdout, "\n")
		if len(shown) > MaxCheckCommandBytes {
			shown = outputTail(shown)
		}
		r.Case = &RequiredCaseResult{RequiredCase: *c, Actual: shown, Status: status}
	}
	return r
}

// RequiredCaseResult preserves both sides even when the ordinary command
// output is shortened or dropped from a status response.
type RequiredCaseResult struct {
	RequiredCase
	Actual string `json:"actual"`
	Status string `json:"status"`
}

func (r CheckCommandResult) confirms(c RequiredCase) bool {
	return r.Case != nil && !r.Failed() && r.Case.RequiredCase == c && r.Command == c.invocation()
}

func (check *CheckRun) caseStatus(cases []RequiredCase, count int, current RequestRevision) string {
	if cases == nil {
		if check != nil {
			for _, result := range check.Commands {
				if result.Case != nil {
					return "unverified"
				}
			}
		}
		return "not configured"
	}
	if check == nil {
		return "missing"
	}
	if validateRequiredCases(cases, count) != nil {
		return "unverified"
	}
	for i, c := range cases {
		if count+i >= len(check.Commands) {
			return "missing"
		}
		r := check.Commands[count+i]
		if !r.confirms(c) {
			if r.Case != nil && r.Case.RequiredCase == c && r.Failed() {
				return checkFailed
			}
			return "unverified"
		}
	}
	if check.Status != checkPassed || len(check.Commands) != count+len(cases) {
		return "unverified"
	}
	return current.exactMatch(check.Revision)
}

// Give each invocation its own checkout and private directories, including
// when a previous required case ran a script supplied by the same writer.
func runIsolatedCase(ctx context.Context, host sandbox.HostCommand, revision RequestRevision, run func(context.Context, sandbox.HostCommand) (sandbox.CommandRun, error), record func(sandbox.HostDirs) (func(), error)) (sandbox.CommandRun, error) {
	dirs, err := sandbox.NewHostDirs(checkDirectoriesParent, sandbox.RuntimeDirectoryPrefix+"case-")
	if err != nil {
		return sandbox.CommandRun{}, err
	}
	defer dirs.Remove()
	checkout := filepath.Join(dirs.Root, "checkout")
	prepare, cancel := context.WithTimeout(ctx, worktreeAddTimeout)
	err = materializeCase(prepare, checkout, host.Worktree, revision)
	cancel()
	if err != nil {
		return sandbox.CommandRun{}, fmt.Errorf("prepare required case: %w", err)
	}
	if record != nil {
		release, err := record(dirs)
		if err != nil {
			return sandbox.CommandRun{}, err
		}
		defer release()
	}
	host.Worktree, host.TempDir, host.CacheDir = checkout, dirs.Temp, dirs.Cache
	out, err := run(ctx, host)
	if err == nil && !out.Canceled && revision.exactMatch(checkoutRevision(ctx, checkout)) != "verified" {
		return out, errors.New("required case changed its checkout or made it unverifiable")
	}
	return out, err
}
