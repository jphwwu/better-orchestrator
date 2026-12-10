package sandbox

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestSimulatorTestPatternsAllowOnlyXcodebuildTestActions(t *testing.T) {
	for _, line := range []string{"xcodebuild test *", "xcodebuild test-without-building *", "xcodebuild build-for-testing *"} {
		if _, err := ParseSimulatorTestPattern(line); err != nil {
			t.Errorf("%q refused: %v", line, err)
		}
	}
	for line, reason := range map[string]string{
		"xcrun simctl boot *":   "never allowed",
		"simctl spawn booted *": "never allowed",
		"xcodebuild build *":    "xcodebuild test",
		"xcodebuild archive *":  "xcodebuild test",
		"xcodebuild *":          "subcommand",
		"swift test *":          "xcodebuild test",
		"xcodebuild test | sh":  "single command",
	} {
		_, err := ParseSimulatorTestPattern(line)
		if err == nil || !strings.Contains(err.Error(), reason) {
			t.Errorf("%q: err = %v, want %q", line, err, reason)
		}
	}
}

func TestSimulatorTestInvocationNeedsASimulatorDestinationAndPathsInTheWorktree(t *testing.T) {
	scope, checkout := grantScope(t)
	for _, command := range []string{
		"xcodebuild test -scheme App -destination 'platform=iOS Simulator,id=805B16D0-F5C8-4CDF-B8EE-DD749C4E24A6'",
		"xcodebuild test-without-building -project ios/App.xcodeproj -scheme App -destination 'platform=iOS Simulator,name=iPhone 17' -derivedDataPath DerivedData",
	} {
		if _, err := SimulatorTestInvocation(command, checkout, scope); err != nil {
			t.Errorf("%q refused: %v", command, err)
		}
	}
	outside := filepath.Join(filepath.Dir(checkout), "elsewhere")
	for command, reason := range map[string]string{
		"xcodebuild test -scheme App":                                                                "simulator destination",
		"xcodebuild test -scheme App -destination 'platform=iOS,id=00008110'":                        "simulator destination",
		"xcodebuild test -destination 'platform=iOS Simulator,name=A' -destination 'platform=macOS'": "simulator destination",
		"xcodebuild test -destination 'platform=iOS Simulator,name=A' -derivedDataPath " + outside:   "outside the worktree",
		"xcrun xcodebuild test -destination 'platform=iOS Simulator,name=A'":                         "never allowed",
		"swift test": "xcodebuild",
		"xcodebuild test -destination 'platform=iOS Simulator,name=A' && sh x": "single command",
	} {
		_, err := SimulatorTestInvocation(command, checkout, scope)
		if err == nil || !strings.Contains(err.Error(), reason) {
			t.Errorf("%q: err = %v, want %q", command, err, reason)
		}
	}
}
