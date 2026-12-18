package core

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestCompactWorkerListKeepsActivityToOneShortLineAndDropsUnknownBilling(t *testing.T) {
	t.Parallel()
	script := "set -e\n" + strings.Repeat("echo a long line of a script && ", 20) + "\ntrue"
	list := CompactWorkerList(WorkerList{Workers: []Worker{
		{Runtime: RuntimeOpenCode, BillingMode: worker.BillingUnknown, LatestActivity: script},
		{Runtime: RuntimeCodex, BillingMode: worker.BillingChatGPT, LatestActivity: "Reading README.md"},
	}})

	activity := list.Workers[0].LatestActivity
	if strings.Contains(activity, "\n") || len([]rune(activity)) != MaxListedActivity || !strings.HasSuffix(activity, "…") {
		t.Fatalf("activity = %q (%d characters)", activity, len([]rune(activity)))
	}
	if list.Workers[0].BillingMode != "" || list.Workers[1].BillingMode != worker.BillingChatGPT || list.Workers[1].LatestActivity != "Reading README.md" {
		t.Fatalf("workers = %+v", list.Workers)
	}
}
