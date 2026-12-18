package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/processgroup"
)

func TestSettleWorktreeHoldsEveryWriterForItsPreviousBroker(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	state := filepath.Join(dir, "better-orchestrator-git")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	git := exec.Command("/bin/sleep", "30")
	git.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := git.Start(); err != nil {
		t.Fatal(err)
	}
	stop := func() {
		if git.ProcessState == nil {
			_ = git.Process.Kill()
			_ = git.Wait()
		}
	}
	defer stop()
	group := git.Process.Pid
	start, err := processgroup.LeaderStart(group)
	if err != nil || start <= 0 {
		t.Fatalf("read fake Git's start time: %d, %v", start, err)
	}
	record := filepath.Join(state, "process.json")
	if err := os.WriteFile(record, fmt.Appendf(nil, `{"Group":%d,"Started":%d}`, group, start), 0600); err != nil {
		t.Fatal(err)
	}
	s := &Service{}
	for _, runtime := range []Runtime{RuntimeCodex, RuntimeClaudeCode, RuntimeOpenCode, RuntimeCopilot} {
		t.Run(string(runtime), func(t *testing.T) {
			run := &workerRun{worker: Worker{Runtime: runtime, Role: writing, Worktree: &Worktree{GitDir: dir}}}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
			defer cancel()
			err := s.settleWorktree(ctx, run, nil)
			if err == nil || !strings.Contains(err.Error(), "earlier request may still change its worktree") || !strings.Contains(err.Error(), "Git broker") {
				t.Errorf("settlement = %v, want the normal worktree hold naming the Git broker", err)
			}
		})
	}
	stop()
	run := &workerRun{worker: Worker{Role: writing, Worktree: &Worktree{GitDir: dir}}}
	if err := s.settleWorktree(t.Context(), run, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(record); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the old Git broker record = %v, want released", err)
	}
}
