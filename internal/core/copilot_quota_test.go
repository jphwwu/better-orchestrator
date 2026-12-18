package core

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilotquota"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// copilotBackend opens sessions that report the Copilot AI credits billing
// path, like OpenCode does for one stored Copilot sign-in.
type copilotBackend struct{ billing worker.BillingMode }

func (copilotBackend) PreparesAtStart() bool { return true }

func (b copilotBackend) Open(_ context.Context, startup context.Context, _ worker.Descriptor, _, _ string) (worker.Session, worker.OpenInfo, error) {
	return &copilotSession{service: startup, billing: b.billing}, worker.OpenInfo{Provider: "github-copilot", Model: "gpt-5"}, nil
}

func (copilotBackend) Run(session worker.Session, _ worker.Request) (worker.Session, string, error) {
	return session, "done", nil
}

type copilotSession struct {
	service context.Context
	billing worker.BillingMode
}

func (*copilotSession) Close()                         {}
func (*copilotSession) Reusable() bool                 { return true }
func (*copilotSession) StopBackgroundTerminals() error { return nil }
func (s *copilotSession) Access() worker.Access        { return worker.Access{BillingMode: s.billing} }
func (s *copilotSession) AccessForPrompt(context.Context) worker.Access {
	return s.Access()
}
func (s *copilotSession) WaitForWork(wake <-chan struct{}) bool {
	select {
	case <-wake:
		return true
	case <-s.service.Done():
		return false
	}
}

// quotaSource counts its calls and answers with what the test set.
type quotaSource struct {
	calls  atomic.Int32
	answer copilotquota.Quota
	err    error
	called chan struct{}
}

func newQuotaSource() *quotaSource { return &quotaSource{called: make(chan struct{}, 16)} }

func (q *quotaSource) read(context.Context) (copilotquota.Quota, error) {
	q.calls.Add(1)
	q.called <- struct{}{}

	return q.answer, q.err
}

// waitIdle waits until the cache has no query running.
func waitIdle(t *testing.T, service *Service) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		service.copilotQuota.mu.Lock()
		fetching := service.copilotQuota.fetching
		service.copilotQuota.mu.Unlock()
		if !fetching {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the quota query never finished")
}

func newCopilotService(t *testing.T, billing worker.BillingMode, source *quotaSource) *Service {
	t.Helper()
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	service.backends.Register(worker.OpenCode, copilotBackend{billing: billing})
	service.SetCopilotQuotaSource(source.read)

	return service
}

func startCopilotWorker(t *testing.T, service *Service) Receipt {
	t.Helper()
	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Task: "Work"})
	if err != nil {
		t.Fatal(err)
	}
	if outcome, err := service.Wait(t.Context(), receipt.RequestID); err != nil || outcome.Status != completed {
		t.Fatalf("request = %+v, %v", outcome, err)
	}

	return receipt
}

func TestCopilotWorkerShowsRemainingCreditsInSnapshotAndRequestStatus(t *testing.T) {
	t.Parallel()
	reset := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	source := newQuotaSource()
	source.answer = copilotquota.Quota{RemainingPercent: 62, ResetsAt: reset}
	service := newCopilotService(t, worker.BillingCopilot, source)

	receipt := startCopilotWorker(t, service)
	<-source.called
	waitIdle(t, service)

	workers := service.List().Workers
	status, err := service.Status(receipt.RequestID)
	if err != nil || len(workers) != 1 {
		t.Fatalf("workers = %+v, status error = %v", workers, err)
	}
	for name, quota := range map[string]*AccountQuota{"snapshot": workers[0].AccountQuota, "request status": status.AccountQuota} {
		if quota == nil || quota.Status != "available" || quota.Unlimited || len(quota.Windows) != 1 ||
			quota.Windows[0].Remaining != 62 || !quota.Windows[0].ResetsAt.Equal(reset) {
			t.Errorf("%s quota = %+v, want 62%% left until %s", name, quota, reset)
		}
	}
}

func TestCopilotQuotaOfAnUnlimitedPlanIsUnlimited(t *testing.T) {
	t.Parallel()
	source := newQuotaSource()
	source.answer = copilotquota.Quota{Unlimited: true}
	service := newCopilotService(t, worker.BillingCopilot, source)

	startCopilotWorker(t, service)
	<-source.called
	waitIdle(t, service)

	quota := service.List().Workers[0].AccountQuota
	if quota == nil || !quota.Unlimited || len(quota.Windows) != 0 {
		t.Fatalf("quota = %+v, want unlimited", quota)
	}
}

func TestCopilotWorkerWithoutASnapshotShowsNoQuotaAndLogsNothing(t *testing.T) {
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	source := newQuotaSource()
	source.err = copilotquota.ErrNone
	service := newCopilotService(t, worker.BillingCopilot, source)

	receipt := startCopilotWorker(t, service)
	<-source.called
	waitIdle(t, service)

	status, _ := service.Status(receipt.RequestID)
	if quota := service.List().Workers[0].AccountQuota; quota != nil || status.AccountQuota != nil || logged.Len() != 0 {
		t.Fatalf("quota = %+v, request quota = %+v, log = %q; want nothing", quota, status.AccountQuota, logged.String())
	}
}

func TestFailedCopilotQuotaQueryLeavesTheFieldOutAndLogsOneLine(t *testing.T) {
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	source := newQuotaSource()
	source.err = errors.New("account.getQuota: error -32000: Not authenticated")
	service := newCopilotService(t, worker.BillingCopilot, source)

	receipt := startCopilotWorker(t, service)
	<-source.called
	waitIdle(t, service)
	// More requests inside the cache window neither query nor log again.
	for range 2 {
		next, err := service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "More"}, Coordinator)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.Wait(t.Context(), next.RequestID); err != nil {
			t.Fatal(err)
		}
	}

	status, _ := service.Status(receipt.RequestID)
	if quota := service.List().Workers[0].AccountQuota; quota != nil || status.AccountQuota != nil {
		t.Fatalf("quota = %+v, request quota = %+v, want the field left out", quota, status.AccountQuota)
	}
	if lines := strings.Count(logged.String(), "Copilot AI credits quota unavailable"); lines != 1 || !strings.Contains(logged.String(), "Not authenticated") {
		t.Fatalf("log = %q, want one line naming the failure", logged.String())
	}
	if calls := source.calls.Load(); calls != 1 {
		t.Fatalf("source called %d times, want once", calls)
	}
}

func TestCopilotQuotaIsQueriedAtStartAndAfterAFinishedRequestAndCachedForFiveMinutes(t *testing.T) {
	t.Parallel()
	source := newQuotaSource()
	source.answer = copilotquota.Quota{RemainingPercent: 80}
	service := newCopilotService(t, worker.BillingCopilot, source)

	receipt := startCopilotWorker(t, service)
	<-source.called
	waitIdle(t, service)
	if calls := source.calls.Load(); calls != 1 {
		t.Fatalf("source called %d times by the start and its request, want once", calls)
	}

	age := func(by time.Duration) {
		service.copilotQuota.mu.Lock()
		defer service.copilotQuota.mu.Unlock()
		service.copilotQuota.fetchedAt = service.copilotQuota.fetchedAt.Add(-by)
	}
	submit := func() {
		t.Helper()
		next, err := service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "More"}, Coordinator)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.Wait(t.Context(), next.RequestID); err != nil {
			t.Fatal(err)
		}
		waitIdle(t, service)
	}

	age(4 * time.Minute)
	submit()
	if calls := source.calls.Load(); calls != 1 {
		t.Fatalf("source called %d times after a request inside the cache window, want once", calls)
	}

	age(2 * time.Minute)
	submit()
	if calls := source.calls.Load(); calls != 2 {
		t.Fatalf("source called %d times after a request past the cache window, want twice", calls)
	}
}

func TestCopilotQuotaIsNotQueriedForAWorkerOnAnotherBillingPath(t *testing.T) {
	t.Parallel()
	source := newQuotaSource()
	source.answer = copilotquota.Quota{RemainingPercent: 80}
	service := newCopilotService(t, worker.BillingAPI, source)

	startCopilotWorker(t, service)
	waitIdle(t, service)

	if calls := source.calls.Load(); calls != 0 {
		t.Fatalf("source called %d times for a worker billed through the API, want never", calls)
	}
	if quota := service.List().Workers[0].AccountQuota; quota == nil || quota.Status != "unavailable" {
		t.Fatalf("quota = %+v, want the usual unavailable status", quota)
	}
}

func TestCopilotWorkerWithoutASourceShowsNoQuota(t *testing.T) {
	t.Parallel()
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	service.backends.Register(worker.OpenCode, copilotBackend{billing: worker.BillingCopilot})

	startCopilotWorker(t, service)

	if quota := service.List().Workers[0].AccountQuota; quota != nil {
		t.Fatalf("quota = %+v, want none without a source", quota)
	}
}

// The quota is asked with the token of the service's environment, which no
// Copilot CLI worker uses, so it can belong to another account.
func TestCopilotCLIWorkerShowsNoQuotaWhileATokenIsSet(t *testing.T) {
	source := newQuotaSource()
	source.answer = copilotquota.Quota{RemainingPercent: 62}
	service := newCopilotService(t, worker.BillingCopilot, source)
	startCopilotWorker(t, service)
	<-source.called
	waitIdle(t, service)

	shown := func(runtime Runtime) bool {
		run := &workerRun{worker: Worker{Runtime: runtime, BillingMode: worker.BillingCopilot}}
		service.applyCopilotQuota(run)
		return run.worker.AccountQuota != nil
	}
	for _, name := range []string{"COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN"} {
		t.Setenv(name, "")
	}
	if !shown(RuntimeCopilot) || !shown(RuntimeOpenCode) {
		t.Error("a worker shows no quota without a token")
	}
	t.Setenv("GH_TOKEN", "dummy-value")
	if shown(RuntimeCopilot) {
		t.Error("a Copilot CLI worker shows the quota of the token's account")
	}
	if !shown(RuntimeOpenCode) {
		t.Error("an OpenCode worker lost its quota")
	}
}
