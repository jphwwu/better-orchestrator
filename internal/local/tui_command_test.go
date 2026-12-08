package local

import (
	"os"
	"testing"
)

func TestTUICommandScopesToTheRepository(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct{ got, want string }{
		"session with repository": {SessionInfo{ID: "abc", Repository: "/src/api"}.TUICommand(), executable + " tui --session abc --repo /src/api"},
		"session without":         {SessionInfo{ID: "abc"}.TUICommand(), executable + " tui --session abc"},
		"shared":                  {SessionInfo{ID: SharedSessionID, Shared: true, Repository: "/src/api"}.TUICommand(), executable + " tui --repo /src/api"},
		"quoted path":             {TUICommand("", "/src/my repo's"), executable + ` tui --repo '/src/my repo'\''s'`},
	}
	for name, c := range cases {
		if c.got != c.want {
			t.Errorf("%s: %q, want %q", name, c.got, c.want)
		}
	}
}
