package keychain

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"testing"
	"time"
)

const secretKey = "test-key-do-not-print"

// fakeBackend is a Keychain in memory. block makes every call wait until
// release closes, like a prompt nobody answers.
type fakeBackend struct {
	mu      sync.Mutex
	items   map[string][]byte
	err     error
	block   chan struct{}
	finds   int
	stored  []string
	deleted []string
}

func (f *fakeBackend) wait() {
	if f.block != nil {
		<-f.block
	}
}

func (f *fakeBackend) Find(service, account string) ([]byte, error) {
	f.wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finds++
	if f.err != nil {
		return nil, f.err
	}
	secret, found := f.items[service+"/"+account]
	if !found {
		return nil, statusItemNotFound
	}
	return append([]byte(nil), secret...), nil
}

func (f *fakeBackend) Store(service, account string, secret []byte) error {
	f.wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if f.items == nil {
		f.items = map[string][]byte{}
	}
	f.items[service+"/"+account] = append([]byte(nil), secret...)
	f.stored = append(f.stored, service)
	return nil
}

func (f *fakeBackend) Delete(service, account string) error {
	f.wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if _, found := f.items[service+"/"+account]; !found {
		return statusItemNotFound
	}
	delete(f.items, service+"/"+account)
	f.deleted = append(f.deleted, service)
	return nil
}

// captureLog collects what the package logs while a test runs.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	return &logged
}

func TestStoredKeyReadsBackUnderItsServiceAndAccount(t *testing.T) {
	backend := &fakeBackend{}
	store := NewWithBackend(backend)

	if err := store.SetKey(t.Context(), OpenRouterService, secretKey); err != nil {
		t.Fatal(err)
	}
	key, err := store.Key(t.Context(), OpenRouterService)

	if err != nil || key != secretKey {
		t.Fatalf("Key = %q, %v", key, err)
	}
	if _, found := backend.items[OpenRouterService+"/"+Account]; !found {
		t.Errorf("items = %v", backend.items)
	}
}

func TestMissingEntryIsNotFound(t *testing.T) {
	for name, backend := range map[string]*fakeBackend{
		"no item":    {},
		"empty item": {items: map[string][]byte{OpenCodeGoService + "/" + Account: nil}},
	} {
		if _, err := NewWithBackend(backend).Key(t.Context(), OpenCodeGoService); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: error = %v, want ErrNotFound", name, err)
		}
	}
	if err := NewWithBackend(&fakeBackend{}).RemoveKey(t.Context(), OpenCodeGoService); !errors.Is(err, ErrNotFound) {
		t.Errorf("RemoveKey of a missing entry = %v", err)
	}
}

func TestReadThatNeverAnswersEndsAtTheTimeoutAndDropsTheLateResult(t *testing.T) {
	release := make(chan struct{})
	backend := &fakeBackend{block: release, items: map[string][]byte{OpenCodeGoService + "/" + Account: []byte(secretKey)}}
	store := NewWithBackend(backend)
	store.readTimeout = 30 * time.Millisecond

	start := time.Now()
	key, err := store.Key(context.Background(), OpenCodeGoService)

	var timeout *TimeoutError
	if key != "" || !errors.As(err, &timeout) || time.Since(start) > 2*time.Second {
		t.Fatalf("Key = %q, %v after %s", key, err, time.Since(start))
	}
	// The call finishes later; nobody waits for it, and nothing blocks.
	close(release)
	deadline := time.Now().Add(time.Second)
	for {
		backend.mu.Lock()
		finds := backend.finds
		backend.mu.Unlock()
		if finds == 1 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// While a read still waits in the Keychain after its caller gave up, the
// next Key starts no other and reports the same timeout at once; once the
// read returns, the next Key reads anew.
func TestKeyStartsNoSecondReadWhileATimedOutOneStillWaits(t *testing.T) {
	release := make(chan struct{})
	backend := &fakeBackend{block: release, items: map[string][]byte{OpenCodeGoService + "/" + Account: []byte(secretKey)}}
	store := NewWithBackend(backend)
	store.readTimeout = 20 * time.Millisecond

	_, first := store.Key(t.Context(), OpenCodeGoService)
	store.readTimeout = time.Hour
	began := time.Now()
	_, second := store.Key(t.Context(), OpenCodeGoService)

	var timeout *TimeoutError
	if !errors.As(first, &timeout) || !errors.As(second, &timeout) || first.Error() != second.Error() || time.Since(began) > 5*time.Second {
		t.Fatalf("first = %v, second = %v after %s", first, second, time.Since(began))
	}
	store.mu.Lock()
	running := len(store.finding)
	store.mu.Unlock()
	if running != 1 {
		t.Fatalf("%d reads wait in the Keychain, want 1", running)
	}

	close(release)
	deadline := time.Now().Add(time.Second)
	for {
		store.mu.Lock()
		running = len(store.finding)
		store.mu.Unlock()
		if running == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	key, err := store.Key(t.Context(), OpenCodeGoService)
	backend.mu.Lock()
	finds := backend.finds
	backend.mu.Unlock()
	if key != secretKey || err != nil || finds != 2 {
		t.Fatalf("after the read returned: Key = %v, finds = %d", err, finds)
	}
}

func TestCallerDeadlineEndsTheRead(t *testing.T) {
	store := NewWithBackend(&fakeBackend{block: make(chan struct{})})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()

	_, err := store.Key(ctx, OpenCodeGoService)

	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "did not answer in time") {
		t.Fatalf("error = %v", err)
	}
}

func TestFailuresNeverCarryTheKey(t *testing.T) {
	logged := captureLog(t)
	for name, failure := range map[string]error{
		"framework status": Status(-25293),
		"canceled prompt":  Status(-128),
		"other status":     Status(-34018),
		"text with key":    errors.New("broken backend says " + secretKey),
		"wrapped key":      fmt.Errorf("wrapped %s: %w", secretKey, Status(-1)),
	} {
		store := NewWithBackend(&fakeBackend{err: failure})
		_, readErr := store.Key(t.Context(), OpenRouterService)
		setErr := store.SetKey(t.Context(), OpenRouterService, secretKey)
		removeErr := store.RemoveKey(t.Context(), OpenRouterService)
		for operation, err := range map[string]error{"read": readErr, "set": setErr, "remove": removeErr} {
			if err == nil || errors.Is(err, ErrNotFound) || strings.Contains(err.Error(), secretKey) {
				t.Errorf("%s %s: error = %v", name, operation, err)
			}
		}
	}
	if strings.Contains(logged.String(), secretKey) {
		t.Errorf("the log names the key: %s", logged)
	}
}

func TestUnavailableKeychainSaysSo(t *testing.T) {
	_, err := NewWithBackend(&fakeBackend{err: ErrUnavailable}).Key(t.Context(), OpenRouterService)

	if !errors.Is(err, ErrUnavailable) || err.Error() != "Keychain not available on this platform" {
		t.Fatalf("error = %v", err)
	}
}

func TestRemoveKeyDeletesTheEntry(t *testing.T) {
	backend := &fakeBackend{items: map[string][]byte{OpenRouterService + "/" + Account: []byte(secretKey)}}

	if err := NewWithBackend(backend).RemoveKey(t.Context(), OpenRouterService); err != nil || len(backend.items) != 0 {
		t.Fatalf("error = %v, items = %v", err, backend.items)
	}
}

func TestSetupCommandNamesSetKeyOfTheProvider(t *testing.T) {
	store := NewWithBackend(&fakeBackend{})
	for service, want := range map[string]string{
		OpenCodeGoService: "better-orchestrator quotas set-key opencode-go",
		OpenRouterService: "better-orchestrator quotas set-key openrouter",
	} {
		if got := store.SetupCommand(service); got != want {
			t.Errorf("%s: %q, want %q", service, got, want)
		}
	}
}

func TestServiceForKnowsOnlyTheTwoProviders(t *testing.T) {
	for _, provider := range Providers {
		if _, ok := ServiceFor(provider); !ok {
			t.Errorf("%s unknown", provider)
		}
	}
	if _, ok := ServiceFor("anthropic"); ok {
		t.Error("an unknown provider has a service")
	}
}
