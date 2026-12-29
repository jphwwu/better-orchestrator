package local

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestClientProjectsLegacyResponsesWithoutRepeatingDelivery(t *testing.T) {
	t.Setenv(autostartEnv, "1")
	output := strings.Repeat("tool output\n", 50_000)
	request := core.Request{
		Receipt: core.Receipt{RequestID: "request_old", Runtime: core.RuntimeCodex},
		Status:  "completed", Reply: "Done.",
		ToolGroups:    []core.ToolGroup{{Kind: "exec", Call: "go test", Output: output}},
		ReviewHistory: []core.Review{{Status: "findings", Findings: []core.ReviewFinding{{Message: "Prior finding"}}}},
	}

	type readResult func(*Client, context.Context, bool) (core.CoordinatorRequest, error)
	for _, test := range []struct {
		path   string
		legacy any
		read   readResult
	}{
		{"/v2/status/request_old", core.RequestStatus{Request: request, RequestWorkerStatus: core.RequestWorkerStatus{
			Runtime: request.Runtime, Role: "writing",
		}}, func(client *Client, ctx context.Context, detail bool) (core.CoordinatorRequest, error) {
			return client.Status(ctx, request.RequestID, detail)
		}},
		{"/v2/wait/request_old", request, func(client *Client, ctx context.Context, detail bool) (core.CoordinatorRequest, error) {
			return client.Wait(ctx, request.RequestID, detail)
		}},
		{"/v2/deliveries/wait", map[string]any{"bundle_id": "bundle_one", "results": []core.Request{request}}, func(client *Client, ctx context.Context, detail bool) (core.CoordinatorRequest, error) {
			bundle, err := client.WaitAny(ctx, detail, "", 0)
			if err != nil {
				return core.CoordinatorRequest{}, err
			}
			return bundle.Results[0], nil
		}},
	} {
		t.Run(test.path, func(t *testing.T) {
			client := clientForDirectory(t.TempDir(), coordinator)
			client.workerOwner.OwnerID = "conversation"
			calls := 0
			client.http.Transport = autostartProbe(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.URL.Path != test.path {
					t.Fatalf("unexpected request to %s", req.URL.Path)
				}
				response := httptest.NewRecorder()
				writeJSON(response, http.StatusOK, test.legacy)
				return response.Result(), nil
			})

			compact, err := test.read(client, t.Context(), false)
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(compact)
			if err != nil {
				t.Fatal(err)
			}
			if calls != 1 || len(data) >= 20_000 || compact.StepSummary.Steps != 1 || compact.Runtime != request.Runtime ||
				compact.Reply != request.Reply || strings.Contains(string(data), "Prior finding") || len(compact.ReviewHistory) != 1 {
				t.Fatalf("compact result: %d calls, %d bytes, %+v step summary", calls, len(data), compact.StepSummary)
			}

			full, err := test.read(client, t.Context(), true)
			if err != nil {
				t.Fatal(err)
			}
			data, err = json.Marshal(full.ReviewHistory)
			if err != nil {
				t.Fatal(err)
			}
			if calls != 2 || len(full.ToolGroups) != 1 || full.ToolGroups[0].Output != output || !strings.Contains(string(data), "Prior finding") {
				t.Fatal("debug result lost legacy tool output or review history")
			}
		})
	}
}

func TestWaitAnyBoundsFailuresWhenProjectingAnOlderServiceResponse(t *testing.T) {
	t.Setenv(autostartEnv, "1")
	client := clientForDirectory(t.TempDir(), coordinator)
	client.workerOwner.OwnerID = "conversation"
	client.http.Transport = autostartProbe(func(*http.Request) (*http.Response, error) {
		response := httptest.NewRecorder()
		group := core.ToolGroup{Kind: "exec", Call: "make test", Status: "failed", Output: "assertion failed"}
		writeJSON(response, http.StatusOK, map[string]any{"bundle_id": "bundle_one", "results": []core.Request{{
			ToolGroups: []core.ToolGroup{group, group, group, group},
		}}})
		return response.Result(), nil
	})

	bundle, err := client.WaitAny(t.Context(), false, "", 0)
	if err != nil || len(bundle.Results) != 1 {
		t.Fatalf("older service result = %+v, %v", bundle, err)
	}
	summary := bundle.Results[0].StepSummary
	if summary.Failed != 4 || len(summary.Failures) != 3 || summary.FailuresOmitted != 1 {
		t.Fatalf("older service failure summary = %+v", summary)
	}
}

func TestOlderStepFailureKeepsUnknownSandboxEvidence(t *testing.T) {
	const oldResult = `{"step_summary":{"failed_steps":1,"sandbox_failures":1,"failures":[{"command":"rg item","error":"Command denied by sandbox","reason":"Command denied by sandbox","likely_sandbox":true}]}}`
	result, err := decodeRequestResult([]byte(oldResult), false, false)
	if err != nil {
		t.Fatal(err)
	}
	summary := result.StepSummary
	if summary.Failed != 1 || summary.SandboxFailures != 1 || len(summary.Failures) != 1 {
		t.Fatalf("legacy summary = %+v", summary)
	}
	failure := summary.Failures[0]
	if !failure.LikelySandbox || failure.Reason != "Command denied by sandbox" || failure.SandboxEvidence != "" ||
		failure.ExitCode != nil || failure.NextCheck != "" {
		t.Fatalf("legacy failure = %+v", failure)
	}
	wire, err := json.Marshal(failure)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), "sandbox_evidence") || strings.Contains(string(wire), `"exit_code"`) {
		t.Fatalf("legacy failure re-encoded as %s", wire)
	}
	// A reported zero must remain distinct from a missing code.
	code := 0
	failure.ExitCode = &code
	wire, err = json.Marshal(failure)
	if err != nil || !strings.Contains(string(wire), `"exit_code":0`) {
		t.Fatalf("reported zero re-encoded as %s: %v", wire, err)
	}
}

func TestOlderCompactStatusCannotEstablishTestStart(t *testing.T) {
	const oldResult = `{"check":{"status":"passed"},"step_summary":{"failed_steps":1,"failures":[{"command":"gofmt -w candidate.go","exit_code":125,"reason":"Command denied by sandbox"}]}}`
	client := clientForDirectory(t.TempDir(), coordinator)
	calls := 0
	client.http.Transport = autostartProbe(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != http.MethodGet || req.URL.Path != "/v2/status/request_old" {
			t.Fatalf("unexpected request %s %s", req.Method, req.URL.Path)
		}
		response := httptest.NewRecorder()
		_, _ = response.WriteString(oldResult)
		return response.Result(), nil
	})
	result, err := client.Status(t.Context(), "request_old", false)
	if err != nil {
		t.Fatal(err)
	}
	summary := result.StepSummary
	if calls != 1 || result.AckID != "" || result.Check == nil || result.Check.Status != "passed" ||
		summary.LatestTest != nil || len(summary.Failures) != 1 || summary.Failures[0].TestStart != "" ||
		summary.Failures[0].TestCheck != "" {
		t.Fatalf("older service supplied no test start evidence: %+v", result)
	}
}

func TestTextRepliesPreserveTheFirstLineWhenFindingsExhaustTheMetadataBudget(t *testing.T) {
	const requestID = "request_failed"
	const diagnostic = "The worker failed to finish."
	findings := []core.ReviewFinding{{Message: strings.Repeat("x", 21_000)}}
	request := core.Request{
		Receipt: core.Receipt{RequestID: requestID, WorkerID: "worker_failed"},
		Status:  "failed", Error: diagnostic + "\nSecond line.",
		Review: &core.Review{
			WriterRequestID: requestID, Status: "findings", Findings: findings,
			Reviewers: []core.ReviewerResult{{Status: "findings", Findings: findings}},
		},
	}
	state := t.TempDir()
	record, err := json.Marshal(map[string]any{
		"worker":  core.Worker{ID: request.WorkerID, Role: "read-only"},
		"request": request,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, requestID+".json"), record, 0600); err != nil {
		t.Fatal(err)
	}
	service, err := core.NewService(t.Context(), state, "", "")
	if err != nil {
		t.Fatal(err)
	}
	status, err := service.Status(requestID)
	if err != nil {
		t.Fatal(err)
	}
	if status.CoordinatorResult(false).Error != "" {
		t.Fatal("fixture did not exhaust the compact metadata budget")
	}

	handler := serverFor(service, coordinator).Handler
	client := clientForDirectory(state, coordinator)
	client.http.Transport = autostartProbe(func(req *http.Request) (*http.Response, error) {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response.Result(), nil
	})
	waited, err := client.WaitReply(t.Context(), requestID, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	read, err := client.ReadReply(t.Context(), requestID)
	if err != nil {
		t.Fatal(err)
	}
	want := WaitReplyResult{Status: "failed", Error: diagnostic}
	if waited != want || read != want {
		t.Fatalf("wait = %+v, read = %+v, want %+v", waited, read, want)
	}
}
