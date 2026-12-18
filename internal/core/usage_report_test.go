package core

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestUsageWithoutTokenCountsSaysTheyAreNotReported(t *testing.T) {
	t.Parallel()
	modelOnly := (&WorkerUsage{EffectiveModel: "google/gemini-4-neon", EffectiveEffort: "high"}).snapshot()
	if !modelOnly.TokensNotReported {
		t.Fatalf("usage without token counts = %+v, want tokens_not_reported", modelOnly)
	}
	data, _ := json.Marshal(modelOnly)
	if !strings.Contains(string(data), `"tokens_not_reported":true`) {
		t.Fatalf("status JSON = %s", data)
	}

	counted := (&WorkerUsage{Latest: &TokenCounts{TotalTokens: 10}, Total: TokenCounts{TotalTokens: 10}}).snapshot()
	if counted.TokensNotReported {
		t.Fatalf("usage with token counts = %+v", counted)
	}
}
