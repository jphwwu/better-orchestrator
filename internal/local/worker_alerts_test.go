package local

import (
	"context"
	"testing"
)

// Test suites start real services; they must never reach the user's desktop.
func TestWorkerAlertsAreOffWhenTheEnvironmentTurnsThemOff(t *testing.T) {
	t.Setenv(alertsOffEnv, "1")

	attention, finished := workerAlerts(context.Background(), "shared", true)
	if attention != nil || finished != nil {
		t.Fatal("a service started with alerts turned off would notify or play sounds")
	}
}

func TestWorkerAlertsAreOnByDefault(t *testing.T) {
	t.Setenv(alertsOffEnv, "")

	attention, finished := workerAlerts(context.Background(), "shared", true)
	if attention == nil || finished == nil {
		t.Fatal("a service started without the variable would stay silent")
	}
}
