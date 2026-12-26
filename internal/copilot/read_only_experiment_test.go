package copilot

import (
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// The fake records the experimental flag and still sends a shell permission
// request. This checks BO's side of the handshake and permission decision
// even if a future CLI ignores the filter. It cannot measure advertised tool
// schemas, provider tokens or AI credits.
func TestReadOnlyACPToolFilterExperimentKeepsThePermissionCheck(t *testing.T) {
	const release = "1.0.129"
	for _, variant := range []struct {
		name string
		args []string
	}{
		{name: "default", args: slices.Clone(Arguments)},
		{name: "filtered", args: append(slices.Clone(Arguments), "--available-tools", "view", "grep", "glob")},
	} {
		t.Run(variant.name, func(t *testing.T) {
			f := newFixture(t)
			copilottest.Set(t, copilottest.VersionVariable, release)
			copilottest.Set(t, copilottest.AgentVersionVariable, release)

			d := f.descriptor("claude-sonnet-5.5")
			d.Effort = "high"
			d.NoQuestions = variant.name == "filtered"
			session, info, err := f.open(d, "")
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			if info.VerifiedModel != d.Model || info.EffectiveEffort != d.Effort {
				t.Fatalf("verified model and effort = %s/%s, want %s/%s", info.VerifiedModel, info.EffectiveEffort, d.Model, d.Effort)
			}
			starts := f.starts()
			if len(starts) != 1 || !slices.Equal(starts[0].Args, variant.args) {
				t.Fatalf("starts = %+v, want one with arguments %v", starts, variant.args)
			}
			policy := startPolicy(t, starts[0])
			checkout := canonical(t, f.checkout)
			if !policy.readable(checkout) || policy.writable(checkout) {
				t.Fatalf("the sandbox must open %q for reading only", checkout)
			}

			var seen observed
			_, reply, err := Backend{}.Run(session, seen.request(f, d, copilottest.RunTestsTask, t.Context()))
			if err != nil || !strings.Contains(reply, "refused the command `go test ./...`") {
				t.Fatalf("request = %q, %v, want the shell refusal", reply, err)
			}
			prompts := f.prompts()
			if len(prompts) != 1 {
				t.Fatalf("task prompts = %q, want one", prompts)
			}
			charter, ok := strings.CutSuffix(prompts[0], "\n\nNew request:\n"+copilottest.RunTestsTask)
			if !ok || !strings.Contains(charter, readOnlyRule) {
				t.Fatalf("task prompts = %q, want one with the original task", prompts)
			}
			t.Logf("ACP text bytes including separators: %d total, %d charter, %d task", len(prompts[0]), len(charter), len(copilottest.RunTestsTask))
		})
	}
}

func TestFileToolsOnlyKeepsInteractiveAndImportedTools(t *testing.T) {
	reader := openOptions{role: worker.ReadOnly, noQuestions: true}
	if !reader.fileToolsOnly("1.0.129") || reader.fileToolsOnly(Pin) {
		t.Fatal("only the measured release supports the file-only profile")
	}
	for _, change := range []func(*openOptions){
		func(o *openOptions) { o.role = worker.Writing },
		func(o *openOptions) { o.noQuestions = false },
		func(o *openOptions) { o.configuration.Skills = []string{"fixture"} },
		func(o *openOptions) { o.configuration.MCPServers = []string{"fixture"} },
		func(o *openOptions) { o.configuration.CopilotConfig = "user" },
	} {
		o := reader
		change(&o)
		if o.fileToolsOnly("1.0.129") {
			t.Fatal("suppressed a requested capability")
		}
	}
}
