package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/keychain"
)

type fakeQuotas struct {
	calls int
	err   error
}

func (f *fakeQuotas) AccountQuotas(context.Context) (core.AccountQuotaReport, error) {
	f.calls++
	return core.AccountQuotaReport{Sources: []core.AccountQuotaSource{{Source: core.QuotaSourceCodex, Status: core.QuotaNoData, Reason: "none yet"}}}, f.err
}

func TestQuotasPrintsTheServicesReportAsJSON(t *testing.T) {
	source := &fakeQuotas{}
	var out bytes.Buffer

	err := runQuotas(t.Context(), nil, &out, source)

	var printed core.AccountQuotaReport
	if err != nil || json.Unmarshal(out.Bytes(), &printed) != nil || len(printed.Sources) != 1 || printed.Sources[0].Reason != "none yet" {
		t.Fatalf("output = %q, error %v", out.String(), err)
	}
}

func TestQuotasPassesThePlainErrorOfTheService(t *testing.T) {
	var out bytes.Buffer

	err := runQuotas(t.Context(), nil, &out, &fakeQuotas{err: errors.New("update the service")})

	if err == nil || err.Error() != "update the service" || out.Len() != 0 {
		t.Errorf("output %q, error %v", out.String(), err)
	}
}

func TestQuotasRefusesArguments(t *testing.T) {
	for _, args := range [][]string{{"extra"}, {"--nonsense"}} {
		source := &fakeQuotas{}
		if err := runQuotas(t.Context(), args, new(bytes.Buffer), source); err == nil || source.calls != 0 {
			t.Errorf("%v: error %v, calls %d", args, err, source.calls)
		}
	}
}

func TestQuotasTablePrintsALineForEveryProvider(t *testing.T) {
	var out bytes.Buffer

	err := runQuotas(t.Context(), []string{"--table"}, &out, &fakeQuotas{})

	if err != nil || !strings.HasPrefix(out.String(), "PROVIDER") {
		t.Fatalf("output = %q, error %v", out.String(), err)
	}
	for _, want := range []string{"Codex", "none yet", "OpenRouter", "update the service"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the table lacks %q:\n%s", want, out.String())
		}
	}
}

// The statusline reporter writes the rate limits, prints nothing and needs
// no service, also when its input is not what it expects.
func TestReportClaudeWritesTheRateLimitsAndPrintsNothing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", dir)
	now := time.Now()
	input := fmt.Sprintf(`{"rate_limits":{"five_hour":{"used_percentage":12,"resets_at":%d}}}`, now.Add(time.Hour).Unix())

	runReportClaude(strings.NewReader(input), now)
	runReportClaude(strings.NewReader("not json"), now.Add(2*time.Minute))
	runReportClaude(strings.NewReader(`{"model":{}}`), now.Add(4*time.Minute))

	content, err := os.ReadFile(filepath.Join(dir, core.PlanLimitsFileName))
	if err != nil || !strings.Contains(string(content), `"five_hour"`) {
		t.Fatalf("plan-limits.json = %s, %v", content, err)
	}
}

func TestReportClaudeIsDispatchedWithoutAService(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", dir)

	if err := run(t.Context(), []string{"quotas", "report-claude"}); err != nil {
		t.Fatalf("error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "coordinator.sock")); err == nil {
		t.Error("report-claude started a service")
	}
}

const keyThatMustNotPrint = "test-key-do-not-print"

// fakeKeyStore keeps keys in memory; err makes every call fail.
type fakeKeyStore struct {
	keys    map[string]string
	err     error
	removed []string
}

func (f *fakeKeyStore) SetKey(_ context.Context, service, key string) error {
	if f.err != nil {
		return f.err
	}
	if f.keys == nil {
		f.keys = map[string]string{}
	}
	f.keys[service] = key
	return nil
}

func (f *fakeKeyStore) RemoveKey(_ context.Context, service string) error {
	if f.err != nil {
		return f.err
	}
	if _, found := f.keys[service]; !found {
		return keychain.ErrNotFound
	}
	delete(f.keys, service)
	f.removed = append(f.removed, service)
	return nil
}

// pipeWith is standard input that holds content and then ends.
func pipeWith(t *testing.T, content string) *os.File {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reader.Close() })
	go func() {
		_, _ = writer.WriteString(content)
		writer.Close()
	}()
	return reader
}

func captureLogOutput(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	return &logged
}

func TestSetKeyReadsTheKeyFromAPipeAndNeverPrintsIt(t *testing.T) {
	logged := captureLogOutput(t)
	store := &fakeKeyStore{}
	var out, prompt bytes.Buffer

	err := runSetKey(t.Context(), []string{"openrouter"}, pipeWith(t, keyThatMustNotPrint+"\n"), &out, &prompt, store)

	if err != nil || store.keys[keychain.OpenRouterService] != keyThatMustNotPrint {
		t.Fatalf("error = %v, keys = %d", err, len(store.keys))
	}
	if prompt.Len() != 0 {
		t.Errorf("a pipe got a prompt: %q", prompt.String())
	}
	for name, text := range map[string]string{"output": out.String(), "prompt": prompt.String(), "log": logged.String()} {
		if strings.Contains(text, keyThatMustNotPrint) {
			t.Errorf("the %s names the key: %q", name, text)
		}
	}
	if !strings.Contains(out.String(), "Stored the openrouter key") {
		t.Errorf("output = %q", out.String())
	}
}

func TestSetKeyRefusesAnUnknownProviderAndArgumentsAsKeys(t *testing.T) {
	for _, args := range [][]string{{"anthropic"}, {}, {"openrouter", keyThatMustNotPrint}} {
		store := &fakeKeyStore{}
		err := runSetKey(t.Context(), args, pipeWith(t, keyThatMustNotPrint), new(bytes.Buffer), new(bytes.Buffer), store)
		if err == nil || len(store.keys) != 0 || strings.Contains(err.Error(), keyThatMustNotPrint) {
			t.Errorf("%v: error = %v, keys = %d", args, err, len(store.keys))
		}
	}
	if err := runRemoveKey(t.Context(), []string{"anthropic"}, new(bytes.Buffer), &fakeKeyStore{}); err == nil || !strings.Contains(err.Error(), "unknown provider") {
		t.Errorf("remove-key of an unknown provider: %v", err)
	}
}

func TestSetKeyRefusesEmptyOrSeveralLines(t *testing.T) {
	for name, input := range map[string]string{"empty": "", "blank": " \n", "two lines": keyThatMustNotPrint + "\nsecond\n"} {
		store := &fakeKeyStore{}
		err := runSetKey(t.Context(), []string{"opencode-go"}, pipeWith(t, input), new(bytes.Buffer), new(bytes.Buffer), store)
		if err == nil || len(store.keys) != 0 || strings.Contains(err.Error(), keyThatMustNotPrint) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
}

func TestSetKeyFailureOfTheKeychainNamesNoKey(t *testing.T) {
	logged := captureLogOutput(t)
	keychainStore := keychain.NewWithBackend(failingBackend{})
	var out bytes.Buffer

	err := runSetKey(t.Context(), []string{"opencode-go"}, pipeWith(t, keyThatMustNotPrint), &out, new(bytes.Buffer), keychainStore)

	if err == nil || strings.Contains(err.Error(), keyThatMustNotPrint) || strings.Contains(out.String(), keyThatMustNotPrint) ||
		strings.Contains(logged.String(), keyThatMustNotPrint) {
		t.Fatalf("error = %v, output = %q", err, out.String())
	}
}

// failingBackend is a Keychain whose every call fails with a message that
// carries the key it was given.
type failingBackend struct{}

func (failingBackend) Find(string, string) ([]byte, error) {
	return nil, errors.New("find failed")
}

func (failingBackend) Store(_, _ string, secret []byte) error {
	return errors.New("store failed for " + string(secret))
}

func (failingBackend) Delete(string, string) error { return errors.New("delete failed") }

func TestRemoveKeyDeletesTheEntryOrSaysThereWasNone(t *testing.T) {
	store := &fakeKeyStore{keys: map[string]string{keychain.OpenCodeGoService: keyThatMustNotPrint}}
	var out bytes.Buffer

	if err := runRemoveKey(t.Context(), []string{"opencode-go"}, &out, store); err != nil || len(store.removed) != 1 {
		t.Fatalf("error = %v, removed = %v", err, store.removed)
	}
	if err := runRemoveKey(t.Context(), []string{"opencode-go"}, &out, store); err != nil {
		t.Fatalf("second remove: %v", err)
	}
	if !strings.Contains(out.String(), "Removed the opencode-go key") || !strings.Contains(out.String(), "No opencode-go key was set up") ||
		strings.Contains(out.String(), keyThatMustNotPrint) {
		t.Errorf("output = %q", out.String())
	}
}
