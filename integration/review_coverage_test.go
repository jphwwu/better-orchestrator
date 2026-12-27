package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

var coverageID = regexp.MustCompile(`Coverage snapshot ([0-9a-f]{64})`)

// A provider fixture can echo the snapshot from the prompt. The expected
// requirement, command and changed line come from the individual scenario.
func answerCoverage(snapshot, verdict, check string, followUp bool) string {
	claims := []core.ReviewClaim{{Source: "requirement-1", Line: 1, Quote: "Implement the answer", Status: "checked", Reason: "The answer was supplied."}}
	patch, text := "unstaged.patch", "+42"
	if strings.Contains(verdict, `"verdict":"findings"`) {
		text = "+41"
	}
	if followUp {
		patch = "committed.patch"
		claims = append(claims, core.ReviewClaim{Source: "requirement-2", Line: 4, Quote: "Check the fix", Status: "checked", Reason: "Reviewed the correction."})
	}
	if check != "" {
		quote := fmt.Sprintf("passed exit 0 %q", check)
		claims = append(claims, core.ReviewClaim{Source: "check-1", Line: 1, Quote: quote[:min(len(quote), 32)], Status: "checked", Reason: "Verified check passed."})
	}
	// The old 'main' line has no trailing newline. Its marker is line seven.
	claims = append(claims, core.ReviewClaim{Source: patch, Line: 8, Quote: text, Status: "checked", Reason: "Read the changed answer."})
	return citeFixture(snapshot, verdict, claims)
}

func citeFixture(snapshot, verdict string, claims []core.ReviewClaim) string {
	data, _ := json.Marshal(claims)
	return fmt.Sprintf(`{"snapshot":%q,"coverage":%s,%s`, snapshot, data, verdict[1:])
}

func TestReviewCoverageMissingStandardAcrossSurfaces(t *testing.T) {
	f := newSurfaceFixture(newSessionFixture(t))
	h := f.harness
	commitInitialFile(h)
	writeTestFile(t, filepath.Join(h.repo, "CODING_STANDARDS.md"), "Always use integers.\n")
	gitInCheckout(h, h.repo, "add", "CODING_STANDARDS.md")
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Set standards")
	writer := f.start(independent, "--role", "writing", "--check", "true")
	f.waitStatus(writer, "completed")
	waitForDeliveryWorkerReady(h, writer.WorkerID)
	checkout := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), writer.WorkerID)
	writeTestFile(t, filepath.Join(checkout.Path, "shared.txt"), "42\n")
	gitInCheckout(h, checkout.Path, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-am", "Answer")
	next := cliJSON[testReceipt](h, "submit", "--worker", writer.WorkerID, "--task", independent)
	f.waitStatus(next, "completed")
	waitForDeliveryWorkerReady(h, writer.WorkerID)
	reviewer := cliJSON[testReceipt](h, "review", next.RequestID, "--reviewer-runtime", "codex", "--submission-id", "skip-standards")
	f.waitStatus(reviewer, "completed")
	f.inspectEvidence(next, evidenceState{check: "passed", match: "verified", review: "incomplete", blocker: "review incomplete: Missing review coverage for CODING_STANDARDS.md", next: "Inspect the findings and run review or review_request on the final revision."})
}

// Exercise the local HTTP fixture without starting an installed runtime.
// A tool result can arrive without another copy of the preceding prompt.
func TestReviewCoverageScriptedProvider(t *testing.T) {
	snapshot := strings.Repeat("a", 64)
	var calls atomic.Int32
	steps := []checkStep{{"Independently review", "cat unstaged.patch", ""}, {"+42", "", `{"verdict":"clean"}`}}
	handler := checkProvider(t, steps, &calls, "make verify")
	for _, body := range []string{"Independently review. Coverage snapshot " + snapshot + ".", "+42"} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/responses", strings.NewReader(body)))
		if res.Code != http.StatusOK || body == "+42" && (!strings.Contains(res.Body.String(), snapshot) || !strings.Contains(res.Body.String(), "unstaged.patch") || !strings.Contains(res.Body.String(), "make verify")) {
			t.Fatalf("missing scripted coverage: %s", res.Body.String())
		}
	}
}
