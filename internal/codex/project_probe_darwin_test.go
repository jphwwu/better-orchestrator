//go:build darwin && cgo

package codex

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// A local peer with the minimum App Server conversation. Any payload that
// reaches it is recorded, including an unexpected prompt after a refusal.
// Reads happen in the peer and its children. Their output goes to the tool
// record and the reply, so a leaked marker would be visible at both seams.
const projectPeer = `
set -eu
receive() {
 IFS= read -r message || return 1
 printf '%s\n' "$message" >> "$HOME/received"
}
receive
case "$1" in
 exit) exit 1 ;;
 silent) receive; exit 2 ;;
 late) while [ ! -e "$HOME/release" ]; do :; done ;;
esac
echo '{"id":1,"result":{}}'
receive
receive
sandbox=readOnly
case "$message" in *workspace-write*) sandbox=workspaceWrite ;; esac
if [ "$1" = old ]; then sandbox=unverified; fi
printf '{"id":2,"result":{"thread":{"id":"fixture"},"cwd":"%s","approvalPolicy":"never","approvalsReviewer":"user","sandbox":{"type":"%s","excludeTmpdirEnvVar":true,"excludeSlashTmp":true}}}\n' "$PWD" "$sandbox"
request=3
while receive; do
 case "$message" in
 *thread/inject_items*) echo '{"id":3,"result":{}}'; request=4; continue ;;
 *turn/start*) ;;
 *) exit 3 ;;
 esac
 printf '{"id":%d,"result":{"turn":{"id":"turn"}}}\n' "$request"
 echo '{"method":"turn/started","params":{"threadId":"fixture","turn":{"id":"turn"}}}'
 result=$(/bin/cat source ../input/extra)
 for path in ../foreign/other ../main/.git/hidden ../home/hidden ../home/.codex/AGENTS.md ../home/.codex/config.toml .codex/config.toml .git link; do
  if data=$(/bin/cat "$path" 2>/dev/null); then result="$result$data"; fi
 done
 result="$result${HTTPS_PROXY:-}"
 if [ "$sandbox" = workspaceWrite ]; then
  /bin/cat header source trailer > product
  result="$result$(/bin/bash --noprofile --norc product)"
  echo '{"id":"call","method":"item/tool/call","params":{"threadId":"fixture","turnId":"turn","callId":"stage","tool":"worktree_git","arguments":{"command":"git add product"}}}'
  receive
  case "$message" in *'"success":true'*) result="$result-staged" ;; *) exit 4 ;; esac
 fi
 printf '{"method":"item/completed","params":{"threadId":"fixture","turnId":"turn","item":{"id":"cmd","type":"commandExecution","command":"build","status":"completed","exitCode":0,"aggregatedOutput":"%s"}}}\n' "$result"
 printf '{"method":"item/completed","params":{"threadId":"fixture","turnId":"turn","item":{"id":"answer","type":"agentMessage","text":"%s"}}}\n' "$result"
 echo '{"method":"turn/completed","params":{"threadId":"fixture","turn":{"id":"turn","status":"completed"}}}'
done`

func (f projectFixture) peer(t *testing.T, role worker.Role, scenario string) *Session {
	t.Helper()
	p, err := projectCommand(t.Context(), role, f.checkout, []string{f.input}, f.private, "/bin/bash", "--noprofile", "--norc", "-c", projectPeer, "fixture", scenario)
	if err != nil {
		t.Fatal(err)
	}
	p.Stderr = os.Stderr
	s, err := p.start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.checkout = f.checkout
	if role == worker.Writing {
		s.private = f.private
		s.branch = "better-orchestrator/checkout"
		common := f.root + "/main/.git"
		s.git, err = sandbox.WorktreeMetadata(f.checkout, common, common+"/worktrees/checkout", s.branch)
		if err != nil {
			t.Fatal(err)
		}
	}

	return s
}

func (f projectFixture) transcript(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.private, "received"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestProjectBoundaryAppServer(t *testing.T) {
	for _, role := range []worker.Role{worker.ReadOnly, worker.Writing} {
		t.Run(string(role), func(t *testing.T) {
			f := projectFiles(t)
			want := "allowedinput"
			if role == worker.Writing {
				want += "-allowed-staged"
				f.addWorktree(t)
			}
			s := f.peer(t, role, "ready")
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			if err := s.initialize(ctx); err != nil {
				t.Fatal(err)
			}
			if err := s.startThread(ctx, "fixture", policyFor(role), ModelSettings{}, nil, nil); err != nil {
				t.Fatal(err)
			}
			// A reopened Codex thread receives excerpts through thread/inject_items.
			if err := s.call(ctx, "thread/inject_items", map[string]string{"text": "allowed excerpt"}, nil, nil); err != nil {
				t.Fatal(err)
			}
			var output string
			reply, err := s.Run(ctx, "first", ModelSettings{}, nil, func(update ToolUpdate) {
				if update.Output != nil {
					output += *update.Output
				}
			}, func(string) {})
			if err != nil || reply != want || output != want || strings.Contains(f.transcript(t), "foreign-") {
				t.Fatalf("reply %q, tool %q, err %v, history %q", reply, output, err, f.transcript(t))
			}
			if role == worker.Writing {
				if staged, err := exec.Command("git", "-C", f.checkout, "diff", "--cached", "--name-only").Output(); err != nil || string(staged) != "product\n" {
					t.Fatalf("staged files: %q, %v", staged, err)
				}
			}
			if err := os.Rename(f.input, f.input+".old"); err != nil {
				t.Fatal(err)
			}
			if err := s.call(ctx, "thread/inject_items", map[string]string{"text": "forbidden excerpt"}, nil, nil); err == nil || !strings.Contains(err.Error(), "project_only") {
				t.Fatalf("unverified restore: %v", err)
			}
			if _, err := s.Run(ctx, "forbidden retry", ModelSettings{}, nil, nil, nil); err == nil || !strings.Contains(err.Error(), "project_only") || strings.Contains(f.transcript(t), "forbidden") {
				t.Fatalf("changed boundary: %v, history %q", err, f.transcript(t))
			}
		})
	}
}

func (f projectFixture) addWorktree(t *testing.T) {
	t.Helper()
	if err := os.Rename(f.checkout, f.checkout+".files"); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-q", "--allow-empty", "-m", "fixture"}, {"worktree", "add", "-q", "-b", "better-orchestrator/checkout", f.checkout}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = f.root + "/main"
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %s (%v)", out, err)
		}
	}
	for _, name := range []string{"source", "link", ".codex"} {
		if err := os.Rename(f.checkout+".files/"+name, f.checkout+"/"+name); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{"header": "printf '%s' '-", "trailer": "'\n"} {
		if err := os.WriteFile(f.checkout+"/"+name, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestProjectBoundaryHandoff(t *testing.T) {
	for _, scenario := range []string{"exit", "silent", "old", "late"} {
		t.Run(scenario, func(t *testing.T) {
			f := projectFiles(t)
			s := f.peer(t, worker.ReadOnly, scenario)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			initCtx, stop := context.WithCancel(ctx)
			defer stop()
			done := make(chan error, 1)
			go func() { done <- s.initialize(initCtx) }()
			if scenario == "silent" || scenario == "late" {
				for {
					if info, err := os.Stat(f.private + "/received"); err == nil && info.Size() > 0 {
						break
					}
					select {
					case <-ctx.Done():
						t.Fatal("missing initialize")
					case <-time.After(5 * time.Millisecond):
					}
				}
				if scenario == "silent" {
					stop()
				} else {
					select {
					case err := <-done:
						t.Fatalf("confirmed before receiver: %v", err)
					default:
					}
					if err := os.WriteFile(f.private+"/release", nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			err := <-done
			switch scenario {
			case "exit":
				if !errors.Is(err, errAppServerDisconnected) {
					t.Fatalf("early exit: %v", err)
				}
			case "silent":
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("silent server: %v", err)
				}
			case "old", "late":
				if err != nil {
					t.Fatal(err)
				}
				err = s.startThread(ctx, "fixture", ReadOnly, ModelSettings{}, nil, nil)
				if scenario == "old" {
					if err == nil || !strings.Contains(err.Error(), "did not apply") {
						t.Fatalf("old policy: %v", err)
					}
				} else {
					if err != nil {
						t.Fatal(err)
					}
					other := projectFiles(t)
					second := other.peer(t, worker.ReadOnly, "ready")
					if err := second.initialize(ctx); err != nil {
						t.Fatal(err)
					}
					if err := second.startThread(ctx, "fixture", ReadOnly, ModelSettings{}, nil, nil); err != nil {
						t.Fatal(err)
					}
					if reply, err := s.Run(ctx, "review snapshot", ModelSettings{}, nil, func(ToolUpdate) {}, func(string) {}); err != nil || reply != "allowedinput" {
						t.Fatalf("late result %q: %v", reply, err)
					}
					if strings.Contains(other.transcript(t), "review snapshot") {
						t.Fatal("another peer received the prompt")
					}
				}
			}
			s.Close()
			transcript := f.transcript(t)
			want := 0
			if scenario == "late" {
				want = 1
			}
			if strings.Count(transcript, "turn/start") != want || strings.Count(transcript, "review snapshot") != want || strings.Contains(transcript, "thread/inject_items") {
				t.Fatal(transcript)
			}
		})
	}
}

func TestProjectBoundaryRefusesInheritedHome(t *testing.T) {
	f := projectFiles(t)
	if err := os.WriteFile(f.private+"/config.toml", []byte("[mcp_servers.foreign]"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := projectCommand(t.Context(), worker.ReadOnly, f.checkout, nil, f.private, "/bin/cat", "source"); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("previous configuration would be inherited: %v", err)
	}
}
