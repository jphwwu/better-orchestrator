package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/codexquota"
	"github.com/jphwwu/better-orchestrator/internal/keychain"
	"github.com/jphwwu/better-orchestrator/internal/providerquota"
)

// fakeCodexReader stands in for the short App Server read and counts the
// processes it would have started.
type fakeCodexReader struct {
	calls  atomic.Int32
	delay  time.Duration
	limits codexquota.Limits
	err    error
	// hang makes the read wait for its context, like an App Server that
	// never answers.
	hang bool
}

func (f *fakeCodexReader) read(ctx context.Context) (codexquota.Limits, error) {
	f.calls.Add(1)
	if f.hang {
		<-ctx.Done()
		return codexquota.Limits{}, fmt.Errorf("account/rateLimits/read: %w", ctx.Err())
	}
	time.Sleep(f.delay)
	return f.limits, f.err
}

func codexAccountAnswer() codexquota.Limits {
	return codexquota.Limits{
		PlanType: "pro",
		Primary:  &codexquota.Window{UsedPercent: 25, DurationMinutes: 300, ResetsAt: quotaClock.Add(2 * time.Hour)},
		Buckets: []codexquota.Bucket{
			{LimitID: "codex", Primary: &codexquota.Window{UsedPercent: 25, DurationMinutes: 300}},
			{LimitID: "codex_spark", LimitName: "Spark", Primary: &codexquota.Window{UsedPercent: 5, DurationMinutes: 300, ResetsAt: quotaClock.Add(time.Hour)}},
		},
		Credits:    &codexquota.Credits{HasCredits: true, Balance: "12.5"},
		Individual: &codexquota.IndividualLimit{Used: ptr(4.0), Limit: ptr(20.0), Unit: "USD"},
	}
}

func quotaServiceWithCodex(t *testing.T, root string, reader *fakeCodexReader) *Service {
	t.Helper()
	service := quotaService(t, root)
	service.SetCodexAccountReader(reader.read)
	return service
}

func TestCodexWithoutASessionIsReadWithAShortAppServer(t *testing.T) {
	t.Parallel()
	reader := &fakeCodexReader{limits: codexAccountAnswer()}
	service := quotaServiceWithCodex(t, t.TempDir(), reader)

	source := sourceOf(t, reportOf(t, service), QuotaSourceCodex)

	primary := limitOf(t, source, "primary")
	if source.Status != QuotaAvailable || source.PlanType != "pro" || *primary.UsedPercent != 25 {
		t.Fatalf("codex = %+v", source)
	}
	spark := limitOf(t, source, "Spark primary")
	credits := limitOf(t, source, "credits")
	individual := limitOf(t, source, "individual limit")
	if spark.LimitID != "codex_spark" || *spark.UsedPercent != 5 || credits.Balance != "12.5" || !*credits.HasCredits ||
		*individual.Used != 4 || *individual.Entitled != 20 || *individual.Remaining != 16 || individual.Unit != "USD" {
		t.Errorf("extras = %+v %+v %+v", spark, credits, individual)
	}
	for _, limit := range source.Limits {
		if limit.Name == "codex primary" {
			t.Errorf("the account's own bucket shows twice: %+v", limit)
		}
	}
}

func TestSecondQuotaCallWithinFiveMinutesStartsNoCodexProcess(t *testing.T) {
	t.Parallel()
	reader := &fakeCodexReader{limits: codexAccountAnswer()}
	service := quotaServiceWithCodex(t, t.TempDir(), reader)

	reportOf(t, service)
	service.now = func() time.Time { return quotaClock.Add(4 * time.Minute) }
	reportOf(t, service)

	if calls := reader.calls.Load(); calls != 1 {
		t.Fatalf("the App Server started %d times, want once", calls)
	}
	service.now = func() time.Time { return quotaClock.Add(6 * time.Minute) }
	reportOf(t, service)
	if calls := reader.calls.Load(); calls != 2 {
		t.Fatalf("after five minutes the App Server started %d times in all, want twice", calls)
	}
}

func TestCodexLimitsAnOpenSessionReadStartNoAppServer(t *testing.T) {
	t.Parallel()
	reader := &fakeCodexReader{limits: codexAccountAnswer()}
	service := quotaServiceWithCodex(t, t.TempDir(), reader)
	service.recordPlanLimits(codexLimits(30, 2*time.Hour), false)

	reportOf(t, service)

	if calls := reader.calls.Load(); calls != 0 {
		t.Fatalf("the App Server started %d times beside a session's fresh read", calls)
	}
}

func TestTwoServicesOfOneRootStartOneCodexProcess(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	reader := &fakeCodexReader{limits: codexAccountAnswer(), delay: 200 * time.Millisecond}
	first, second := quotaServiceWithCodex(t, root, reader), quotaServiceWithCodex(t, root, reader)

	var group sync.WaitGroup
	reports := make([]AccountQuotaReport, 2)
	for index, service := range []*Service{first, second} {
		group.Go(func() { reports[index] = reportOf(t, service) })
	}
	group.Wait()

	if calls := reader.calls.Load(); calls != 1 {
		t.Fatalf("two services started %d App Servers, want one", calls)
	}
	for index, report := range reports {
		if source := sourceOf(t, report, QuotaSourceCodex); source.Status != QuotaAvailable {
			t.Errorf("service %d shows %+v", index, source)
		}
	}
}

func TestCodexReadFailuresShowNoDataOrStaleWithTheReason(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		reader *fakeCodexReader
		want   string
	}{
		"does not start":    {&fakeCodexReader{err: fmt.Errorf("start Codex App Server: %w", exec.ErrNotFound)}, "did not start"},
		"never answers":     {&fakeCodexReader{hang: true}, "did not answer in time"},
		"usage unavailable": {&fakeCodexReader{err: codexquota.ErrUsageUnavailable}, "usage of this account is unavailable"},
		"not signed in":     {&fakeCodexReader{err: codexquota.ErrNotSignedIn}, "not signed in"},
	} {
		t.Run(name, func(t *testing.T) {
			service := quotaServiceWithCodex(t, t.TempDir(), test.reader)
			service.quotaReads.timeout = 100 * time.Millisecond

			start := time.Now()
			source := sourceOf(t, reportOf(t, service), QuotaSourceCodex)

			if time.Since(start) > 5*time.Second {
				t.Errorf("the call took %s", time.Since(start))
			}
			if source.Status != QuotaNoData || !strings.Contains(source.Reason, test.want) {
				t.Errorf("codex = %+v, want no-data saying %q", source, test.want)
			}
		})
	}
}

func TestFailedCodexReadAfterOldValuesShowsThemStaleWithTheReason(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	quotaService(t, root).recordPlanLimits(codexLimits(30, 5*time.Hour), false)
	reader := &fakeCodexReader{err: codexquota.ErrNotSignedIn}
	later := quotaServiceWithCodex(t, root, reader)
	later.now = func() time.Time { return quotaClock.Add(time.Hour) }

	source := sourceOf(t, reportOf(t, later), QuotaSourceCodex)

	if source.Status != QuotaStale || !strings.Contains(source.Reason, "not signed in") || *limitOf(t, source, "primary").UsedPercent != 30 {
		t.Fatalf("codex = %+v", source)
	}
}

// fakeKeys is a Keychain with the given entries.
type fakeKeys struct {
	keys  map[string]string
	reads atomic.Int32
	err   error
}

func (f *fakeKeys) Key(_ context.Context, service string) (string, error) {
	f.reads.Add(1)
	if f.err != nil {
		return "", f.err
	}
	if key, found := f.keys[service]; found {
		return key, nil
	}
	return "", keychain.ErrNotFound
}

func (f *fakeKeys) SetupCommand(service string) string {
	return "better-orchestrator quotas set-key " + strings.TrimPrefix(service, "better-orchestrator-")
}

// fakeProviders answers like OpenCode Go and OpenRouter and records the key
// each was asked with.
type fakeProviders struct {
	meters        []providerquota.Meter
	meterErr      error
	router        providerquota.OpenRouter
	routerErr     error
	openCodeCalls atomic.Int32
	routerCalls   atomic.Int32
}

func (f *fakeProviders) OpenCodeGo(_ context.Context, key string) ([]providerquota.Meter, error) {
	f.openCodeCalls.Add(1)
	return f.meters, f.meterErr
}

func (f *fakeProviders) OpenRouter(_ context.Context, key string) (providerquota.OpenRouter, error) {
	f.routerCalls.Add(1)
	return f.router, f.routerErr
}

func goMeters() []providerquota.Meter {
	return []providerquota.Meter{
		{Name: "5h", DurationMinutes: 300, UsedPercent: ptr(40.0), Status: "ok", ResetsAt: quotaClock.Add(3 * time.Hour)},
		{Name: "weekly", DurationMinutes: 10080, UsedPercent: ptr(81.0), ResetsAt: quotaClock.Add(72 * time.Hour)},
		{Name: "monthly", RemainingPercent: ptr(90.0), ResetsAt: quotaClock.Add(400 * time.Hour)},
	}
}

func routerAnswer() providerquota.OpenRouter {
	return providerquota.OpenRouter{
		Credits: &providerquota.OpenRouterCredits{TotalCredits: 50, TotalUsage: 42.25},
		Key:     &providerquota.OpenRouterKey{Limit: ptr(20.0), LimitRemaining: ptr(7.5), LimitReset: "monthly", UsageMonthly: ptr(12.5)},
	}
}

const leakingKey = "test-key-that-must-not-leak"

func quotaServiceWithProviders(t *testing.T, root string, keys *fakeKeys, providers *fakeProviders) *Service {
	t.Helper()
	service := quotaService(t, root)
	service.SetQuotaKeyStore(keys, providers)
	return service
}

func bothKeys() *fakeKeys {
	return &fakeKeys{keys: map[string]string{keychain.OpenCodeGoService: leakingKey, keychain.OpenRouterService: leakingKey}}
}

func TestOpenCodeGoShowsItsThreeMeters(t *testing.T) {
	t.Parallel()
	service := quotaServiceWithProviders(t, t.TempDir(), bothKeys(), &fakeProviders{meters: goMeters(), router: routerAnswer()})

	source := sourceOf(t, reportOf(t, service), QuotaSourceOpenCodeGo)

	fiveHours, weekly, monthly := limitOf(t, source, "5h"), limitOf(t, source, "weekly"), limitOf(t, source, "monthly")
	if source.Status != QuotaAvailable || *fiveHours.RemainingPercent != 60 || fiveHours.DurationMinutes != 300 || fiveHours.Status != "ok" ||
		*weekly.UsedPercent != 81 || *monthly.UsedPercent != 10 || !monthly.ResetsAt.Equal(quotaClock.Add(400*time.Hour)) || source.ReadAt.IsZero() {
		t.Fatalf("opencode-go = %+v", source)
	}
}

func TestOpenRouterShowsTheAccountCreditsAndTheKeyLimit(t *testing.T) {
	t.Parallel()
	service := quotaServiceWithProviders(t, t.TempDir(), bothKeys(), &fakeProviders{meters: goMeters(), router: routerAnswer()})

	source := sourceOf(t, reportOf(t, service), QuotaSourceOpenRouter)

	credits, key := limitOf(t, source, "account credits"), limitOf(t, source, "key limit")
	if source.Status != QuotaAvailable || *credits.RemainingUSD != 7.75 || *credits.LimitUSD != 50 || credits.Unit != "USD" ||
		*key.LimitUSD != 20 || *key.RemainingUSD != 7.5 || *key.UsedUSD != 12.5 || key.ResetPeriod != "monthly" ||
		!key.ResetsAt.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("openrouter = %+v", source)
	}
}

func TestOpenRouterKeyWithoutLimitShowsTheCreditsAlone(t *testing.T) {
	t.Parallel()
	answer := providerquota.OpenRouter{Credits: &providerquota.OpenRouterCredits{TotalCredits: 10, TotalUsage: 1},
		Key: &providerquota.OpenRouterKey{Usage: ptr(1.0)}}
	service := quotaServiceWithProviders(t, t.TempDir(), bothKeys(), &fakeProviders{meters: goMeters(), router: answer})

	source := sourceOf(t, reportOf(t, service), QuotaSourceOpenRouter)

	if source.Status != QuotaAvailable || len(source.Limits) != 1 || !strings.Contains(source.Reason, "no limit of its own") {
		t.Fatalf("openrouter = %+v", source)
	}
}

func TestMissingKeysShowNoDataWithTheCommandToAddThem(t *testing.T) {
	t.Parallel()
	keys := &fakeKeys{}
	providers := &fakeProviders{meters: goMeters(), router: routerAnswer()}
	service := quotaServiceWithProviders(t, t.TempDir(), keys, providers)

	report := reportOf(t, service)

	for _, name := range []string{QuotaSourceOpenCodeGo, QuotaSourceOpenRouter} {
		source := sourceOf(t, report, name)
		if source.Status != QuotaNoData || !strings.Contains(source.Reason, "no key set up") || !strings.Contains(source.Reason, "better-orchestrator quotas set-key") {
			t.Errorf("%s = %+v", name, source)
		}
	}
	if providers.openCodeCalls.Load()+providers.routerCalls.Load() != 0 {
		t.Error("a provider was asked without a key")
	}

	// A key added later is read at once: no provider was asked for the
	// missing one, so the five minutes do not hold.
	keys.keys = bothKeys().keys
	if source := sourceOf(t, reportOf(t, service), QuotaSourceOpenCodeGo); source.Status != QuotaAvailable {
		t.Errorf("after the key was added: %+v", source)
	}
}

func TestProviderFailuresShowNoDataWithAReasonThatNeverNamesTheKey(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		err  error
		want string
	}{
		"401":     {fmt.Errorf("%w: %s", providerquota.ErrRejected, leakingKey), "refused the key"},
		"network": {fmt.Errorf("dial %s: %w", leakingKey, providerquota.NetworkError{}), "could not be reached"},
		"status":  {providerquota.StatusError{Status: 502}, "HTTP 502"},
		"shape":   {providerquota.ErrShape, "shape this build does not read"},
	} {
		t.Run(name, func(t *testing.T) {
			service := quotaServiceWithProviders(t, t.TempDir(), bothKeys(), &fakeProviders{meterErr: test.err, routerErr: test.err})

			report := reportOf(t, service)

			for _, source := range []string{QuotaSourceOpenCodeGo, QuotaSourceOpenRouter} {
				got := sourceOf(t, report, source)
				if got.Status != QuotaNoData || !strings.Contains(got.Reason, test.want) || strings.Contains(got.Reason, leakingKey) {
					t.Errorf("%s = %+v", source, got)
				}
			}
		})
	}
}

func TestProvidersAreAskedAtMostEveryFiveMinutesOverTheServicesOfARoot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	providers := &fakeProviders{meters: goMeters(), router: routerAnswer()}
	first := quotaServiceWithProviders(t, root, bothKeys(), providers)
	second := quotaServiceWithProviders(t, root, bothKeys(), providers)

	reportOf(t, first)
	second.now = func() time.Time { return quotaClock.Add(4 * time.Minute) }
	report := reportOf(t, second)

	if providers.openCodeCalls.Load() != 1 || providers.routerCalls.Load() != 1 {
		t.Fatalf("calls = %d, %d; want one each", providers.openCodeCalls.Load(), providers.routerCalls.Load())
	}
	if source := sourceOf(t, report, QuotaSourceOpenCodeGo); source.Status != QuotaAvailable || source.AgeSeconds != 240 {
		t.Errorf("the second service shows %+v", source)
	}

	second.now = func() time.Time { return quotaClock.Add(5 * time.Minute) }
	reportOf(t, second)
	if providers.openCodeCalls.Load() != 2 {
		t.Errorf("after five minutes OpenCode Go was asked %d times in all, want twice", providers.openCodeCalls.Load())
	}
}

func TestAFailedProviderReadAlsoWaitsFiveMinutes(t *testing.T) {
	t.Parallel()
	providers := &fakeProviders{meterErr: providerquota.NetworkError{}, routerErr: providerquota.NetworkError{}}
	service := quotaServiceWithProviders(t, t.TempDir(), bothKeys(), providers)

	reportOf(t, service)
	reportOf(t, service)

	if providers.openCodeCalls.Load() != 1 {
		t.Fatalf("OpenCode Go was asked %d times, want once", providers.openCodeCalls.Load())
	}
}

// The key reaches no file of the state root, no answer of account_quotas and
// no log line, whatever the provider answers.
func TestProviderKeysReachNoFileNoAnswerAndNoLog(t *testing.T) {
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })

	for name, providers := range map[string]*fakeProviders{
		"success": {meters: goMeters(), router: routerAnswer()},
		"failure": {meterErr: errors.New("bad key " + leakingKey), routerErr: errors.New("bad key " + leakingKey)},
		"refused": {meterErr: fmt.Errorf("%w: %s", providerquota.ErrRejected, leakingKey), routerErr: providerquota.ErrRejected},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			service := quotaServiceWithProviders(t, root, bothKeys(), providers)

			encoded, err := json.Marshal(reportOf(t, service))
			if err != nil {
				t.Fatal(err)
			}

			if strings.Contains(string(encoded), leakingKey) {
				t.Errorf("the answer names the key: %s", encoded)
			}
			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				content, _ := os.ReadFile(filepath.Join(root, entry.Name()))
				if strings.Contains(string(content), leakingKey) {
					t.Errorf("%s names the key", entry.Name())
				}
			}
			if _, err := os.Stat(filepath.Join(root, PlanLimitsFileName)); err != nil {
				t.Errorf("no %s was written: %v", PlanLimitsFileName, err)
			}
		})
	}
	if strings.Contains(logged.String(), leakingKey) {
		t.Errorf("the log names the key: %s", logged.String())
	}
}

func TestProvidersNotSetUpInAServiceSaySo(t *testing.T) {
	t.Parallel()
	report := reportOf(t, quotaService(t, t.TempDir()))

	for _, name := range []string{QuotaSourceOpenCodeGo, QuotaSourceOpenRouter} {
		if source := sourceOf(t, report, name); source.Status != QuotaNoData || !strings.Contains(source.Reason, "not read in this service") {
			t.Errorf("%s = %+v", name, source)
		}
	}
}

// An older build of the service rewrites plan-limits.json with the keys it
// knows and keeps the others: the provider values and the read times survive.
func TestProviderValuesSurviveAWriteOfAnOlderBuild(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	providers := &fakeProviders{meters: goMeters(), router: routerAnswer()}
	reportOf(t, quotaServiceWithProviders(t, root, bothKeys(), providers))

	olderBuildWrite(t, root, func(document map[string]json.RawMessage) {
		document["codex"] = json.RawMessage(`{"read_at":"2026-12-11T12:00:00Z","plan_type":"plus"}`)
	})

	later := quotaServiceWithProviders(t, root, bothKeys(), providers)
	later.now = func() time.Time { return quotaClock.Add(time.Minute) }
	if source := sourceOf(t, reportOf(t, later), QuotaSourceOpenCodeGo); source.Status != QuotaAvailable {
		t.Errorf("after the older build wrote: %+v", source)
	}
	if providers.openCodeCalls.Load() != 1 {
		t.Errorf("OpenCode Go was asked %d times", providers.openCodeCalls.Load())
	}
}

// olderBuildWrite writes plan-limits.json the way an older build does: under
// the lock, keeping the keys it does not know, replacing the file atomically.
func olderBuildWrite(t *testing.T, root string, change func(map[string]json.RawMessage)) {
	t.Helper()
	path := filepath.Join(root, PlanLimitsFileName)
	unlock, err := lockPlanLimits(path + ".lock")
	if err != nil {
		t.Error(err)
		return
	}
	defer unlock()

	document := map[string]json.RawMessage{}
	if content, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(content, &document); err != nil {
			t.Errorf("the older build found a broken file: %v\n%s", err, content)
			return
		}
	}
	change(document)
	if err := writePrivateFileAtomically(path, document); err != nil {
		t.Error(err)
	}
}

// A Keychain that cannot be read says why with the package's own words only;
// any other error text stays out, as it could hold what the store read.
func TestUnreadableKeychainShowsItsReasonButNoForeignErrorText(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		err  error
		want string
	}{
		"unavailable": {keychain.ErrUnavailable, "Keychain not available on this platform"},
		"foreign":     {errors.New("store broke near " + leakingKey), "could not be read from the Keychain"},
	} {
		service := quotaServiceWithProviders(t, t.TempDir(), &fakeKeys{err: test.err}, &fakeProviders{})

		source := sourceOf(t, reportOf(t, service), QuotaSourceOpenRouter)

		if source.Status != QuotaNoData || !strings.Contains(source.Reason, test.want) || strings.Contains(source.Reason, leakingKey) {
			t.Errorf("%s: openrouter = %+v", name, source)
		}
	}
}

// A Keychain read that was denied or timed out, for example on a prompt
// nobody answered, counts as an attempt: within five minutes no call reads
// again and opens another prompt; after them the next call does.
func TestDeniedOrTimedOutKeychainReadsAreNotRepeatedWithinFiveMinutes(t *testing.T) {
	t.Parallel()
	for name, err := range map[string]error{
		"denied":    errors.New("read the key: the Keychain prompt was canceled"),
		"timed out": &keychain.TimeoutError{},
	} {
		t.Run(name, func(t *testing.T) {
			keys := &fakeKeys{err: err}
			service := quotaServiceWithProviders(t, t.TempDir(), keys, &fakeProviders{})

			reportOf(t, service)
			service.now = func() time.Time { return quotaClock.Add(4 * time.Minute) }
			report := reportOf(t, service)

			if reads := keys.reads.Load(); reads != 2 {
				t.Fatalf("the Keychain was read %d times, want once per provider", reads)
			}
			if source := sourceOf(t, report, QuotaSourceOpenRouter); source.Status != QuotaNoData ||
				!strings.Contains(source.Reason, "could not be read from the Keychain") {
				t.Errorf("openrouter = %+v", source)
			}
			service.now = func() time.Time { return quotaClock.Add(5 * time.Minute) }
			reportOf(t, service)
			if reads := keys.reads.Load(); reads != 4 {
				t.Errorf("after five minutes the Keychain was read %d times in all, want 4", reads)
			}
		})
	}
}

// blockingKeychain is a Keychain backend whose reads wait until release
// closes, like a prompt nobody answers.
type blockingKeychain struct {
	release chan struct{}
	finds   atomic.Int32
}

func (b *blockingKeychain) Find(string, string) ([]byte, error) {
	b.finds.Add(1)
	<-b.release
	return nil, keychain.ErrNotFound
}

func (b *blockingKeychain) Store(string, string, []byte) error { return errors.New("not used") }
func (b *blockingKeychain) Delete(string, string) error        { return errors.New("not used") }

// While a timed-out Keychain read still waits on its prompt, a call after the
// five minutes starts no second one and reports the same timeout.
func TestQuotaCallDuringABlockedKeychainReadStartsNoSecondOne(t *testing.T) {
	t.Parallel()
	backend := &blockingKeychain{release: make(chan struct{})}
	t.Cleanup(func() { close(backend.release) })
	service := quotaService(t, t.TempDir())
	service.SetQuotaKeyStore(keychain.NewWithBackend(backend), &fakeProviders{})
	service.quotaReads.timeout = 50 * time.Millisecond

	first := sourceOf(t, reportOf(t, service), QuotaSourceOpenRouter)
	service.now = func() time.Time { return quotaClock.Add(6 * time.Minute) }
	second := sourceOf(t, reportOf(t, service), QuotaSourceOpenRouter)

	if finds := backend.finds.Load(); finds != 2 {
		t.Fatalf("the Keychain was asked %d times, want once per provider", finds)
	}
	if !strings.Contains(first.Reason, "did not answer in time") || second.Reason != first.Reason {
		t.Errorf("first = %q, second = %q", first.Reason, second.Reason)
	}
}
