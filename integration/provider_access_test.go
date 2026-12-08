package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestOpenCodeStatusDistinguishesChatGPTAndAPIForTheSameModel(t *testing.T) {
	profile := t.TempDir()
	authList := filepath.Join(profile, "auth-list.json")
	config := filepath.Join(profile, "config-sources.json")
	t.Setenv("BO_TEST_OPENCODE_AUTH_LIST", authList)
	t.Setenv("BO_TEST_OPENCODE_CONFIG_SOURCES", config)
	h := newOpenCodeFixture(t)

	for _, test := range []struct {
		name, connections, config, want string
	}{
		{"plan", `[{"type":"credential","method":"oauth","id":"credential_fixture_plan","label":"never-show-account-label"}]`, `[]`, "chatgpt_plan"},
		{"api", `[{"type":"env","name":"OPENAI_API_KEY"}]`, `[]`, "api"},
		{"ambiguous", `[{"type":"credential","method":"key","id":"credential_fixture_api"},{"type":"credential","method":"oauth","id":"credential_fixture_plan"}]`, `[]`, "unknown"},
		{"no account", `[]`, `[]`, "unknown"},
		{"provider override", `[{"type":"env","name":"OPENAI_API_KEY"}]`, `[{"type":"document","info":{"providers":{"openai":{"integrationId":"third-party"}}}}]`, "unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			writeOpenCodeFixtureFile(t, authList, `[{"id":"openai","connections":`+test.connections+`}]`)
			writeOpenCodeFixtureFile(t, config, test.config)
			receipt := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--model", "openai/reviewer", "--task", "Review.")
			if result := cliJSON[testRequest](h, "wait", receipt.RequestID); result.Status != "completed" {
				t.Fatalf("worker result = %+v", result)
			}

			status := cliJSON[providerAccessStatus](h, "status", receipt.RequestID)
			if status.Provider != "openai" || status.EffectiveModel != "reviewer" || status.BillingMode != test.want {
				t.Fatalf("status = %+v, want openai/reviewer with %s billing", status, test.want)
			}

			output, err := h.command("status", receipt.RequestID).CombinedOutput()
			if err != nil || strings.Contains(string(output), "never-show-account-label") || strings.Contains(string(output), "credential_fixture") {
				t.Fatalf("status did not safely report access: %v, %s", err, output)
			}
		})
	}
}

type providerAccessStatus struct {
	Provider       string `json:"provider"`
	EffectiveModel string `json:"effective_model"`
	BillingMode    string `json:"billing_mode"`
	Quota          struct {
		Status  string
		Windows []struct {
			Remaining float64   `json:"remaining_percent"`
			ResetsAt  time.Time `json:"resets_at"`
		}
	} `json:"account_quota"`
}

func serveOpenCodeMetadataFixture(operation string) error {
	var path string
	switch operation {
	case "models":
		// opencode models prints one provider/model per line.
		models := os.Getenv("BO_TEST_OPENCODE_MODELS")
		if models == "" {
			models = fixtureOpenCodeModels
		}
		_, err := os.Stdout.WriteString(models)
		return err
	case "auth":
		path = os.Getenv("BO_TEST_OPENCODE_AUTH_LIST")
	case "debug":
		path = os.Getenv("BO_TEST_OPENCODE_CONFIG_SOURCES")
	}
	if path == "" {
		_, err := os.Stdout.WriteString("[]")
		return err
	}

	payload, err := os.ReadFile(path)
	if err != nil {
		return err
	}

	_, err = os.Stdout.Write(payload)
	return err
}

func TestOpenCodeQuotaFollowsTheSelectedAccount(t *testing.T) {
	authList := filepath.Join(t.TempDir(), "auth-list.json")
	t.Setenv("BO_TEST_OPENCODE_AUTH_LIST", authList)
	h := newOpenCodeFixture(t)
	now := time.Now().UTC().Truncate(time.Second)

	format := func(value time.Time) string { return value.Format(time.RFC3339) }

	report := fmt.Sprintf(`[
		{"provider":"openai","credential_id":"account-a","billing_mode":"chatgpt_plan","reported_at":%q,"windows":[{"duration_minutes":300,"remaining_percent":61,"resets_at":%q}]},
		{"provider":"openai","credential_id":"account-b","billing_mode":"api","reported_at":%q,"windows":[{"duration_minutes":60,"remaining_percent":27,"resets_at":%q}]},
		{"provider":"elsewhere","credential_id":"account-c","billing_mode":"api","reported_at":%q,"windows":[{"duration_minutes":60,"remaining_percent":19,"resets_at":%q}]},
		{"provider":"openai","credential_id":"account-c","billing_mode":"chatgpt_plan","reported_at":%q,"windows":[{"duration_minutes":300,"remaining_percent":93,"resets_at":%q}]}
	]`, format(now), format(now.Add(time.Hour)), format(now.Add(-time.Hour)), format(now.Add(time.Hour)), format(now), format(now.Add(time.Hour)), format(now), format(now.Add(time.Hour)))
	reportPath := filepath.Join(h.stateDir, "opencode-quota.json")
	writeOpenCodeFixtureFile(t, reportPath, report)

	start := func(account, method string) testReceipt {
		writeOpenCodeFixtureFile(t, authList, fmt.Sprintf(`[{"id":"openai","connections":[{"type":"credential","id":%q,"method":%q}]}]`, account, method))
		receipt := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--model", "openai/reviewer", "--task", "Review.")
		if result := cliJSON[testRequest](h, "wait", receipt.RequestID); result.Status != "completed" {
			t.Fatalf("worker result = %+v", result)
		}
		return receipt
	}

	plan := start("account-a", "oauth")
	api := start("account-b", "key")
	unmatched := start("account-c", "key")
	writeOpenCodeFixtureFile(t, reportPath, strings.Replace(report, `"remaining_percent":61`, `"remaining_percent":42`, 1))

	workers := cliJSON[core.WorkerList](h, "list").Workers
	for _, worker := range workers {
		if worker.ID == plan.WorkerID && (worker.AccountQuota == nil || len(worker.AccountQuota.Windows) != 1 ||
			worker.AccountQuota.Windows[0].Remaining != 42) {
			t.Fatalf("idle worker list quota did not refresh: %+v", worker.AccountQuota)
		}
	}

	status := cliJSON[providerAccessStatus](h, "status", plan.RequestID)
	if status.Quota.Status != "available" || len(status.Quota.Windows) != 1 || status.Quota.Windows[0].Remaining != 42 {
		t.Fatalf("idle worker status quota did not refresh: %+v", status.Quota)
	}

	writeOpenCodeFixtureFile(t, reportPath, "{damaged report")
	failedSource := start("account-d", "key")

	for _, test := range []struct {
		worker    testReceipt
		status    string
		remaining float64
	}{
		{plan, "stale", 42},
		{api, "stale", 27},
		{unmatched, "unavailable", 0},
		{failedSource, "unavailable", 0},
	} {
		status := cliJSON[providerAccessStatus](h, "status", test.worker.RequestID)
		if status.Quota.Status != test.status {
			t.Fatalf("quota status = %+v, want %s", status.Quota, test.status)
		}
		if test.status == "unavailable" {
			if len(status.Quota.Windows) != 0 {
				t.Fatalf("unmatched quota contains windows: %+v", status.Quota)
			}
			continue
		}

		if len(status.Quota.Windows) != 1 || status.Quota.Windows[0].Remaining != test.remaining ||
			!status.Quota.Windows[0].ResetsAt.Equal(now.Add(time.Hour)) {
			t.Fatalf("account quota = %+v, want %g%% left and actual reset time", status.Quota, test.remaining)
		}
	}
}
