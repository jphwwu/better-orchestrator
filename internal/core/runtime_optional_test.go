package core

import (
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/opencode"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type backendWithoutCatalog struct {
	worker.Backend
	worker.ModelCheckSupport
}

func TestRuntimeOptionalBackendAndSessionDefaults(t *testing.T) {
	t.Parallel()
	s := capabilityService(t, nil)
	backend := &modelBackend{}
	s.backends.Register(worker.OpenCode, backendWithoutCatalog{backend, opencode.Backend{}})
	s.backends.Register(worker.Runtime(RuntimeCopilot), backendWithoutCatalog{backend, copilot.Backend{}})
	settings := worker.ModelSettings{Model: "broke/model"}

	report, err := s.RuntimeCapabilities(t.Context(), RuntimeCapabilitiesInput{Runtime: RuntimeOpenCode})
	if err != nil || len(report.Runtimes) != 1 || !strings.Contains(report.Runtimes[0].Note, "does not describe what it offers") || len(report.Runtimes[0].Roles) != 0 {
		t.Fatalf("capabilities without a Describer = %+v, %v", report, err)
	}
	if err := s.validateReviewerModel(t.Context(), ReviewerSpec{Runtime: RuntimeOpenCode, Model: settings.Model}); err == nil || !strings.Contains(err.Error(), "cannot validate") {
		t.Errorf("explicit reviewer model without a ModelValidator: %v", err)
	}
	if err := s.checkRestartCatalog(t.Context(), RuntimeCopilot, settings); err != nil {
		t.Errorf("Copilot retry preflight without a ModelValidator: %v", err)
	}

	receipt, err := s.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Model: settings.Model, Task: "Try this model."})
	if err != nil {
		t.Fatal(err)
	}
	status, err := s.WaitStatus(t.Context(), receipt.RequestID)
	if err != nil || status.Status != failed || status.BillingMode != worker.BillingUnknown || status.RuntimeRecord != nil {
		t.Fatalf("request without AccessSession or RecordKeeper = %s, billing %q, record %v, error %v", status.Status, status.BillingMode, status.RuntimeRecord, err)
	}
	if reason := s.stopEndsSession(&workerRun{worker: Worker{Runtime: RuntimeOpenCode}}); !strings.Contains(reason, "does not say that it keeps its session") {
		t.Errorf("interrupt refusal without SessionAfterStop = %q", reason)
	}
	reader := &workerRun{worker: Worker{Role: readOnly}}
	s.afterSessionEndedByCancel(reader, &requestRun{}, &modelSession{})
	if !reader.resumeStoredSession || reader.stopEndedSession != "" {
		t.Errorf("cancel without StopObserver asked to resume = %t, stop reason %q", reader.resumeStoredSession, reader.stopEndedSession)
	}
}

func TestRuntimeWithoutSessionStoreKeepsOwnedSessions(t *testing.T) {
	t.Parallel()
	s := capabilityService(t, nil)
	s.backends.Register(worker.OpenCode, &modelBackend{})
	removal := s.deleteOwnedSessions(Worker{Runtime: RuntimeOpenCode, NativeSessionID: "owned"}, nil)
	if !slices.Equal(removal.attempted, []string{"owned"}) || !slices.Equal(removal.remaining, removal.attempted) {
		t.Errorf("deletion without a SessionStore = %+v", removal)
	}
}
