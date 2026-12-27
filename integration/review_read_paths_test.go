package integration

import (
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const (
	readPathReviewWriterTask  = "Write an answer."
	readPathReviewWriterReply = "Writer fixture ready."
)

func TestInstalledOpenCodeReviewAndVerifierReadWriterPaths(t *testing.T) {
	fixture := newReadPathFixture(t, "")
	ticket := filepath.Join(fixture.spec, "ticket.md")
	results := &toolResults{}
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if !request.hasTool("read") {
			return map[string]any{"content": "Title"}
		}

		var task strings.Builder
		for _, message := range request.Messages {
			if message.Role == "user" {
				task.Write(message.Content)
			}
		}
		phase, reply := readPathReviewReply(task.String())
		for _, tool := range []string{"shell", "bash", "edit", "write", "patch", "apply_patch"} {
			if request.hasTool(tool) {
				t.Errorf("OpenCode %s offered write-capable tool %s", phase, tool)
			}
		}
		id := "read-" + phase
		if !request.hasResult(id) {
			return openCodeTool(id, "read", map[string]string{"path": ticket})
		}
		results.record(request, id)
		return map[string]any{"content": reply}
	})
	h := newSessionFixture(t)
	runReviewWithReadPath(h, fixture.spec, "opencode")

	for _, phase := range []string{"reviewer", "verifier"} {
		if output := results.load("read-" + phase); !strings.Contains(output, readPathMarker) {
			t.Errorf("OpenCode %s read = %q, want the ticket", phase, output)
		}
	}
	fixture.unchanged(t)
}

func TestInstalledClaudeCodeReviewAndVerifierReadWriterPaths(t *testing.T) {
	fixture := newReadPathFixture(t, "")
	ticket := filepath.Join(fixture.spec, "ticket.md")
	var results sync.Map
	models := map[string]func(http.ResponseWriter, *http.Request, claudeModelRequest){}
	var mu sync.Mutex
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, r *http.Request, request claudeModelRequest) {
		var task strings.Builder
		for _, message := range request.Messages {
			if message.Role == "user" {
				for _, block := range message.Content {
					task.WriteString(block.Text)
				}
			}
		}
		phase, reply := readPathReviewReply(task.String())

		mu.Lock()
		model := models[phase]
		if model == nil {
			calls := []readPathCall{
				{"toolu_read_" + phase, "Read", map[string]string{"file_path": ticket}},
				{"toolu_write_" + phase, "Write", map[string]string{"file_path": ticket, "content": "changed"}},
			}
			model = claudeReadPathModel(calls, reply, &results)
			models[phase] = model
		}
		mu.Unlock()
		model(w, r, request)
	})
	runReviewWithReadPath(h, fixture.spec, "claude-code")

	for _, phase := range []string{"reviewer", "verifier"} {
		if output := loadResult(&results, "toolu_read_"+phase); !strings.HasPrefix(output, "error=false") || !strings.Contains(output, readPathMarker) {
			t.Errorf("Claude Code %s read = %q, want the ticket", phase, output)
		}
		if output := loadResult(&results, "toolu_write_"+phase); !strings.HasPrefix(output, "error=true") {
			t.Errorf("Claude Code %s write = %q, want a refusal", phase, output)
		}
	}
	fixture.unchanged(t)
}

var readPathReviewFindingID = regexp.MustCompile(`request_[A-Z2-7]+-1`)

func readPathReviewReply(task string) (phase, reply string) {
	if id := readPathReviewFindingID.FindString(task); id != "" {
		return "verifier", `{"findings":[{"id":"` + id + `","status":"refuted","reason":"Checked the ticket."}]}`
	}
	const verdict = `{"verdict":"findings","findings":[{"file":"answer","line":1,"message":"Check the answer against the ticket."}]}`
	match := coverageID.FindStringSubmatch(task)
	if len(match) == 0 {
		return "reviewer", verdict
	}
	return "reviewer", citeFixture(match[1], verdict, []core.ReviewClaim{
		{Source: "requirement-1", Line: 1, Quote: readPathReviewWriterTask, Status: "checked", Reason: "Read ticket"},
		{Source: "untracked-1", Line: 1, Quote: "41", Status: "disputed", Reason: "Check the answer"},
	})
}

func runReviewWithReadPath(h *harness, path, runtime string) {
	h.t.Helper()
	commitInitialFile(h)
	writer := cliJSON[testReceipt](h, "start", "--runtime", "codex", "--role", "writing", "--repo", h.repo,
		"--read-path", path, "--task", readPathReviewWriterTask)
	status := cliJSON[core.RequestStatus](h, "wait", writer.RequestID)
	if status.Status != "completed" || status.Reply != readPathReviewWriterReply || status.Worktree == nil {
		h.t.Fatalf("writer status = %+v", status)
	}
	writeClaudeTestFile(h.t, filepath.Join(status.Worktree.Path, "answer"), "41\n")

	reviewer := cliJSON[testReceipt](h, "review", writer.RequestID, "--reviewer-runtime", runtime, "--verify-findings")
	reviewed := cliJSON[core.RequestStatus](h, "wait", reviewer.RequestID)
	if reviewed.Review == nil || reviewed.Review.Verification == nil || reviewed.Review.Verification.RequestID == "" {
		h.t.Fatalf("reviewer did not start verification: %+v", reviewed)
	}
	verifierID := reviewed.Review.Verification.RequestID
	verified := cliJSON[core.RequestStatus](h, "wait", verifierID)
	if verified.Review == nil || verified.Review.Status != "clean after verification" {
		h.t.Fatalf("verified review = %+v", verified)
	}

	for _, id := range []string{reviewer.RequestID, verifierID} {
		status := cliJSON[core.RequestStatus](h, "status", id)
		if !slices.Equal(status.ReadPaths, []string{path}) || status.Role != "read-only" {
			h.t.Errorf("status of %s has read paths %q and role %s, want %q and read-only", id, status.ReadPaths, status.Role, path)
		}
	}
}
