// Package statetest keeps the tests of a package away from the user's state
// directory.
package statetest

import (
	"fmt"
	"os"
	"testing"
)

// Directory is the state directory that tests get unless they set their own.
var Directory string

// PrivateDir gives a test a 0700 state directory with room for Unix socket
// names even when the test name or the system's temporary path is long.
func PrivateDir(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "bo-state-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return dir
}

// Run runs the tests of a package with a temporary state directory and
// returns their exit code. A test still sets its own directory with t.Setenv;
// this one catches a test that forgets to, and work that outlives its test
// after t.Setenv restored the environment.
func Run(m *testing.M) int {
	dir, err := os.MkdirTemp("", "bo-package-state-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	Directory = dir

	if err := os.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	return m.Run()
}
