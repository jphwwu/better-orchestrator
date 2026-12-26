package opencode

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/redact"
)

// The limit that credential_sources reports: an inline configuration reaches
// the filter with the environment the service passes, a store that OpenCode
// reads itself does not.
func TestLaunchFilterKnowsInlineConfigurationAndNotADirectlyReadStore(t *testing.T) {
	const inline, stored = "synthetic-inline-4471", "synthetic-stored-9902"
	data := t.TempDir()
	if err := os.MkdirAll(filepath.Join(data, "opencode"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "opencode", "auth.json"), []byte(`{"openai":{"type":"api","key":"`+stored+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	filter := redact.New(redact.Environment([]string{
		"XDG_DATA_HOME=" + data,
		`OPENCODE_CONFIG_CONTENT={"providers":{"openai":{"options":{"apiKey":"` + inline + `"}}}}`,
	}))

	if got, want := filter.Text("control "+inline+" "+stored), "control [redacted] "+stored; got != want {
		t.Fatal("the launch filter does not end at the values the service passes")
	}
}
