package redact

import (
	"strings"
	"testing"
)

func BenchmarkSyntheticToolOutputFiltering(b *testing.B) {
	output := strings.Repeat("Build task: right=12 Batch 25 finished at 19:45.\n", 140_000)
	b.SetBytes(int64(len(output)))
	b.ReportAllocs()
	for b.Loop() {
		if (Filter{}).Text(output) != output {
			b.Fatal("ordinary tool output changed")
		}
	}
}
