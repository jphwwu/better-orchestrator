package sandbox

import "testing"

func TestHeavyCommandRecognizesXcodebuildAndSimctlInAnyToken(t *testing.T) {
	for _, command := range []string{
		"xcodebuild test -scheme App",
		"/usr/bin/xcodebuild build",
		"xcrun simctl boot 'iPhone 17'",
		"bash -c 'cd app && xcodebuild test'",
		`sh -c "xcodebuild -scheme App test | tail -20"`,
		"cd app;xcodebuild test",
		"(cd app && xcodebuild test)",
	} {
		if !HeavyCommand(command) {
			t.Errorf("%q is not heavy", command)
		}
	}
}

func TestHeavyCommandLeavesWrappersAndOtherCommandsOut(t *testing.T) {
	for _, command := range []string{
		"make test",
		"./scripts/test.sh",
		"go test ./...",
		"swift test --disable-sandbox",
		"cat xcodebuild.log",
		"",
	} {
		if HeavyCommand(command) {
			t.Errorf("%q is heavy", command)
		}
	}
}
