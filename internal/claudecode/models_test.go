package claudecode

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfiguredModelReadsTheModelOfTheUserSettings(t *testing.T) {
	for name, tt := range map[string]struct {
		settings *string
		want     string
		failure  bool
	}{
		"a model":         {settings: ptr(`{"model":"opus","env":{"X":"y"}}`), want: "opus"},
		"no model":        {settings: ptr(`{"env":{}}`)},
		"no file":         {},
		"broken settings": {settings: ptr(`{`), failure: true},
	} {
		t.Run(name, func(t *testing.T) {
			config := t.TempDir()
			t.Setenv("CLAUDE_CONFIG_DIR", config)
			if tt.settings != nil {
				if err := os.WriteFile(filepath.Join(config, "settings.json"), []byte(*tt.settings), 0600); err != nil {
					t.Fatal(err)
				}
			}

			got, err := ConfiguredModel()

			if got != tt.want || (err != nil) != tt.failure {
				t.Errorf("ConfiguredModel() = %q, %v", got, err)
			}
		})
	}
}

func ptr(text string) *string { return &text }
