package sandbox

import "testing"

func TestRouteRuntimeShellSendsOtherForegroundCommandsToTheHostSandbox(t *testing.T) {
	scope, checkout := testScope(t)
	for _, command := range []string{
		"go test ./...",
		"swift test --disable-sandbox",
		"make check",
		"go vet ./... && go test ./... | tail -n 20",
		"./scripts/check.sh",
		"python3 -c 'print(1)'",
		"xcodebuild build -scheme App",
		"xcodebuild test -scheme App -destination 'platform=macOS'",
		"rm -rf build && go build ./...",
		"echo $(date) > out.txt",
		"printf x >> log.txt",
		"go test -run TestGet ./...",
	} {
		if got := RouteRuntimeShell(command, checkout, &scope, true); got != HostSandbox {
			t.Errorf("RouteRuntimeShell(%q) = %v, want host sandbox", command, got)
		}
	}
}

func TestRouteRuntimeShellKeepsReadsAndBrokeredGitAsBefore(t *testing.T) {
	scope, checkout := testScope(t)
	for command, want := range map[string]Verdict{
		"cat a.txt":                    Read,
		"git status --short":           Read,
		"git add a.txt":                Commit,
		"git commit -m 'change'":       Commit,
		"git commit -m change -- file": DenyCommit,
		"git add a.txt && go test":     DenyCommit,
	} {
		if got := RouteRuntimeShell(command, checkout, &scope, true); got != want {
			t.Errorf("RouteRuntimeShell(%q) = %v, want %v", command, got, want)
		}
	}
}

func TestRouteRuntimeShellAsksForCommandsThatVisiblyNeedTheNetworkOrASimulator(t *testing.T) {
	scope, checkout := testScope(t)
	for _, command := range []string{
		"git push origin HEAD",
		"git ls-remote origin",
		"go get example.com/module",
		"npm install",
		"npm i left-pad",
		"pnpm dlx create-app",
		"swift package resolve",
		"pip3 install requests",
		"go mod download",
		"curl https://example.com",
		"go test ./... && curl -sS https://example.com",
		"ssh host true",
		"brew list",
		"docker ps",
		"npx prettier --check .",
		"xcrun simctl list",
		"simctl boot X",
		"xcodebuild test -scheme App -destination 'platform=iOS Simulator,name=iPhone 17'",
		"xcodebuild test-without-building -destination platform=iOS\\ Simulator,name=iPhone -scheme App",
		"xcodebuild -sdk iphonesimulator test -scheme App",
		"bash -c 'npm install'",
	} {
		if got := RouteRuntimeShell(command, checkout, &scope, true); got != Ask {
			t.Errorf("RouteRuntimeShell(%q) = %v, want ask", command, got)
		}
	}
}

func TestRouteRuntimeShellAsksForBackgroundCommands(t *testing.T) {
	scope, checkout := testScope(t)
	for _, command := range []string{"go test ./...", "make check"} {
		if got := RouteRuntimeShell(command, checkout, &scope, false); got != Ask {
			t.Errorf("RouteRuntimeShell(%q) in the background = %v, want ask", command, got)
		}
	}
}

func TestRouteRuntimeShellAsksWithoutAWritingScope(t *testing.T) {
	_, checkout := testScope(t)
	if got := RouteRuntimeShell("go test ./...", checkout, nil, true); got != Ask {
		t.Errorf("RouteRuntimeShell without a scope = %v, want ask", got)
	}
}

func TestNetworkProgramsAreNeverGrantable(t *testing.T) {
	for program := range networkPrograms {
		if !deniedPrograms[program] {
			t.Errorf("%s visibly needs the network but a grant could cover it", program)
		}
	}
}
