package integration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPlanLimitsReadOnTheFirstWorkerConnection(t *testing.T) {
	calls := filepath.Join(t.TempDir(), "limit-calls")
	t.Setenv("BETTER_ORCHESTRATOR_TEST_RATE_LIMITS", calls)
	h := newSessionFixture(t)
	for range 2 {
		receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", independent)
		if reply := cliJSON[testRequest](h, "wait", receipt.RequestID); reply.Status != "completed" {
			t.Fatalf("worker request = %+v", reply)
		}
	}

	terminal := openTerminal(h)
	ctx, cancel := context.WithTimeout(h.context, 12*time.Second)
	defer cancel()
	terminal.expect(ctx, t, "Codex plus")
	terminal.expect(ctx, t, "5h 30%")

	log, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(log), "\n"); count != 1 {
		t.Fatalf("plan-limit read calls = %d, want 1", count)
	}
}

const planLimitUpdateTask = "Refresh this account's plan limits."
const planLimitSingleWindowTask = "Keep the five-hour plan limit."
const planLimitClearTask = "Clear this account's plan limits."

func TestPlanLimitsShowLatestSnapshotAcrossSessions(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_TEST_RATE_LIMITS", filepath.Join(t.TempDir(), "limit-calls"))
	h := newSessionFixture(t)
	alpha := connectSession(h, "alpha", "--session", "plan-alpha")
	beta := connectSession(h, "beta", "--session", "plan-beta")
	alphaInfo := mcpJSON[sessionInfo](h, alpha, "session_info", struct{}{})

	first := mcpJSON[testReceipt](h, alpha, "start_worker", map[string]any{"repository": h.repo, "task": independent})
	if reply := mcpJSON[testRequest](h, alpha, "wait_for_reply", map[string]any{"request_id": first.RequestID}); reply.Status != "completed" {
		t.Fatalf("alpha request = %+v", reply)
	}

	terminal := openTerminalWith(h, 30, 50, "tui", "--session", alphaInfo.ID)
	terminal.expect(h.context, t, "5h 30%")

	second := mcpJSON[testReceipt](h, beta, "start_worker", map[string]any{"repository": h.repo, "task": planLimitUpdateTask})
	if reply := mcpJSON[testRequest](h, beta, "wait_for_reply", map[string]any{"request_id": second.RequestID}); reply.Status != "completed" {
		t.Fatalf("beta request = %+v", reply)
	}

	// Beta pushes the update after its turn has completed. Alpha is still the selected session.
	terminal.expect(h.context, t, "Codex plus")
	ctx, cancel := context.WithTimeout(h.context, 4*time.Second)
	defer cancel()
	terminal.expect(ctx, t, "5h 72%")
	terminal.expect(h.context, t, "7d 63%")

	single := mcpJSON[testReceipt](h, beta, "submit_request", map[string]any{"worker_id": second.WorkerID, "task": planLimitSingleWindowTask})
	if reply := mcpJSON[testRequest](h, beta, "wait_for_reply", map[string]any{"request_id": single.RequestID}); reply.Status != "completed" {
		t.Fatalf("single-window request = %+v", reply)
	}

	latest := openTerminalWith(h, 30, 50, "tui", "--session", alphaInfo.ID)
	latest.expect(h.context, t, "5h 74%")
	if strings.Contains(latest.contents(), "7d 63%") {
		t.Fatal("the latest account snapshot retained a window that Codex removed")
	}

	clear := mcpJSON[testReceipt](h, beta, "submit_request", map[string]any{"worker_id": second.WorkerID, "task": planLimitClearTask})
	if reply := mcpJSON[testRequest](h, beta, "wait_for_reply", map[string]any{"request_id": clear.RequestID}); reply.Status != "completed" {
		t.Fatalf("clear request = %+v", reply)
	}

	reopened := openTerminalWith(h, 30, 50, "tui", "--session", alphaInfo.ID)
	reopened.expect(h.context, t, "Independent session ready.")
	if strings.Contains(reopened.contents(), "Codex plus") {
		t.Fatal("the latest account snapshot cleared the limits, but another session still displays them")
	}
}

func TestPlanLimitsNeverBlockWorkers(t *testing.T) {
	for _, mode := range []string{"unsupported", "empty", "withheld"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("BETTER_ORCHESTRATOR_TEST_RATE_LIMITS", mode)
			h := newSessionFixture(t)
			receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", independent)
			if reply := cliJSON[testRequest](h, "wait", receipt.RequestID); reply.Status != "completed" {
				t.Fatalf("worker request = %+v", reply)
			}

			terminal := openTerminal(h)
			terminal.expect(h.context, t, "Independent session ready.")
			// Worker details also use "Codex · " before the model. Limit
			// windows are rendered in their own bar above the worker list.
			screen := terminal.contents()
			header, _, _ := strings.Cut(screen, "╭─ Workers")
			if strings.Contains(header, "Codex · ") || strings.Contains(screen, "↻") {
				t.Fatal("terminal displayed unavailable plan limits")
			}
		})
	}
}

func respondToPlanLimitRead(enc *json.Encoder, id json.RawMessage) error {
	type packet = map[string]any
	switch mode := os.Getenv("BETTER_ORCHESTRATOR_TEST_RATE_LIMITS"); mode {
	case "", "unsupported":
		return enc.Encode(packet{"id": id, "error": packet{"code": -32601, "message": "unsupported"}})
	case "empty":
		return enc.Encode(packet{"id": id, "result": packet{"rateLimits": packet{}}})
	case "withheld":
		return nil
	default:
		log, err := os.OpenFile(mode, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0600)
		if err != nil {
			return err
		}

		_, err = log.WriteString("read\n")
		if err := errors.Join(err, log.Close()); err != nil {
			return err
		}

		// Every read of an account shows more used: 30, 40, 50 percent.
		content, err := os.ReadFile(mode)
		if err != nil {
			return err
		}
		reads := strings.Count(string(content), "\n")

		return enc.Encode(packet{"id": id, "result": packet{"rateLimits": packet{
			"planType": "plus",
			"primary":  packet{"usedPercent": 20 + 10*reads, "windowDurationMins": 300, "resetsAt": time.Now().Add(2 * time.Hour).Unix()},
		}}})
	}
}

func publishPlanLimitFixture(enc *json.Encoder) error {
	type packet = map[string]any
	// An account update can follow more idle notifications than the reader can buffer.
	for range 32 {
		if err := enc.Encode(packet{"method": "thread/status/changed", "params": packet{"threadId": "thread"}}); err != nil {
			return err
		}
	}

	return enc.Encode(packet{"method": "account/rateLimits/updated", "params": packet{"rateLimits": packet{
		"limitId":   "codex",
		"primary":   packet{"usedPercent": 72},
		"secondary": packet{"usedPercent": 63, "windowDurationMins": 10080, "resetsAt": time.Now().Add(4 * 24 * time.Hour).Unix()},
	}}})
}

func publishSinglePlanLimitFixture(enc *json.Encoder) error {
	type packet = map[string]any
	return enc.Encode(packet{"method": "account/rateLimits/updated", "params": packet{"rateLimits": packet{
		"limitId": "codex", "primary": packet{"usedPercent": 74},
	}}})
}

func clearPlanLimitFixture(enc *json.Encoder) error {
	type packet = map[string]any
	return enc.Encode(packet{"method": "account/rateLimits/updated", "params": packet{"rateLimits": packet{
		"limitId": "codex", "primary": nil, "secondary": nil,
	}}})
}
