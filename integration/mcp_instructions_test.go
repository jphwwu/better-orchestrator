package integration

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestMCPSendsTheSameInstructionsPrivatelyAndShared(t *testing.T) {
	text, err := os.ReadFile("../internal/mcptools/instructions.md")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.TrimSpace(string(text))
	h := newHarness(t, http.NotFoundHandler())

	for name, args := range map[string][]string{"private": nil, "shared": {"--shared"}} {
		t.Run(name, func(t *testing.T) {
			session := connectSession(h, name, args...)

			if got := session.InitializeResult().Instructions; got != want {
				t.Errorf("instructions = %q, want the embedded text", got)
			}
		})
	}
}
