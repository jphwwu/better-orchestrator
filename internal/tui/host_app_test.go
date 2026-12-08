package tui

import "testing"

func TestDetectHostApp(t *testing.T) {
	bundles := map[string]appBundle{
		"/Applications/Claude.app":                                   {ID: "com.anthropic.claudefordesktop"},
		"/System/Applications/Utilities/Terminal.app":                {ID: "com.apple.Terminal"},
		"/Applications/iTerm.app":                                    {ID: "com.googlecode.iterm2"},
		"/Users/me/Library/Application Support/Claude/cc/claude.app": {ID: "com.anthropic.claude-code", Background: true},
	}

	tests := []struct {
		name      string
		ancestors []string
		env       map[string]string
		want      string
	}{
		{
			name:      "Claude desktop terminal",
			ancestors: []string{"-zsh", "/Applications/Claude.app/Contents/MacOS/Claude", "/sbin/launchd"},
			env:       map[string]string{"__CFBundleIdentifier": "com.anthropic.claudefordesktop"},
			want:      "com.anthropic.claudefordesktop",
		},
		{
			name:      "helper process inside the Claude app",
			ancestors: []string{"/bin/zsh", "/Applications/Claude.app/Contents/Frameworks/Claude Helper.app/Contents/MacOS/Claude Helper", "/sbin/launchd"},
			want:      "com.anthropic.claudefordesktop",
		},
		{
			name:      "Terminal.app",
			ancestors: []string{"-zsh", "/usr/bin/login", "/System/Applications/Utilities/Terminal.app/Contents/MacOS/Terminal", "/sbin/launchd"},
			env:       map[string]string{"TERM_PROGRAM": "Apple_Terminal"},
			want:      "com.apple.Terminal",
		},
		{
			name:      "iTerm2",
			ancestors: []string{"-zsh", "/Applications/iTerm.app/Contents/MacOS/iTermServer-3.5.9", "/sbin/launchd"},
			env:       map[string]string{"TERM_PROGRAM": "iTerm.app"},
			want:      "com.googlecode.iterm2",
		},
		{
			name: "a background app in the chain is skipped",
			ancestors: []string{
				"/bin/zsh",
				"/Users/me/Library/Application Support/Claude/cc/claude.app/Contents/MacOS/claude",
				"/Applications/Claude.app/Contents/MacOS/Claude",
			},
			want: "com.anthropic.claudefordesktop",
		},
		{
			name:      "tmux detached from the terminal falls back to the launching app",
			ancestors: []string{"tmux: server", "/sbin/launchd"},
			env:       map[string]string{"__CFBundleIdentifier": "com.googlecode.iterm2", "TERM_PROGRAM": "tmux"},
			want:      "com.googlecode.iterm2",
		},
		{
			name:      "a known TERM_PROGRAM names the terminal when nothing else does",
			ancestors: []string{"/usr/sbin/sshd"},
			env:       map[string]string{"TERM_PROGRAM": "ghostty"},
			want:      "com.mitchellh.ghostty",
		},
		{
			name:      "the process chain wins over a stale environment",
			ancestors: []string{"-zsh", "/System/Applications/Utilities/Terminal.app/Contents/MacOS/Terminal"},
			env:       map[string]string{"__CFBundleIdentifier": "com.googlecode.iterm2"},
			want:      "com.apple.Terminal",
		},
		{
			name:      "unknown host",
			ancestors: []string{"-zsh", "/usr/sbin/sshd", "/sbin/launchd"},
			env:       map[string]string{"TERM_PROGRAM": "SomethingNew"},
			want:      "",
		},
		{
			name:      "an app without a readable bundle is skipped",
			ancestors: []string{"-zsh", "/Applications/Gone.app/Contents/MacOS/Gone"},
			want:      "",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := detectHostApp(hostAppSources{
				getenv:    func(key string) string { return test.env[key] },
				ancestors: func() []string { return test.ancestors },
				bundle: func(path string) (appBundle, bool) {
					info, ok := bundles[path]
					return info, ok
				},
			})
			if got != test.want {
				t.Fatalf("detectHostApp = %q, want %q", got, test.want)
			}
		})
	}
}

func TestOutermostAppBundle(t *testing.T) {
	for path, want := range map[string]string{
		"/Applications/Claude.app/Contents/Frameworks/Claude Helper.app/Contents/MacOS/Claude Helper": "/Applications/Claude.app",
		"/Applications/iTerm.app/Contents/MacOS/iTerm2":                                               "/Applications/iTerm.app",
		"/bin/zsh":                       "",
		"/opt/tools/not.apple/bin/tool":  "",
		"/Applications/Claude.app":       "",
		"/Applications/Claude.app/other": "/Applications/Claude.app",
	} {
		if got := outermostAppBundle(path); got != want {
			t.Errorf("outermostAppBundle(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestParseProcessTable(t *testing.T) {
	table := "    1     0 /sbin/launchd\n  683     1 /Applications/Claude.app/Contents/MacOS/Claude\n99945   683 /Applications/Claude.app/Contents/Helpers/disclaimer\n  500   683 -zsh\n"
	chain := ancestorPaths(parseProcessTable(table), 500)
	want := []string{"/Applications/Claude.app/Contents/MacOS/Claude", "/sbin/launchd"}
	if len(chain) != len(want) || chain[0] != want[0] || chain[1] != want[1] {
		t.Fatalf("ancestors of 500 = %q, want %q", chain, want)
	}

	cycle := parseProcessTable("2 3 /a\n3 2 /b\n")
	if chain := ancestorPaths(cycle, 2); len(chain) > 3 {
		t.Fatalf("a cyclic table gave %q, want the walk to stop", chain)
	}
}
