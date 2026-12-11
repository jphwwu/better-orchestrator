package codex

import (
	"encoding/json"
	"testing"
)

type observedLimits struct {
	limits PlanLimits
	read   bool
	calls  int
}

func (o *observedLimits) observe(limits PlanLimits, read bool) {
	o.limits, o.read = limits, read
	o.calls++
}

const refreshResult = `{"rateLimits":{"planType":"plus","primary":{"usedPercent":41,"windowDurationMins":300,"resetsAt":1790000000}}}`

// The answer to a re-read is a fresh snapshot, not the late initial read the
// service merges into what it has: it is handed over as an update.
func TestAnswerToAReReadIsHandedOverAsAFreshUpdate(t *testing.T) {
	var observed observedLimits
	session := &Session{observePlanLimits: observed.observe}

	handled := session.handlePlanLimits(message{ID: json.RawMessage(planLimitsRefreshID), Result: json.RawMessage(refreshResult)})

	if !handled || observed.calls != 1 || observed.read || observed.limits.Primary == nil || observed.limits.Primary.UsedPercent != 41 {
		t.Fatalf("handled %t, observed %+v", handled, observed)
	}
}

func TestAnswerToAReReadWithoutWindowsChangesNothing(t *testing.T) {
	var observed observedLimits
	session := &Session{observePlanLimits: observed.observe}

	handled := session.handlePlanLimits(message{ID: json.RawMessage(planLimitsRefreshID), Result: json.RawMessage(`{"rateLimits":{}}`)})

	if !handled || observed.calls != 0 {
		t.Fatalf("handled %t, observed %+v", handled, observed)
	}
}

func TestFailedReReadIsHandledAndChangesNothing(t *testing.T) {
	var observed observedLimits
	session := &Session{observePlanLimits: observed.observe}

	handled := session.handlePlanLimits(message{ID: json.RawMessage(planLimitsRefreshID), Error: &rpcError{Message: "unsupported"}})

	if !handled || observed.calls != 0 {
		t.Fatalf("handled %t, observed %+v", handled, observed)
	}
}

type fakeLimitSession struct {
	open  bool
	asked int
}

func (f *fakeLimitSession) Reusable() bool { return f.open }
func (f *fakeLimitSession) RefreshPlanLimits() error {
	f.asked++
	return nil
}

func TestBackendReReadsOneOpenSessionAndForgetsClosedOnes(t *testing.T) {
	backend := &Backend{}
	closed, open, other := &fakeLimitSession{}, &fakeLimitSession{open: true}, &fakeLimitSession{open: true}
	backend.track(closed)
	backend.track(open)
	backend.track(other)

	asked := backend.RefreshPlanLimits()

	if !asked || closed.asked != 0 || open.asked+other.asked != 1 {
		t.Fatalf("asked %t; closed %d, open %d, other %d", asked, closed.asked, open.asked, other.asked)
	}
	if len(backend.limitSessions) != 2 {
		t.Errorf("tracked sessions = %d, want the closed one forgotten", len(backend.limitSessions))
	}
}

func TestBackendWithoutAnOpenSessionAsksNothing(t *testing.T) {
	backend := &Backend{}
	backend.track(&fakeLimitSession{})

	if backend.RefreshPlanLimits() {
		t.Fatal("RefreshPlanLimits reported an open session")
	}
	if len(backend.limitSessions) != 0 {
		t.Errorf("tracked sessions = %d", len(backend.limitSessions))
	}
}
