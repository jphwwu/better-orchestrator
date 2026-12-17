// Package keychain reads the API keys of the account quota sources OpenCode
// Go and OpenRouter from the macOS Keychain. Better Orchestrator never stores
// a key itself: the user adds one generic password per provider, and the
// service reads it with security find-generic-password when it asks the
// provider. A key it read is never logged, written or shown.
package keychain

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Service names of the Keychain entries, one per provider.
const (
	OpenCodeGoService = "better-orchestrator-opencode-go"
	OpenRouterService = "better-orchestrator-openrouter"
	// account is the account name of every entry; the service name tells the
	// entries apart.
	account = "better-orchestrator"
)

// securityTool is the macOS command that reads the Keychain.
const securityTool = "/usr/bin/security"

// readTimeout bounds one read, so a Keychain prompt nobody answers cannot
// hold a quota read.
const readTimeout = 30 * time.Second

// ErrNotFound says the Keychain holds no entry of that service name.
var ErrNotFound = errors.New("no Keychain entry")

// notFoundStatus is the exit code of security find-generic-password when the
// item does not exist (errSecItemNotFound).
const notFoundStatus = 44

// ExitStatus is the exit code of a security run that failed.
type ExitStatus int

func (e ExitStatus) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

// Runner runs security with the arguments and returns its standard output,
// or an ExitStatus when it exits with an error. A test replaces it; the real
// one runs /usr/bin/security.
type Runner func(ctx context.Context, args ...string) ([]byte, error)

// Store reads keys from the Keychain.
type Store struct {
	run Runner
	// binary is the service's own executable, the only one the setup command
	// gives access to the entry.
	binary string
}

// New returns a store that runs /usr/bin/security. binary is the absolute
// path of the service's executable, named in the setup command.
func New(binary string) *Store {
	return &Store{run: runSecurity, binary: binary}
}

// NewWithRunner returns a store that runs security through run.
func NewWithRunner(run Runner, binary string) *Store {
	return &Store{run: run, binary: binary}
}

// Key returns the password of the generic Keychain entry service. It returns
// ErrNotFound when there is none. An error never carries the key or what
// security printed.
func (s *Store) Key(ctx context.Context, service string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()

	output, err := s.run(ctx, "find-generic-password", "-a", account, "-s", service, "-w")
	if err != nil {
		var exit ExitStatus
		switch {
		case errors.As(err, &exit) && exit == notFoundStatus:
			return "", ErrNotFound
		case ctx.Err() != nil:
			return "", fmt.Errorf("the Keychain did not answer in time (a prompt may wait for you): %w", ctx.Err())
		case errors.As(err, &exit):
			return "", fmt.Errorf("security find-generic-password failed with exit code %d", int(exit))
		default:
			return "", errors.New("security find-generic-password could not run")
		}
	}

	key := strings.TrimRight(string(output), "\r\n")
	if key == "" {
		return "", ErrNotFound
	}

	return key, nil
}

// SetupCommand is the command that adds the entry service, with access only
// for the service's executable. It prompts for the key, so the key stays out
// of the shell history.
func (s *Store) SetupCommand(service string) string {
	binary := s.binary
	if binary == "" {
		binary = "/path/to/better-orchestrator"
	}

	return fmt.Sprintf("security add-generic-password -U -a %s -s %s -T %s -w", account, service, shellQuote(binary))
}

func shellQuote(value string) string {
	if value != "" && strings.IndexFunc(value, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+:@", r))
	}) < 0 {
		return value
	}

	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func runSecurity(ctx context.Context, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, securityTool, args...)
	var stdout bytes.Buffer
	command.Stdout = &stdout
	// What security prints on failure stays here: it is not needed, and the
	// key never reaches standard error anyway.
	command.Stderr = nil
	command.WaitDelay = 2 * time.Second
	if err := command.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() > 0 {
			return nil, ExitStatus(exit.ExitCode())
		}
		return nil, err
	}

	return stdout.Bytes(), nil
}
