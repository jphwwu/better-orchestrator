package codex

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestProjectOnlyNeverOpensTheOrdinaryAppServer(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b := Backend{Binary: binary}
	for _, role := range []worker.Role{worker.ReadOnly, worker.Writing} {
		t.Run(string(role), func(t *testing.T) {
			dir := t.TempDir()
			d := worker.Descriptor{Role: role}
			d.ProjectOnly = true
			d.MCPServers = []string{}
			check := func(err error) {
				t.Helper()
				if err == nil || !strings.Contains(err.Error(), "project_only") || !strings.Contains(err.Error(), "read boundary") || !strings.Contains(err.Error(), "separate account") {
					t.Errorf("wrong refusal: %v", err)
				}
			}
			_, _, err := b.Open(t.Context(), t.Context(), d, dir, "sensitive history")
			check(err)
			req := worker.Request{Descriptor: d, Checkout: dir, Task: "never send this", Service: t.Context(), Cancel: t.Context(), ObservePrompt: func() { t.Fatal("unverified prompt") }}
			for range 2 {
				_, _, err := b.Run(nil, req)
				check(err)
			}
			if _, err := os.Stat(filepath.Join(dir, "start-environment")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("the ordinary App Server ran before the refusal")
			}
		})
	}
}

func TestProjectOnlyNeverReusesAnOrdinaryThread(t *testing.T) {
	d := worker.Descriptor{Role: worker.ReadOnly}
	session, err := openPolicyFixture(t, d, "never")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	d.ProjectOnly = true
	d.ResumeSessionID = "stored"
	req := worker.Request{Service: t.Context(), Cancel: t.Context(), Descriptor: d, Task: "never send this", ObservePrompt: func() { t.Fatal("unverified prompt") }}
	b := Backend{}
	if retained, reply, err := b.Run(session, req); retained != session || reply != "" || !errors.Is(err, ErrProjectOnly) {
		t.Fatalf("reuse refusal: %q, %v", reply, err)
	}
}
