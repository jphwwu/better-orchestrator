package codex

import (
	"strings"
	"testing"
)

func TestBranchViolation(t *testing.T) {
	const checkout = "/work/tree"
	const branch = "better-orchestrator/worker_1"
	existing := map[string]bool{"main": true, "develop": true, branch: true}
	isBranch := func(dir, name string) bool { return existing[name] }

	tests := []struct {
		name    string
		command string
		cwd     string
		denied  bool
	}{
		{"switch create", "git switch -c codex/46-feature", checkout, true},
		{"switch force create", "git switch -C codex/46-feature", checkout, true},
		{"switch other branch", "git switch main", checkout, true},
		{"switch back to previous", "git switch -", checkout, true},
		{"switch detach", "git switch --detach HEAD~1", checkout, true},
		{"switch to own branch", "git switch " + branch, checkout, false},
		{"checkout create", "git checkout -b codex/03-fix", checkout, true},
		{"checkout create from start point", "git checkout -B x origin/main", checkout, true},
		{"checkout orphan", "git checkout --orphan clean", checkout, true},
		{"checkout other branch", "git checkout develop", checkout, true},
		{"checkout own branch", "git checkout " + branch, checkout, false},
		{"checkout restores a file", "git checkout -- README.md", checkout, false},
		{"checkout file from branch", "git checkout main -- README.md", checkout, false},
		{"checkout a path", "git checkout README.md", checkout, false},
		{"branch create", "git branch codex/03-fix", checkout, true},
		{"branch create from start point", "git branch -f feature HEAD~2", checkout, true},
		{"branch list", "git branch", checkout, false},
		{"branch list all", "git branch -a", checkout, false},
		{"branch list pattern", "git branch --list 'codex/*'", checkout, false},
		{"branch show current", "git branch --show-current", checkout, false},
		{"branch delete stays an ordinary approval", "git branch -D old", checkout, false},
		{"branch rename stays an ordinary approval", "git branch -m renamed", checkout, false},
		{"branch list with stderr redirect", "git branch 2>/dev/null", checkout, false},
		{"branch list with stderr merge", "git branch 2>&1 | head", checkout, false},
		{"branch list into a file", "git branch > out.txt", checkout, false},
		{"branch list sorted", "git branch --sort refname", checkout, false},
		{"branch create with redirect", "git branch feature 2>/dev/null", checkout, true},
		{"status", "git status --short", checkout, false},
		{"commit", "git commit -m 'switch -c is only text'", checkout, false},
		{"login shell wrapper", `/bin/zsh -lc "git switch -c codex/46-feature"`, checkout, true},
		{"bash wrapper with chain", `bash -c 'cd src && git checkout -b feature'`, checkout, true},
		{"second command in chain", "git status && git switch -c feature", checkout, true},
		{"after pipe separator", "echo ok; git branch feature", checkout, true},
		{"global options", "git -c core.pager=cat -C . switch -c feature", checkout, true},
		{"environment assignment", "GIT_PAGER=cat git switch -c feature", checkout, true},
		{"git by absolute path", "/usr/bin/git switch -c feature", checkout, true},
		{"relative cd stays inside", "cd src && git switch -c feature", checkout, true},
		{"cwd in a subdirectory", "git switch -c feature", checkout + "/src", true},
		{"cwd outside the worktree", "git switch -c feature", "/elsewhere", false},
		{"git -C outside the worktree", "git -C /elsewhere switch -c feature", checkout, false},
		{"cd outside the worktree", "cd /elsewhere && git switch -c feature", checkout, false},
		{"cd with parent escape", "cd ../../.. && git switch -c feature", checkout, false},
		{"command substitution is not parsed", "git switch -c $(date +%s)", checkout, false},
		{"unbalanced quote is not parsed", "git switch -c 'feature", checkout, false},
		{"not git", "echo git switch -c feature", checkout, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			reason := branchViolation(test.command, test.cwd, checkout, branch, isBranch)
			if (reason != "") != test.denied {
				t.Fatalf("branchViolation(%q) = %q, want denied %v", test.command, reason, test.denied)
			}
			if test.denied && !strings.Contains(reason, branch) {
				t.Fatalf("reason %q does not name the assigned branch", reason)
			}
		})
	}
}
