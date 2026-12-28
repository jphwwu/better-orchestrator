package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

const (
	guideJointGatesEnv = "BETTER_ORCHESTRATOR_TEST_GUIDE_JOINT_GATES"
	guideAlphaFirst    = "Complete alpha's initial guide task."
	guideBetaFirst     = "Complete beta's initial guide task."
	guideOtherFirst    = "Complete other's initial guide task."
	guideAlphaFollow   = "Check alpha's new revision."
)

// Each exclusive lock holds just one scripted turn. Closing it releases the
// App Server even if it has not reached that turn yet.
func newGuideJointGates(t *testing.T, dir string) func(string) {
	t.Helper()
	gates := make(map[string]*os.File)
	for _, task := range []string{guideAlphaFirst, guideBetaFirst, guideOtherFirst, guideAlphaFollow} {
		gate, err := os.OpenFile(filepath.Join(dir, task), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = gate.Close() })
		if err := syscall.Flock(int(gate.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		gates[task] = gate
	}
	return func(task string) {
		t.Helper()
		if err := gates[task].Close(); err != nil {
			t.Fatalf("release guide fixture turn %q: %v", task, err)
		}
	}
}

func waitForGuideJointGate(task string) error {
	dir := os.Getenv(guideJointGatesEnv)
	if dir == "" {
		return fmt.Errorf("no guide fixture gate directory for %q", task)
	}
	gate, err := os.Open(filepath.Join(dir, task))
	if err != nil {
		return err
	}
	defer gate.Close()
	return syscall.Flock(int(gate.Fd()), syscall.LOCK_SH)
}
