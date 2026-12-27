package integration

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestInterruptedHistoryRestoreKeepsEveryFilteredOutput(t *testing.T) {
	fixture, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", fixture)
	h := prepareHarness(t, http.NotFoundHandler(), suiteBinary, harnessLifetime)
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", h.stateDir)
	bulk := strings.Repeat("ordinary output\n", 16_384)
	writeStartHistory(t, h.stateDir, h.repo, "token=firstFixture\n"+bulk+"password: lastFixture")

	before := startHistoryDigests(t, h.stateDir)
	stage, err := os.MkdirTemp(h.stateDir, ".history-stage-")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := h.command("serve", "--check-history").CombinedOutput(); err != nil {
		t.Fatalf("check history: %v\n%s", err, out)
	}
	if _, err := os.Stat(stage); err != nil {
		t.Fatalf("the read-only check removed a stage: %v", err)
	}

	// The service discards abandoned stages under the lock immediately
	// before loading the records. Interrupt that start and use a new process.
	h.t, h.service = t, h.command("serve")
	if err := h.service.Start(); err != nil {
		t.Fatal(err)
	}
	func() {
		defer h.crash()
		pollUntil(t, func() bool {
			_, err := os.Stat(stage)
			return os.IsNotExist(err)
		})
	}()
	h.startService()
	client, err := local.UserClient()
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := client.Snapshot(h.context)
	if err != nil || len(snapshot.Requests) != startHistoryRequests {
		t.Fatalf("restored %d requests: %v", len(snapshot.Requests), err)
	}
	after := startHistoryDigests(t, h.stateDir)
	want := "token=[redacted]\n" + bulk + "password=[redacted]"
	for id, sum := range before {
		groups := snapshot.Requests[id].ToolGroups
		if after[id] != sum {
			t.Errorf("%s: changed original record", id)
		}
		if len(groups) != 1 || groups[0].Output != want {
			t.Errorf("%s: missing output or incorrect filtering", id)
		}
	}
}

func startHistoryDigests(t testing.TB, dir string) map[string][32]byte {
	t.Helper()
	sums := make(map[string][32]byte)
	for i := 1; i <= startHistoryRequests; i++ {
		id := fmt.Sprintf("request_synthetic_%03d", i)
		data, err := os.ReadFile(filepath.Join(dir, id+".json"))
		if err != nil {
			t.Fatal(err)
		}
		sums[id] = sha256.Sum256(data)
	}
	return sums
}
