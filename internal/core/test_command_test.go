package core

import "testing"

func TestIdentifyTestCommandRecognizesExecutionOptions(t *testing.T) {
	t.Parallel()
	for _, command := range []string{
		"go test -c=false ./...", "go test -n=false ./...", "go test ./... -args -c", "python3 -m pytest -q",
		"python -m unittest discover", "ctest -V", "npm test -- --runInBand", "vitest run", "swift test --skip-build",
	} {
		if invocation := identifyTestCommand(command); !invocation.identified || !invocation.standalone {
			t.Errorf("%q should be a standalone test invocation, got %+v", command, invocation)
		}
	}
}

func TestPrebuiltTestsKeepTheirResultWithoutCheckoutVerification(t *testing.T) {
	t.Parallel()
	revision := RequestRevision{Head: "head", Changes: "edited source"}
	for _, command := range []string{
		"swift test --skip-build",
		`/bin/zsh -lc 'env CI=1 /usr/bin/swift test --skip"-build"'`,
		"dotnet test --no-build",
		"ctest --test-dir build",
		"xcodebuild -scheme App test-without-building",
	} {
		t.Run(command, func(t *testing.T) {
			request := Request{ToolGroups: []ToolGroup{{
				Kind: "exec", Call: command, Status: completed, ExitCode: new(int), TestedRevision: revision,
			}}}

			test := request.LatestTest()
			if test == nil || test.Result != "passed" || test.ExitCode == nil || *test.ExitCode != 0 ||
				test.MatchRevision(revision) != "unverified" {
				t.Fatalf("historical result for a prebuilt test = %+v", test)
			}
		})
	}
}

func TestLatestTestRequiresToolEvidenceForItsResult(t *testing.T) {
	t.Parallel()
	zero := 0
	for _, tc := range []struct {
		name       string
		group      ToolGroup
		wantResult string
	}{
		{"prose", ToolGroup{Kind: "tool", Call: "go test", Output: "passed", Status: completed, ExitCode: &zero}, ""},
		{"background launch", ToolGroup{Kind: "exec", Call: "go test", Status: completed, Background: true, ExitCode: &zero}, "unavailable"},
		{"no exit code", ToolGroup{Kind: "bash", Call: "Bash go test", Status: completed, Output: "passed"}, "unavailable"},
		{"conflicting status", ToolGroup{Kind: "exec", Call: "go test", Status: failed, ExitCode: &zero}, "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			test := (Request{Reply: "All tests passed.", ToolGroups: []ToolGroup{tc.group}}).LatestTest()
			if tc.wantResult == "" {
				if test != nil {
					t.Fatalf("prose counted as test: %+v", test)
				}
				return
			}
			if test == nil || test.Result != tc.wantResult || test.ExitCode != nil {
				t.Fatalf("unsupported test result: %+v", test)
			}
		})
	}
}
