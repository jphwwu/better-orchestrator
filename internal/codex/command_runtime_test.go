package codex

import "testing"

func TestInstalledCommandHost(t *testing.T) {
	for _, test := range []struct {
		name, server, want string
	}{
		{"ChatGPT bundle", "/Applications/ChatGPT.app/Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS/codex", "/Applications/ChatGPT.app/Contents/Resources/codex-cli/bin/codex-code-mode-host"},
		{"standalone binaries", "/opt/codex/bin/codex", "/opt/codex/bin/codex-code-mode-host"},
		{"unknown server executable", "/bin/sh", ""},
		{"unavailable executable path", "", ""},
		{"relative executable path", "codex", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := installedCommandHost(test.server); got != test.want {
				t.Errorf("installedCommandHost(%q) = %q, want %q", test.server, got, test.want)
			}
		})
	}
}
