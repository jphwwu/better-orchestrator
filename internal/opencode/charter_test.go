package opencode

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReadOnlyAgentUsesTheSharedCharter(t *testing.T) {
	const repository = "/source"
	config := applyWorkerConfig(WorkerPolicy{Checkout: repository}, map[string]json.RawMessage{})

	var agent string
	if err := json.Unmarshal(config["default_agent"], &agent); err != nil {
		t.Fatal(err)
	}

	var agents map[string]struct {
		System string `json:"system"`
	}
	if err := json.Unmarshal(config["agents"], &agents); err != nil {
		t.Fatal(err)
	}

	system := agents[agent].System
	if !strings.Contains(system, "You are a read-only Better Orchestrator worker.") || !strings.Contains(system, "Repository: "+repository) {
		t.Fatalf("default agent system text lacks the read-only worker charter:\n%s", system)
	}
}

func TestWritingAgentUsesTheSharedCharterWithItsBranch(t *testing.T) {
	const branch = "better-orchestrator/worker_x"
	config := applyWorkerConfig(WorkerPolicy{Checkout: "/w", SourceCheckout: "/s", Branch: branch}, map[string]json.RawMessage{})

	var agents map[string]struct {
		System string `json:"system"`
	}
	if err := json.Unmarshal(config["agents"], &agents); err != nil {
		t.Fatal(err)
	}

	system := agents[writingAgent].System
	if !strings.Contains(system, branch) || !strings.Contains(system, "Never create, rename or switch to another branch") {
		t.Fatalf("writing agent prompt lacks the branch rule:\n%s", system)
	}
}
