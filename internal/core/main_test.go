package core

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// TestMain lets the test binary act as the fake Copilot CLI of the Copilot
// runtime tests; only copilot_real_test.go runs a real Copilot CLI, when asked.
//
// It also fixes what tests share and may not change while they run in
// parallel: a HOME of its own (so no test reads or writes the owner's), with
// a Git identity in its .gitconfig, and no desktop alerts. A test that creates
// files in HOME, or needs other contents in it, sets a HOME of its own with
// t.Setenv and so runs one after the other.
func TestMain(m *testing.M) {
	copilottest.RunIfRequested()
	copilottest.DisableRealCLI()
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	home, err := os.MkdirTemp("", "core-test-home-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(home)
	// The Git broker's sandbox profile names ~/.gitconfig as a literal path,
	// which only matches the path without symbolic links (/var is one).
	if home, err = filepath.EvalSymlinks(home); err != nil {
		panic(err)
	}
	environment := map[string]string{
		"HOME":                          home,
		"BETTER_ORCHESTRATOR_NO_ALERTS": "1",
	}
	for name, value := range environment {
		if err := os.Setenv(name, value); err != nil {
			panic(err)
		}
	}
	// What a commit needs that a test does not set itself: the identity and
	// the signing choice the owner's own ~/.gitconfig gave these tests when
	// they ran in the real HOME (the WIP commit of a cancel, for one).
	gitConfig := "[user]\n\tname = Fixture\n\temail = fixture@example.invalid\n[commit]\n\tgpgsign = false\n[tag]\n\tgpgsign = false\n[init]\n\tdefaultBranch = main\n"
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(gitConfig), 0o600); err != nil {
		panic(err)
	}
	return m.Run()
}

// fatalWithStacks ends a test that waited too long and prints what every
// goroutine does, so a hang of the start can be told from a slow machine.
func fatalWithStacks(t testing.TB, message string) {
	t.Helper()
	stacks := make([]byte, 1<<20)
	stacks = stacks[:runtime.Stack(stacks, true)]
	t.Fatalf("%s\n\n%s", message, stacks)
}

// replaceBackends makes the services of stateDir build their backends with
// build, which gets the builder it replaces. The returned function (also run
// when the test ends) puts the earlier builder back. Other tests, whose
// services use other state directories, are not affected.
func replaceBackends(t testing.TB, stateDir string, build func(s *Service, previous func(*Service) *worker.Registry) *worker.Registry) (restore func()) {
	t.Helper()
	previous, hadPrevious := backendBuilders.Load(stateDir)
	earlier := backendBuilderFor(stateDir)
	backendBuilders.Store(stateDir, func(s *Service) *worker.Registry { return build(s, earlier) })
	var once sync.Once
	restore = func() {
		once.Do(func() {
			if hadPrevious {
				backendBuilders.Store(stateDir, previous)
			} else {
				backendBuilders.Delete(stateDir)
			}
		})
	}
	t.Cleanup(restore)
	return restore
}
