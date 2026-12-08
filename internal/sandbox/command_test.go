package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// testScope returns a scope around a fresh checkout with a file, a
// subdirectory, a symbolic link out of it and a private runtime directory.
func testScope(t *testing.T) (Scope, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	checkout := filepath.Join(root, "checkout")
	outside := filepath.Join(root, "outside")
	private := filepath.Join(root, "private")
	for _, dir := range []string{filepath.Join(checkout, "sub"), outside, filepath.Join(private, "bin")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{filepath.Join(checkout, "a.txt"), filepath.Join(outside, "secret")} {
		if err := os.WriteFile(file, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(checkout, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(checkout, "sub", "out")); err != nil {
		t.Fatal(err)
	}

	lookPath := func(name string) (string, error) {
		switch name {
		case "planted":
			return filepath.Join(private, "bin", name), nil
		case "inside":
			return filepath.Join(checkout, name), nil
		case "missing":
			return "", errors.New("not found")
		}
		return exec.LookPath(name)
	}

	return Scope{Checkout: checkout, Writable: []string{private}, Commits: true, LookPath: lookPath}, checkout
}

func TestClassifyAllowsReadsInsideTheWorktree(t *testing.T) {
	scope, checkout := testScope(t)
	for _, command := range []string{
		"ls",
		"ls -la sub",
		"cat a.txt",
		"sed -n 1,80p a.txt",
		"sed -n '1,20p;40,$p' a.txt",
		"head -n 20 a.txt && tail -5 a.txt",
		"rg -n 'func main' .",
		"rg -n --type go needle sub 2>/dev/null | head -20",
		"grep -rn needle sub",
		"find . -name '*.go' -type f",
		"wc -l a.txt",
		"command -v swift",
		"which go",
		"pwd",
		"cd sub && ls",
		"git status",
		"git status --short",
		"git diff",
		"git diff --stat 'HEAD~1'",
		"git log --oneline -5",
		"git show HEAD:a.txt",
		"git branch --list",
		"git branch --show-current",
		"git rev-parse HEAD",
		"git ls-files",
		"echo done",
		"sort a.txt | uniq -c",
	} {
		if got := Classify(command, checkout, scope); got != Read {
			t.Errorf("Classify(%q) = %v, want Read", command, got)
		}
	}
}

func TestClassifyAllowsCommitsOnTheOwnBranch(t *testing.T) {
	scope, checkout := testScope(t)
	for _, command := range []string{
		"git add a.txt",
		"git add -A",
		"git add -A && git commit -m 'Add feature'",
		`git commit -am "Fix the parser"`,
		"git commit --amend --no-edit",
	} {
		if got := Classify(command, checkout, scope); got != Commit {
			t.Errorf("Classify(%q) = %v, want Commit", command, got)
		}
	}

	scope.Commits = false
	if got := Classify("git add -A", checkout, scope); got != Ask {
		t.Errorf("commit allowed without verified broker metadata: %v", got)
	}
}

func TestClassifyAsksForEverythingElse(t *testing.T) {
	scope, checkout := testScope(t)
	for _, command := range []string{
		// leaving the worktree
		"cat ../outside/secret",
		"cat /etc/passwd",
		"cat ~/.ssh/id_ed25519",
		"cat link",
		"cat sub/out/../a.txt",
		"printf -v label value",
		"printf %n label",
		"ls sub/out/",
		"cd .. && ls",
		"cd sub/out && cat secret",
		"rg needle /",
		"rg -L needle .",
		"grep -R needle .",
		"find -L . -name x",
		"git -C .. status",
		"git --git-dir=/tmp/x status",
		"git --work-tree=.. status",
		"git -c core.fsmonitor=evil status",
		"git diff --no-index a.txt ../outside/secret",
		"cd sub && git status",
		// commands that look like reads but write or execute
		"sed -i 's/a/b/' a.txt",
		"sed -n '1w out' a.txt",
		"sed 's/a/b/e' a.txt",
		"find . -delete",
		"find . -exec rm {} ;",
		"find . -name x -execdir sh -c id {} +",
		"rg --pre ./script needle",
		"rg --pre=./script needle",
		"rg -z needle",
		"rg -nz needle",
		"rg --hostname-bin=./x needle",
		"sort -o a.txt a.txt",
		"git branch -D main",
		"git branch feature",
		"git diff --output=a.txt",
		"git grep -O needle",
		// git accepts unambiguous prefixes of long options
		`git grep '--open=sh -c id' needle`,
		"git grep --open-files=./x needle",
		"git diff --no-ind a.txt b.txt",
		"git log --out=x",
		"git diff --ext",
		// descending into nested repositories runs their configuration
		"git diff --ignore-submodules=none --submodule=diff",
		"git status --ignore-submodules=none",
		"git log --recurse-submodules",
		"git log --show-signature",
		"git status --short && git add sub && git commit -q -m done",
		"git add . && git --no-pager commit -m x",
		"git add . | git commit -m x",
		"git add . >/dev/null",
		"git commit -C main",
		"git commit -m x -- a.txt",
		"git commit --reuse-message=main",
		"git add a.txt && git config core.hooksPath .",
		"git add --pathspec-from-file=a.txt",
		"git commit --file=../message",
		"git commit -F --other/path",
		"git add ':(top)a.txt'",
		"git commit --fixup=amend:HEAD",
		// signature placeholders run gpg or ssh-keygen
		"git log --format=%G?",
		"git log '--pretty=format:%GK'",
		// list options that do not switch git branch to listing
		"git branch --sort=x feature",
		"git branch --format=x feature",
		// a second operand after -- is an output file
		"uniq -- -a -b",
		// -l and --paginate run pr
		"diff -l a.txt a.txt",
		"diff --paginate a.txt a.txt",
		"git add -p",
		"git commit",
		"git commit -m",
		"tail -f a.txt",
		"uniq a.txt b.txt",
		// leaving the sandbox's limits
		"git push",
		"git push origin HEAD",
		"git fetch",
		"git pull",
		"git remote add x https://example.com",
		"git config core.hooksPath .githooks",
		"git switch -c other",
		"git checkout main",
		"git reset --hard",
		"git stash",
		"curl https://example.com",
		"go test ./...",
		"swift test",
		"make",
		"./scripts/test.sh",
		"scripts/test.sh",
		"xargs cat < files",
		"awk '{print}' a.txt",
		"env",
		"printenv",
		// shell constructs the classifier does not interpret
		"cat $(echo a.txt)",
		"cat `echo a.txt`",
		"cat $HOME/x",
		`echo "$HOME"`,
		"cat <(ls)",
		"ls > out.txt",
		"ls >> out.txt",
		"ls 2> err.txt",
		"cat < a.txt",
		"cat a.txt &",
		"ls; curl https://example.com",
		"ls | sh",
		"ls | bash",
		"eval ls",
		"GIT_DIR=/tmp/x git status",
		"PATH=. ls",
		"env ls",
		"command ls",
		"ls *.go",
		"ls sub/{a,b}",
		"ls 'unterminated",
		"(ls)",
		"{ ls; }",
		"ls =ls",
		// zsh EXTENDED_GLOB patterns
		"cat sub/out~x",
		"git diff HEAD~1",
		"cat a.txt^x",
		// lists of further paths
		"wc --files0-from=a.txt",
		"du --files0-from a.txt",
		"",
		"   ",
		// programs resolved inside writable locations
		"planted",
		"inside",
		"missing",
		"/usr/bin/cat a.txt",
		"./ls",
	} {
		if got := Classify(command, checkout, scope); got != Ask {
			t.Errorf("Classify(%q) = %v, want Ask", command, got)
		}
	}
}

func TestClassifyAsksForGitWhileANestedRepositoryExists(t *testing.T) {
	scope, checkout := testScope(t)
	if err := os.MkdirAll(filepath.Join(checkout, "sub", "inner", ".GIT"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"git add -A", "git commit -m x"} {
		if got := Classify(command, checkout, scope); got != Ask {
			t.Errorf("Classify(%q) with a nested repository = %v, want Ask", command, got)
		}
	}
	if got := Classify("git status", checkout, scope); got != Ask {
		t.Errorf("git status with a nested repository = %v, want Ask", got)
	}
	if got := Classify("cat a.txt", checkout, scope); got != Read {
		t.Errorf("cat with a nested repository = %v, want Read", got)
	}
}

func TestClassifyRequiresTheWorkingDirectoryInsideTheWorktree(t *testing.T) {
	scope, checkout := testScope(t)
	if got := Classify("ls", filepath.Dir(checkout), scope); got != Ask {
		t.Errorf("ls outside the worktree = %v, want Ask", got)
	}
	if got := Classify("ls", filepath.Join(checkout, "sub", "out"), scope); got != Ask {
		t.Errorf("ls through a link out of the worktree = %v, want Ask", got)
	}
	if got := Classify("git status", filepath.Join(checkout, "sub"), scope); got != Ask {
		t.Errorf("git in a subdirectory = %v, want Ask", got)
	}
	if got := Classify("cat ../a.txt", filepath.Join(checkout, "sub"), scope); got != Read {
		t.Errorf("relative read inside the worktree = %v, want Read", got)
	}
}

func TestClassifyRejectsPathEnvironmentWithRelativeEntries(t *testing.T) {
	scope, checkout := testScope(t)
	scope.PathEntries = []string{"/usr/bin", "node_modules/.bin"}
	if got := Classify("ls", checkout, scope); got != Ask {
		t.Errorf("relative PATH entry = %v, want Ask", got)
	}
}

func TestClassifyReadsTheScriptOfAShellWrapper(t *testing.T) {
	scope, checkout := testScope(t)
	for command, want := range map[string]Verdict{
		`/bin/zsh -lc "git status --short"`:        Read,
		`bash -lc 'git add -A && git commit -m x'`: Commit,
		`sh -c 'curl https://example.com'`:         Ask,
		`zsh -lc 'ls' extra`:                       Ask,
		`zsh -x -c 'ls'`:                           Ask,
		`zsh -lc "zsh -lc 'ls'"`:                   Ask,
	} {
		if got := Classify(command, checkout, scope); got != want {
			t.Errorf("Classify(%q) = %v, want %v", command, got, want)
		}
	}
}

func TestRuntimeShellRecognizesGitWritesOnlyForDenial(t *testing.T) {
	scope, checkout := testScope(t)
	for _, command := range []string{
		"git add *.go",
		"git add file > log",
		"git commit -m \"$message\"",
		"git add file && echo $(date)",
		"cat \"$file\" && git add .",
		"echo ready > log && git commit -m change",
		"echo $(date) && git commit -m change",
		"echo `date` && git add a.txt",
		"# stage\n\ngit add a.txt",
		"GIT_DIR=elsewhere git commit -m change",
	} {
		if got := ClassifyRuntimeShell(command, checkout, &scope, true); got != DenyCommit {
			t.Errorf("runtime verdict for %q = %v, want deny commit", command, got)
		}
		if got := Classify(command, checkout, scope); got != Ask {
			t.Errorf("Codex verdict for %q = %v, want ask", command, got)
		}
	}
	for _, command := range []string{"git push origin HEAD", "make 'git add file'", "git log -- commit"} {
		if got := ClassifyRuntimeShell(command, checkout, nil, true); got != Ask {
			t.Errorf("runtime verdict for %q = %v, want ask", command, got)
		}
	}
}
