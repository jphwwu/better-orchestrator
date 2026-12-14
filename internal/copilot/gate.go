package copilot

import (
	"sync/atomic"
	"testing"
)

// The switch that keeps the runtime out of every build of main until the Git
// rules of ticket 04 hold (decision B-1 (a) of December 11, 2026). It is closed in a normal build: no environment
// variable, flag or configuration opens it, so no build of main ever starts a
// real copilot process. Two hooks open it, both for tests only:
//
//   - openForTests, which EnableForTest sets from a test binary's _test.go
//     files and which refuses outside a test binary. The sandbox tests
//     against a real Copilot CLI use it too, and skip themselves unless an
//     environment variable asks for them (sandbox_real_test.go);
//   - testGate, an unexported string that only the integration suite's
//     TestMain sets, when it builds its own copy of the CLI with
//     -ldflags "-X <this package>.testGate=open". It is the one way to open
//     the switch in a separately built CLI, and only a deliberate build with
//     that linker flag does.
//
// Ticket 09 removes the switch, both hooks and every check of Enabled (each
// marked "removed by copilot-runtime 09") once the runtime passed its
// acceptance on the work Mac.
var (
	openForTests atomic.Int32
	testGate     string
	// writersForTests lets writers start while ErrWriters refuses them
	// everywhere else.
	writersForTests atomic.Int32
)

// gateOpenValue is the value of testGate that opens the switch.
const gateOpenValue = "open"

// Enabled reports whether the Copilot runtime may be offered and started.
func Enabled() bool {
	return openForTests.Load() > 0 || testGate == gateOpenValue
}

// TestCleanup is the part of testing.TB that EnableForTest needs.
type TestCleanup interface {
	Helper()
	Cleanup(func())
}

// EnableForTest opens the switch until the test ends. It panics outside a
// test binary, so no build of main can call it to open the switch.
func EnableForTest(t TestCleanup) {
	if !testing.Testing() {
		panic("copilot: the Copilot runtime can only be enabled in tests")
	}
	t.Helper()
	openForTests.Add(1)
	t.Cleanup(func() { openForTests.Add(-1) })
}

// writersEnabled reports whether a writer may start (ErrWriters).
func writersEnabled() bool { return writersForTests.Load() > 0 }

// EnableWritersForTest opens the switch for writers too until the test ends.
// Like EnableForTest it panics outside a test binary. The second step of
// ticket 04 removes it together with ErrWriters.
func EnableWritersForTest(t TestCleanup) {
	t.Helper()
	EnableForTest(t)
	writersForTests.Add(1)
	t.Cleanup(func() { writersForTests.Add(-1) })
}
