package sandbox

import (
	"strings"
	"testing"
)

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

func TestUnsupportedWriterGitReturnsFileMessageHint(t *testing.T) {
	scope, checkout := testScope(t)
	for _, command := range []string{
		"git rm ../outside", "git mv a.txt link", "git -c core.hooksPath=.hooks mv a b",
		"git --git-dir=elsewhere rm a", "git commit -F ../outside", "git commit -m hi -- file",
		"git merge other", "git rebase main", "git cherry-pick main",
		"git commit -F - <<'END'\nMessage\nEND\ngit status", "git commit -F - <<END\n$(date)\nEND",
	} {
		if got := RouteRuntimeShell(command, checkout, &scope, true); got != DenyCommit {
			t.Errorf("%q routed to %s", command, got)
		}
		if report := DeclinedGit(command); strings.Count(report, "git commit -F <file in $TMPDIR>") != 1 {
			t.Errorf("%q refusal = %s", command, report)
		}
	}
}

func TestBrokerRoutesOnlyTheRecordedMergeBase(t *testing.T) {
	scope, checkout := testScope(t)
	scope.MergeBase = "refs/remotes/origin/main"
	for command, want := range map[string]Verdict{
		"git merge origin/main": Commit, "git merge refs/remotes/origin/main": Commit, "git merge --abort": Commit,
		"git merge main": DenyCommit, "git merge origin/main side": DenyCommit,
		"git merge origin/main~1": DenyCommit, "git merge -- squash": DenyCommit, "git -C . merge origin/main": DenyCommit,
	} {
		if got := RouteRuntimeShell(command, checkout, &scope, true); got != want {
			t.Errorf("%s = %v, want %v", command, got, want)
		}
	}
	scope.NoCommit = true
	if got := RouteRuntimeShell("git merge origin/main", checkout, &scope, true); got == Commit {
		t.Error("commit: never may not merge")
	}
}

func TestBrokerAcceptsWorktreeMoveAndRemoveOperands(t *testing.T) {
	scope, checkout := testScope(t)
	for _, command := range []string{"git mv -- -old new", "git mv a b sub", "git rm -r sub", "git rm --cached -- a.txt"} {
		if got := RouteRuntimeShell(command, checkout, &scope, true); got != Commit {
			t.Errorf("%s = %s", command, got)
		}
	}
}

func TestWriterGitReviewRouting(t *testing.T) {
	scope, checkout := testScope(t)
	for _, command := range []string{"git checkout --theirs a.txt", "git restore --staged a.txt", "git reset", "git stash", "git push origin HEAD", "git rm -fq -- ../outside"} {
		if got := RouteRuntimeShell(command, checkout, &scope, true); got != DenyCommit {
			t.Errorf("%s routed to %s", command, got)
		}
		if hint := DeclinedGit(command); !strings.Contains(hint, "git merge --abort") || !strings.Contains(hint, "git add") {
			t.Errorf("%s: %s", command, hint)
		}
	}
	for _, sub := range []string{"mv", "rm"} {
		if hint := DeclinedGit("git " + sub + " ../outside"); !strings.Contains(hint, "git "+sub+" [--] <paths inside the worktree>") {
			t.Errorf("%s hint: %s", sub, hint)
		}
	}
	for _, command := range []string{"git rm -f -- a.txt", "git rm -q -r --cached dir", "git rm -frq -- dir"} {
		if got := Classify(command, checkout, scope); got != Commit {
			t.Errorf("%s = %s", command, got)
		}
	}
}

func TestReadOnlyGitCommandsReachHostSandbox(t *testing.T) {
	scope, checkout := testScope(t)
	for _, command := range []string{
		"git reflog", "git remote -v", "git remote get-url origin", "git config --get user.name", "git config --list", "git config user.name",
		"git config --file config user.name", "git config get user.name", "git config list",
		"git tag -l 'v*'", "git tag", "git tag --sort version:refname", "git stash list", "git stash show -p",
		"git worktree list --porcelain", "git for-each-ref", "git show-ref", "git var -l", "git help status",
		"git count-objects", "git symbolic-ref --short HEAD", "git notes list", "git custom-command",
		"git -C . stash list", "git -c alias.test=anything worktree list",
	} {
		if got := RouteRuntimeShell(command, checkout, &scope, true); got != HostSandbox {
			t.Errorf("%s = %s, want host sandbox", command, got)
		}
	}
}

func TestGitMutationsReceiveConflictGuidance(t *testing.T) {
	scope, checkout := testScope(t)
	for _, command := range []string{
		"git checkout --theirs a.txt", "git switch feature", "git restore --staged a.txt", "git reset", "git stash", "git stash pop",
		"git worktree prune", "git -C . worktree add ../new", "git tag v1", "git tag -d v1", "git tag --sort version:refname v1",
		"git tag -m --list v1", "git branch -uorigin/main", "git remote rename origin upstream", "git reflog delete HEAD@{1}",
		"git branch feature", "git branch -D feature", "git config user.name worker", "git config --file config user.name worker",
		"git config set user.name worker", "git config --unset user.name", "git config --edit", "git notes add -m note",
		"git symbolic-ref HEAD refs/heads/feature", "git update-ref refs/heads/feature HEAD", "git gc", "git submodule update",
	} {
		if got := RouteRuntimeShell(command, checkout, &scope, true); got != DenyCommit {
			t.Errorf("%s = %s, want refusal", command, got)
		}
		if hint := DeclinedGit(command); !strings.Contains(hint, "git merge --abort") || !strings.Contains(hint, "git add") {
			t.Errorf("%s: %s", command, hint)
		}
	}
}
