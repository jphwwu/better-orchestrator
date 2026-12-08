package local

import (
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestSilenceThresholdComesFromTheEnvironmentOrDefaultsToTwoMinutes(t *testing.T) {
	for value, want := range map[string]time.Duration{
		"":      core.DefaultSilenceThreshold,
		"90s":   90 * time.Second,
		"250ms": 250 * time.Millisecond,
		"0":     0,
		// An unusable value must not turn the display off by accident.
		"soon": core.DefaultSilenceThreshold,
		"-5s":  core.DefaultSilenceThreshold,
	} {
		t.Setenv(silenceThresholdEnv, value)
		if got := silenceThreshold(); got != want {
			t.Errorf("%s=%q: threshold = %v, want %v", silenceThresholdEnv, value, got, want)
		}
	}
}
