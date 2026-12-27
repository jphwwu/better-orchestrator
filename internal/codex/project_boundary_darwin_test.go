//go:build darwin && cgo

package codex

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type projectFixture struct {
	root, checkout, input, private string
}

func projectFiles(t *testing.T) projectFixture {
	t.Helper()
	root, err := sandbox.CanonicalPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := projectFixture{root, root + "/checkout", root + "/input", root + "/private"}
	for _, dir := range []string{"checkout/.codex", "input", "private", "home/.codex", "foreign", "main/.git"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for path, body := range map[string]string{
		"checkout/source": "allowed", "input/extra": "input",
		"home/hidden": "foreign-home", "foreign/other": "foreign-worktree",
		"home/.codex/AGENTS.md": "foreign-instructions", "home/.codex/config.toml": "foreign-mcp",
		"checkout/.codex/config.toml": "foreign-project-mcp", "main/.git/hidden": "foreign-git",
	} {
		if err := os.WriteFile(filepath.Join(root, path), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(root+"/home/hidden", f.checkout+"/link"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", root+"/home")
	t.Setenv("CODEX_HOME", root+"/home/.codex")
	t.Setenv("HTTPS_PROXY", "foreign-proxy")
	return f
}

func TestProjectBoundaryCommands(t *testing.T) {
	f := projectFiles(t)
	for _, role := range []worker.Role{worker.ReadOnly, worker.Writing} {
		t.Run(string(role), func(t *testing.T) {
			cmd, err := projectCommand(t.Context(), role, f.checkout, []string{f.input}, f.private, "/bin/bash", "--noprofile", "--norc", "-c", `
set -eu
/bin/cat source ../input/extra
for path in ../foreign/other ../main/.git/hidden ../home/hidden ../home/.codex/AGENTS.md ../home/.codex/config.toml .codex/config.toml link; do
 if /bin/cat "$path" 2>/dev/null; then exit 1; fi
done
printf '%s' "${HTTPS_PROXY:-}"
if (echo changed > ../input/extra) 2>/dev/null; then exit 2; fi
if (echo changed > product) 2>/dev/null; then printf writer; else printf reader; fi`)
			if err != nil {
				t.Fatal(err)
			}
			want := "allowedinputreader"
			if role == worker.Writing {
				want = "allowedinputwriter"
			}
			out, err := cmd.CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != want {
				t.Fatalf("project command: %s (%v)", out, err)
			}
		})
	}
}

func TestProjectBoundaryRefusesAliases(t *testing.T) {
	f := projectFiles(t)
	if err := os.Link(f.root+"/home/hidden", f.checkout+"/alias"); err != nil {
		t.Fatal(err)
	}
	if _, err := projectCommand(t.Context(), worker.Writing, f.checkout, nil, f.private, "/bin/cat", "alias"); err == nil || !strings.Contains(err.Error(), "hard link") {
		t.Fatalf("unverified alias accepted: %v", err)
	}
}

// The same live process must still satisfy the boundary when the next
// message would go out. Probe a deliberately widened child as a control.
func TestProjectBoundaryChecksLiveProcess(t *testing.T) {
	for _, change := range []string{"wider", "replaced", "linked"} {
		t.Run(change, func(t *testing.T) {
			f := projectFiles(t)
			p, err := projectCommand(t.Context(), worker.ReadOnly, f.checkout, []string{f.input}, f.private, "/bin/bash", "--noprofile", "--norc", "-c", "echo ready; read -r task")
			if err != nil {
				t.Fatal(err)
			}
			if change == "wider" {
				p.Args[2] += fmt.Sprintf("(allow file-read* (subpath %q))\n", f.root)
			}
			in, err := p.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			out, err := p.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err = p.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { in.Close(); _ = p.Wait() }()
			if ready, err := bufio.NewReader(out).ReadString('\n'); err != nil || ready != "ready\n" {
				t.Fatalf("probe did not start: %q, %v", ready, err)
			}
			if change != "wider" {
				if err := p.verify(); err != nil {
					t.Fatal(err)
				}
				if change == "replaced" {
					if err := os.Rename(f.input, f.input+".old"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(f.input, 0700); err != nil {
						t.Fatal(err)
					}
				} else if err := os.Link(f.root+"/home/hidden", f.input+"/alias"); err != nil {
					t.Fatal(err)
				}
			}
			if err := p.verify(); err == nil {
				t.Fatal("unverified process could receive a prompt")
			}
		})
	}
}

// The package's existing TestMain serves the cross-platform App Server.
// Only Darwin test binaries can also be the process-environment probe.
func init() { sandboxtest.RunHelper() }

func TestProjectBoundaryOtherProcessEnvironment(t *testing.T) {
	f := projectFiles(t)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err = sandbox.CanonicalPath(binary)
	if err != nil {
		t.Fatal(err)
	}
	// StartSecretHolder first proves this synthetic value can be read by
	// the parent, so a hidden or already-dead process cannot pass the test.
	const secret = "foreign-process-environment"
	pid := sandboxtest.StartSecretHolder(t, secret)
	for _, role := range []worker.Role{worker.ReadOnly, worker.Writing} {
		probe, err := projectCommand(t.Context(), role, f.checkout, nil, f.private, binary)
		if err != nil {
			t.Fatal(err)
		}
		probe.Env = append(probe.Env, sandboxtest.ProbeEnvironment(pid)...)
		out, err := probe.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "procargs: operation not permitted") || strings.Contains(string(out), secret) {
			t.Fatalf("%s environment probe: %s (%v)", role, out, err)
		}
	}
}
