package sandbox

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/processgroup"
)

func TestBrokerServiceCrash(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	locate := exec.CommandContext(t.Context(), "/usr/bin/xcrun", "--find", "git")
	locate.Env = []string{"PATH=/usr/bin:/bin", "xcrun_nocache=1"}
	located, err := locate.Output()
	if err != nil {
		t.Fatal(err)
	}
	gitPath := strings.TrimSpace(string(located))
	for _, scenario := range []string{"before commit", "after commit", "another writer's lock", "unverifiable index", "after WIP publication"} {
		t.Run(scenario, func(t *testing.T) {
			tree := newTestWorktree(t)
			before := runGit(t, tree.checkout, "rev-parse", "HEAD")
			writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "change after initial commit\n")
			service := exec.Command(os.Args[0], "-test.run=^TestBrokerCrashService$")
			service.Env = append(os.Environ(), "BROKER_CRASH_CHECKOUT="+tree.checkout,
				"BROKER_CRASH_COMMON="+tree.metadata.CommonDir, "BROKER_CRASH_PRIVATE="+tree.private,
				"BROKER_CRASH_GIT="+gitPath, "BROKER_CRASH_SCENARIO="+scenario)
			service.Stdout, service.Stderr = os.Stdout, os.Stderr
			if err := service.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = os.WriteFile(filepath.Join(tree.private, "release"), nil, 0600)
				if service.ProcessState == nil {
					_ = service.Process.Kill()
					_ = service.Wait()
				}
			})
			waitForCrashFixture(t, filepath.Join(tree.private, "ready"))
			if err := service.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			_ = service.Wait()

			if scenario == "after WIP publication" {
				head := runGit(t, tree.checkout, "rev-parse", "HEAD")
				proof, err := InspectWIPEvidence(tree.metadata.GitDir, tree.metadata.Branch)
				if err != nil || head == before || proof.Commit != head || proof.State != "pending" {
					t.Fatalf("published HEAD %s, evidence %+v, %v; want a journaled candidate", head, proof, err)
				}
				if _, err := os.Lstat(filepath.Join(tree.metadata.GitDir, wipCommitFile)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the service already finalized the WIP record: %v", err)
				}
			}
			lock := filepath.Join(tree.metadata.GitDir, "index.lock")
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			err := settleCrashedBroker(ctx, tree, gitPath)
			cancel()
			if err == nil || !strings.Contains(err.Error(), "Git broker") {
				t.Errorf("criterion 1: settling while orphan Git runs = %v, want the broker hold", err)
			}
			if _, err := os.Lstat(lock); err != nil {
				t.Errorf("criterion 2: the live Git's index.lock = %v, want it kept", err)
			}
			if scenario == "another writer's lock" {
				if err := os.Remove(lock); err != nil {
					t.Fatal(err)
				}
				writeTestFile(t, lock, "another writer\n")
			}

			writeTestFile(t, filepath.Join(tree.private, "release"), "")
			waitForCrashFixture(t, filepath.Join(tree.private, "done"))
			err = settleCrashedBroker(t.Context(), tree, gitPath)
			if scenario == "unverifiable index" {
				head := runGit(t, tree.checkout, "rev-parse", "HEAD")
				if head == before || err == nil || !strings.Contains(err.Error(), head) || !strings.Contains(err.Error(), "index could not be recovered") {
					t.Errorf("criterion 3: new HEAD %s, settlement %v, want the commit and a report", head, err)
				}
				if _, err := os.Lstat(lock); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("criterion 2: the lock for the uncertain index = %v, want it released for repair", err)
				}
				runGit(t, tree.checkout, "add", "a.txt")
				err = settleCrashedBroker(t.Context(), tree, gitPath)
			}
			if err != nil {
				t.Fatalf("settling after orphan Git exited: %v", err)
			}
			if scenario == "another writer's lock" {
				if contents, err := os.ReadFile(lock); string(contents) != "another writer\n" || err != nil {
					t.Errorf("criterion 2: the other writer's lock = %q, %v", contents, err)
				}
			} else if _, err := os.Lstat(lock); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("criterion 2: the broker's index.lock after exit = %v, want it removed", err)
			}
			if scenario == "after WIP publication" {
				assertRecoveredWIP(t, tree, before)
			} else if scenario == "after commit" || scenario == "unverifiable index" {
				if got := runGit(t, tree.checkout, "log", "-1", "--format=%s"); got != "Keep the commit" {
					t.Errorf("criterion 3: tip subject = %q, want the orphan's commit", got)
				}
				if got := runGit(t, tree.checkout, "status", "--porcelain"); got != "" {
					t.Errorf("criterion 3: status = %q, want the index of the commit", got)
				}
			} else if got := runGit(t, tree.checkout, "rev-parse", "HEAD"); got != before {
				t.Errorf("HEAD = %s, want unchanged %s", got, before)
			}
		})
	}
}

// TestBrokerCrashService is the service subprocess. The parent test kills it
// while the stand-in for Git still holds the private index lock.
func TestBrokerCrashService(t *testing.T) {
	checkout := os.Getenv("BROKER_CRASH_CHECKOUT")
	if checkout == "" {
		return
	}
	common, private := os.Getenv("BROKER_CRASH_COMMON"), os.Getenv("BROKER_CRASH_PRIVATE")
	gitPath := os.Getenv("BROKER_CRASH_GIT")
	tree := testWorktree{checkout: checkout, private: private, metadata: GitMetadata{
		CommonDir: common, GitDir: filepath.Join(common, "worktrees", "w1"), Branch: "better-orchestrator/w1",
	}}
	scenario := os.Getenv("BROKER_CRASH_SCENARIO")
	subcommand := "commit"
	if scenario == "after WIP publication" {
		subcommand = "update-ref"
	}
	start := func(_ string, args []string) *exec.Cmd {
		if args[0] != subcommand {
			return exec.CommandContext(t.Context(), gitPath, args...)
		}
		const script = `
case "$2" in
	"after commit"|"unverifiable index"|"after WIP publication") "$3" "${@:4}" || exit ;;
esac
if [ "$2" = "unverifiable index" ]; then cp "$GIT_DIR/index" "$GIT_INDEX_FILE" || exit; fi
: > "$GIT_INDEX_FILE.lock"
: > "$1/ready"
for (( attempts=0; attempts<200; attempts++ )); do
	if [ -f "$1/release" ]; then break; fi
	sleep .05
done
: > "$1/done"
`
		return exec.CommandContext(t.Context(), "/bin/bash", append([]string{"-c", script, "slow-git", private,
			scenario, gitPath}, args...)...)
	}
	if scenario == "after WIP publication" {
		b := fixtureBroker(tree, new(bytes.Buffer), start)
		code, err := b.runStep(brokerStep{kind: commitWIP, args: []string{"commit", "--message", "WIP: fixture"}})
		t.Fatalf("the service was not killed during WIP publication: %d, %v", code, err)
	}
	run, err := fixtureGitCommand(t, tree, "git commit -am 'Keep the commit'", start)
	t.Fatalf("the service was not killed during Git: %+v, %v", run, err)
}

func assertRecoveredWIP(t *testing.T, tree testWorktree, base string) {
	t.Helper()
	head := runGit(t, tree.checkout, "rev-parse", "HEAD")
	if got := runGit(t, tree.checkout, "rev-list", "--count", base+"..HEAD"); got != "1" {
		t.Fatalf("commits since base = %q, want exactly one", got)
	}
	if got := runGit(t, tree.checkout, "show", "HEAD:a.txt"); got != "change after initial commit" {
		t.Fatalf("the WIP commit saved %q", got)
	}
	if got := runGit(t, tree.checkout, "status", "--porcelain"); got != "" {
		t.Fatalf("status after settlement = %q, want the index of the WIP", got)
	}
	const reset = "git reset --soft "
	command := reset + head + "~1"
	// Two independent readers can observe the proof. Neither consumes it,
	// even when neither acknowledges it and the original service is gone.
	reads := make(chan WIPEvidence, 2)
	for range 2 {
		go func() {
			proof, _ := InspectWIPEvidence(tree.metadata.GitDir, tree.metadata.Branch)
			reads <- proof
		}()
	}
	for range 2 {
		if proof := <-reads; proof.State != "verified" || proof.Commit != head || proof.RecoveryReset != command {
			t.Fatalf("recovered WIP proof = %+v", proof)
		}
	}
	assertResetRefused(t, tree, reset+"HEAD~1", "recovered WIP requires its exact ID")
	result, err := fixtureGitTransaction(t, tree, command)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("reset the recovered WIP: %+v, %v", result, err)
	}
	if got := runGit(t, tree.checkout, "rev-parse", "HEAD"); got != base {
		t.Fatalf("HEAD after reset = %s, want %s", got, base)
	}
	if got := runGit(t, tree.checkout, "status", "--porcelain"); got != "M  a.txt" {
		t.Fatalf("status after reset = %q, want the original change staged", got)
	}
	assertResetRefused(t, tree, command, "repeat after losing the first response")
	runGit(t, tree.checkout, "update-ref", "refs/heads/"+tree.metadata.Branch, head, base)
	assertResetRefused(t, tree, command, "late repeat after the ref returned to the old WIP")
}

func waitForCrashFixture(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the subprocess did not write %s", path)
}

func settleCrashedBroker(ctx context.Context, tree testWorktree, gitPath string) error {
	return settleGitBroker(ctx, tree.metadata.GitDir, func() (*gitBroker, error) {
		return fixtureBroker(tree, new(bytes.Buffer), func(_ string, args []string) *exec.Cmd {
			return exec.CommandContext(ctx, gitPath, args...)
		}), nil
	})
}

func TestBrokerIgnoresAReusedProcessGroupID(t *testing.T) {
	group := exec.CommandContext(t.Context(), "/bin/sleep", "30")
	group.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := group.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = group.Process.Kill()
		_ = group.Wait()
	}()
	start, err := processgroup.LeaderStart(group.Process.Pid)
	if err != nil || start <= 1 {
		t.Fatalf("start time = %d, %v", start, err)
	}
	record := brokerProcess{Group: group.Process.Pid, Started: start - 1}
	if running, err := record.running(); running || err != nil {
		t.Fatalf("the old group running = %v, %v, want its reused ID ignored", running, err)
	}
}
