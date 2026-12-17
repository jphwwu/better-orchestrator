// Package keychain keeps the API keys of the account quota sources OpenCode
// Go and OpenRouter in the macOS Keychain, one generic password per
// provider. It talks to the Security framework from this process (cgo,
// keychain_darwin.go) and never runs /usr/bin/security: an item this binary
// adds names this binary in its access list, so another program, a worker's
// shell included, gets no silent access. A key is never logged, written to a
// file or shown, and no error carries it.
package keychain

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Service names of the Keychain entries, one per provider.
const (
	OpenCodeGoService = "better-orchestrator-opencode-go"
	OpenRouterService = "better-orchestrator-openrouter"
	// Account is the account name of every entry; the service name tells the
	// entries apart.
	Account = "better-orchestrator"
)

// Providers are the names set-key and remove-key take, in order.
var Providers = []string{"opencode-go", "openrouter"}

// ServiceFor is the service name of a provider's entry.
func ServiceFor(provider string) (string, bool) {
	switch provider {
	case "opencode-go":
		return OpenCodeGoService, true
	case "openrouter":
		return OpenRouterService, true
	}
	return "", false
}

// providerOf is the provider of a service name.
func providerOf(service string) string {
	for _, provider := range Providers {
		if name, _ := ServiceFor(provider); name == service {
			return provider
		}
	}
	return service
}

// readTimeout bounds one read: SecItemCopyMatching can wait for a Keychain
// prompt nobody answers. writeTimeout bounds an add or a removal, which the
// user runs and may have to confirm.
const (
	readTimeout  = 30 * time.Second
	writeTimeout = 2 * time.Minute
)

// ErrNotFound says the Keychain holds no entry of that service name.
var ErrNotFound = errors.New("no Keychain entry")

// ErrUnavailable says this platform has no Keychain.
var ErrUnavailable = errors.New("Keychain not available on this platform")

// Status is a result code of the Security framework (OSStatus).
type Status int32

func (s Status) Error() string { return fmt.Sprintf("Keychain error %d", int32(s)) }

// Result codes the package tells apart.
const (
	statusItemNotFound Status = -25300 // errSecItemNotFound
	statusDuplicate    Status = -25299 // errSecDuplicateItem
	statusUserCanceled Status = -128   // errSecUserCanceled
	statusAuthFailed   Status = -25293 // errSecAuthFailed
	statusNoInteract   Status = -25308 // errSecInteractionNotAllowed
)

// Backend is the Keychain itself. The real one (NewBackend) calls the Security
// framework; a test gives a fake. Find returns the password data or a Status.
type Backend interface {
	Find(service, account string) ([]byte, error)
	// Store creates the item or replaces an existing one.
	Store(service, account string, secret []byte) error
	Delete(service, account string) error
}

// Store reads and writes the keys through a Backend, each call bounded in
// time.
type Store struct {
	backend Backend
	// readTimeout and writeTimeout; a test shortens them.
	readTimeout, writeTimeout time.Duration
}

// New returns a store on this platform's Keychain.
func New() *Store { return NewWithBackend(NewBackend()) }

// NewWithBackend returns a store on backend.
func NewWithBackend(backend Backend) *Store {
	return &Store{backend: backend, readTimeout: readTimeout, writeTimeout: writeTimeout}
}

// bounded runs call in its own goroutine and waits at most timeout, or until
// ctx ends. A call that gives up leaves the goroutine running: the Security
// framework cannot be interrupted while it waits for a prompt. Its result,
// when it comes, is dropped.
func bounded[T any](ctx context.Context, timeout time.Duration, call func() (T, error)) (T, error) {
	type outcome struct {
		value T
		err   error
	}
	done := make(chan outcome, 1)
	go func() {
		value, err := call()
		done <- outcome{value, err}
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var none T
	select {
	case result := <-done:
		return result.value, result.err
	case <-timer.C:
		return none, &TimeoutError{cause: context.DeadlineExceeded}
	case <-ctx.Done():
		return none, &TimeoutError{cause: ctx.Err()}
	}
}

// TimeoutError says the Keychain did not answer in time; the call may still
// finish later, and its result is dropped.
type TimeoutError struct{ cause error }

func (e *TimeoutError) Error() string {
	return "the Keychain did not answer in time (a prompt may wait for you)"
}

func (e *TimeoutError) Unwrap() error { return e.cause }

// describe turns a backend error into one that names the code at most: a
// fake or a future backend must not put what it read into a message.
func describe(action string, err error) error {
	var status Status
	switch {
	case errors.Is(err, ErrUnavailable):
		return ErrUnavailable
	case errors.As(err, &status) && status == statusUserCanceled:
		return fmt.Errorf("%s: the Keychain prompt was canceled", action)
	case errors.As(err, &status) && (status == statusAuthFailed || status == statusNoInteract):
		return fmt.Errorf("%s: the Keychain refused access (%d)", action, int32(status))
	case errors.As(err, &status):
		return fmt.Errorf("%s: Keychain error %d", action, int32(status))
	}
	return fmt.Errorf("%s: the Keychain call failed", action)
}

// Key returns the password of the generic Keychain entry service, or
// ErrNotFound. It waits at most 30 seconds.
func (s *Store) Key(ctx context.Context, service string) (string, error) {
	secret, err := bounded(ctx, s.readTimeout, func() ([]byte, error) { return s.backend.Find(service, Account) })
	var timeout *TimeoutError
	var status Status
	switch {
	case err == nil:
	case errors.As(err, &timeout):
		return "", err
	case errors.Is(err, ErrNotFound) || errors.As(err, &status) && status == statusItemNotFound:
		return "", ErrNotFound
	default:
		return "", describe("read the key", err)
	}

	key := string(trimLineEnd(secret))
	clear(secret)
	if key == "" {
		return "", ErrNotFound
	}
	return key, nil
}

// SetKey creates the entry service with key, or replaces it.
func (s *Store) SetKey(ctx context.Context, service, key string) error {
	secret := []byte(key)
	defer clear(secret)
	_, err := bounded(ctx, s.writeTimeout, func() (struct{}, error) { return struct{}{}, s.backend.Store(service, Account, secret) })
	var timeout *TimeoutError
	if err == nil || errors.As(err, &timeout) {
		return err
	}
	return describe("store the key", err)
}

// RemoveKey deletes the entry service. It returns ErrNotFound when there is
// none.
func (s *Store) RemoveKey(ctx context.Context, service string) error {
	_, err := bounded(ctx, s.writeTimeout, func() (struct{}, error) { return struct{}{}, s.backend.Delete(service, Account) })
	var status Status
	var timeout *TimeoutError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &timeout):
		return err
	case errors.Is(err, ErrNotFound) || errors.As(err, &status) && status == statusItemNotFound:
		return ErrNotFound
	}
	return describe("remove the key", err)
}

// SetupCommand is the command that stores the key of the entry service.
func (s *Store) SetupCommand(service string) string {
	return "better-orchestrator quotas set-key " + providerOf(service)
}

func trimLineEnd(secret []byte) []byte {
	for len(secret) > 0 && (secret[len(secret)-1] == '\n' || secret[len(secret)-1] == '\r') {
		secret = secret[:len(secret)-1]
	}
	return secret
}
