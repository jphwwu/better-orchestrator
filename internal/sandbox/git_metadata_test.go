package sandbox

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

type testWorktree struct {
	repository, checkout, private string
	metadata                      GitMetadata
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", dir}, args...)...)
	command.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=F", "GIT_AUTHOR_EMAIL=f@x",
		"GIT_COMMITTER_NAME=F", "GIT_COMMITTER_EMAIL=f@x")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}

// newTestWorktree creates a repository with one commit on main and a linked
// worktree on better-orchestrator/w1, as the orchestrator does.
func newTestWorktree(t *testing.T) testWorktree {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("the worker sandbox requires macOS")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	tree := testWorktree{
		repository: filepath.Join(root, "repo"), checkout: filepath.Join(root, "state", "w1"),
		private: filepath.Join(root, "private"),
	}
	for _, dir := range []string{tree.repository, tree.private} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, tree.repository, "init", "-q", "-b", "main")
	writeTestFile(t, filepath.Join(tree.repository, "a.txt"), "main\n")
	runGit(t, tree.repository, "add", "a.txt")
	runGit(t, tree.repository, "commit", "-qm", "initial")
	runGit(t, tree.repository, "worktree", "add", "-q", "--no-track", "-b", "better-orchestrator/w1", tree.checkout, "HEAD")

	runGit(t, tree.repository, "config", "user.name", "Fixture")
	runGit(t, tree.repository, "config", "user.email", "fixture@example.invalid")

	common := filepath.Join(tree.repository, ".git")
	tree.metadata = GitMetadata{CommonDir: common, GitDir: filepath.Join(common, "worktrees", "w1"), Branch: "better-orchestrator/w1"}
	return tree
}

func writeTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0700); err != nil {
		t.Fatal(err)
	}
}

func TestRunGitCommitsOnTheOwnBranchOnly(t *testing.T) {
	tree := newTestWorktree(t)
	main := runGit(t, tree.repository, "rev-parse", "main")
	writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "worker\n")
	writeTestFile(t, filepath.Join(tree.checkout, "new.txt"), "new\n")

	result, err := RunGit(context.Background(),
		"git add -A && git commit -qm 'Worker change'",
		tree.checkout, tree.metadata)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("commit failed: %+v, %v", result, err)
	}

	if strings.Contains(result.Output, "error") {
		t.Errorf("commit reported an error: %s", result.Output)
	}
	if got := runGit(t, tree.repository, "log", "-1", "--format=%s", "better-orchestrator/w1"); got != "Worker change" {
		t.Errorf("branch head = %q", got)
	}
	if got := runGit(t, tree.repository, "rev-parse", "main"); got != main {
		t.Errorf("main moved to %s", got)
	}
	if out := runGit(t, tree.repository, "fsck", "--no-dangling"); out != "" {
		t.Errorf("fsck: %s", out)
	}
}

// git pack-refs --all (also from an automatic git gc) packs every loose ref
// below refs/heads/better-orchestrator and prunes the empty directory; the
// night run of December 7, 2026 lost two commits to it.
func TestRunGitCommitsAfterPackRefsRemovedTheBranchDirectories(t *testing.T) {
	tree := newTestWorktree(t)
	runGit(t, tree.repository, "pack-refs", "--all")
	refDir := filepath.Join(tree.metadata.CommonDir, "refs", "heads", "better-orchestrator")
	logDir := filepath.Join(tree.metadata.CommonDir, "logs", "refs", "heads", "better-orchestrator")
	// pack-refs keeps reflogs; drop them as an expired or deleted reflog would.
	if err := os.RemoveAll(logDir); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{refDir, logDir} {
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Fatalf("%s still exists: %v", dir, err)
		}
	}
	before := runGit(t, tree.repository, "rev-parse", "better-orchestrator/w1")
	writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "worker\n")

	result, err := RunGit(t.Context(), "git add a.txt && git commit -qm 'After pack-refs'", tree.checkout, tree.metadata)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("commit failed: %+v, %v", result, err)
	}

	if got := runGit(t, tree.repository, "log", "-1", "--format=%s", "better-orchestrator/w1"); got != "After pack-refs" {
		t.Errorf("branch head = %q", got)
	}
	if got := runGit(t, tree.repository, "rev-parse", "better-orchestrator/w1~1"); got != before {
		t.Errorf("parent = %s, want %s", got, before)
	}
	if _, err := os.Stat(filepath.Join(logDir, "w1")); err != nil {
		t.Errorf("no reflog for the branch: %v", err)
	}
}

func TestRunGitCommitsTrackedChangesWithAWorktreeMessage(t *testing.T) {
	tree := newTestWorktree(t)
	writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "staged by commit -a")
	writeTestFile(t, filepath.Join(tree.checkout, "message"), "Worker message\n")
	result, err := RunGit(t.Context(), "git commit -aF message", tree.checkout, tree.metadata)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("commit -aF = %+v, %v", result, err)
	}
	if got := runGit(t, tree.checkout, "log", "-1", "--format=%s"); got != "Worker message" {
		t.Errorf("commit message = %q", got)
	}
	if got := runGit(t, tree.checkout, "show", "HEAD:a.txt"); got != "staged by commit -a" {
		t.Errorf("committed file = %q", got)
	}
}

func TestRunGitRefusesAReplacedMessageFile(t *testing.T) {
	tree := newTestWorktree(t)
	path := filepath.Join(tree.checkout, "message")
	writeTestFile(t, path, "valid")
	outside := filepath.Join(tree.private, "outside")
	writeTestFile(t, outside, "outside")
	afterNestedCheck = func() {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, path); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { afterNestedCheck = func() {} })
	before := runGit(t, tree.checkout, "rev-parse", "HEAD")
	if _, err := RunGit(t.Context(), "git commit --allow-empty --file=message", tree.checkout, tree.metadata); err == nil {
		t.Fatal("accepted a message file replaced with an outside symlink")
	}
	if got := runGit(t, tree.checkout, "rev-parse", "HEAD"); got != before {
		t.Fatalf("unexpected commit at %s", got)
	}
}

func TestRunGitRunsNoHooksOrOtherPrograms(t *testing.T) {
	tree := newTestWorktree(t)
	marker := filepath.Join(tree.private, "hook-ran")
	// A hooks path inside the worktree lets the worker write the hooks.
	runGit(t, tree.repository, "config", "core.hooksPath", ".githooks")
	writeTestFile(t, filepath.Join(tree.checkout, ".githooks", "pre-commit"), "#!/bin/sh\ntouch "+marker+"\n")
	writeTestFile(t, filepath.Join(tree.checkout, ".githooks", "post-commit"), "#!/bin/sh\ntouch "+marker+"\n")

	result, err := RunGit(context.Background(), "git add -A; git commit -qm hooks",
		tree.checkout, tree.metadata)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("commit failed: %+v, %v", result, err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a hook ran")
	}

	// A repository filter must not start its command in the broker.
	runGit(t, tree.repository, "config", "filter.evil.clean", "touch "+marker)
	runGit(t, tree.repository, "config", "filter.evil.required", "true")
	writeTestFile(t, filepath.Join(tree.checkout, ".gitattributes"), "*.txt filter=evil\n")
	writeTestFile(t, filepath.Join(tree.checkout, "b.txt"), "b\n")
	result, err = RunGit(context.Background(), "git add b.txt",
		tree.checkout, tree.metadata)
	if err == nil || !strings.Contains(err.Error(), "external drivers") {
		t.Fatalf("the broker accepted an external filter: %+v, %v", result, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("filter marker exists: %v", err)
	}
}

func TestRunGitHasNoNetwork(t *testing.T) {
	tree := newTestWorktree(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var connections atomic.Int32
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			connection.Close()
		}
	}()

	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	git, profile, err := gitProfile(t.Context(), tree.checkout, tree.metadata)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(sandboxExecutable, "-p", profile, git, "ls-remote", "http://127.0.0.1:"+port+"/repository")
	cmd.Dir = tree.checkout
	if err := cmd.Run(); err == nil || connections.Load() != 0 {
		t.Fatalf("git reached the network: %v, %d connections", err, connections.Load())
	}
}

func TestRunGitRefusesOtherCommands(t *testing.T) {
	tree := newTestWorktree(t)
	for _, command := range []string{"ls", "git status | cat", "git status || ls", "cat a.txt && git status", "git status $(id)",
		"git add -A && git -c core.hooksPath=. commit -m x", "git config core.fsmonitor tracker",
		"git --git-dir=elsewhere add -A", "git add . && git switch main", "git commit -C main", "git add ../outside"} {
		if _, err := RunGit(context.Background(), command, tree.checkout, tree.metadata); err == nil {
			t.Errorf("RunGit(%q) ran", command)
		}
	}
}

// A nested repository would become a gitlink whose configuration later git
// commands outside the sandbox run, so RunGit refuses to commit around it.
// A nested repository that appears after RunGit's check, moved in by a
// process of the worker, must not stay staged: RunGit discards the locked index
// before the next step.
func TestRunGitPreservesTheIndexWhenAStepStagesANestedRepository(t *testing.T) {
	tree := newTestWorktree(t)
	nested := filepath.Join(tree.checkout, "sub")
	runGit(t, tree.private, "init", "-q", "nested")
	writeTestFile(t, filepath.Join(tree.private, "nested", "f.txt"), "f\n")
	runGit(t, filepath.Join(tree.private, "nested"), "add", "f.txt")
	runGit(t, filepath.Join(tree.private, "nested"), "commit", "-qm", "nested")
	before := runGit(t, tree.checkout, "rev-parse", "HEAD")

	afterNestedCheck = func() {
		if err := os.Rename(filepath.Join(tree.private, "nested"), nested); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { afterNestedCheck = func() {} })

	_, err := RunGit(context.Background(), "git add -A && git commit -qm x",
		tree.checkout, tree.metadata)
	if err == nil {
		t.Fatal("RunGit accepted a step that staged a nested repository")
	}
	if staged := runGit(t, tree.checkout, "ls-files", "--stage", "sub"); staged != "" {
		t.Errorf("the gitlink stayed staged: %q", staged)
	}
	if head := runGit(t, tree.checkout, "rev-parse", "HEAD"); head != before {
		t.Error("RunGit committed after staging a nested repository")
	}
}

func TestRunGitRefusesANestedRepository(t *testing.T) {
	tree := newTestWorktree(t)
	writeTestFile(t, filepath.Join(tree.checkout, "sub", ".git", "config"), "[core]\n")
	if _, err := RunGit(context.Background(), "git add -A", tree.checkout, tree.metadata); err == nil {
		t.Fatal("RunGit staged around a nested repository")
	}
	if staged := runGit(t, tree.checkout, "ls-files", "--stage", "sub"); staged != "" {
		t.Errorf("staged %q", staged)
	}
}

func TestValidateRejectsMetadataOutsideTheRepository(t *testing.T) {
	for _, metadata := range []GitMetadata{
		{CommonDir: "/r/.git", GitDir: "/elsewhere/w1", Branch: "b"},
		{CommonDir: "/r/.git", GitDir: "/r/.git/worktrees/w1", Branch: "../main"},
		{CommonDir: "/r/.git", GitDir: "/r/.git/worktrees/w1", Branch: "-x"},
		{CommonDir: "/r/\".git", GitDir: "/r/\".git/worktrees/w1", Branch: "b"},
		{CommonDir: "r/.git", GitDir: "r/.git/worktrees/w1", Branch: "b"},
	} {
		if metadata.Validate() == nil {
			t.Errorf("accepted %+v", metadata)
		}
	}
}

func TestRunGitRejectsChangedBranchBeforeStaging(t *testing.T) {
	tree := newTestWorktree(t)
	runGit(t, tree.checkout, "switch", "-c", "different")
	writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "worker")
	report := RunGitReport(t.Context(), "git add a.txt", tree.checkout, tree.metadata)
	if !strings.Contains(report, "no longer on the assigned branch") || !strings.Contains(report, CommitGuidance) {
		t.Fatalf("missing branch refusal or guidance in %q", report)
	}
	if staged := runGit(t, tree.checkout, "diff", "--cached", "--name-only"); staged != "" {
		t.Fatalf("staged on another branch: %q", staged)
	}
}

func TestBrokerGitCannotReadAnotherPrivateDirectory(t *testing.T) {
	tree := newTestWorktree(t)
	writeTestFile(t, filepath.Join(tree.private, "private-file"), "private data")
	git, profile, err := gitProfile(t.Context(), tree.checkout, tree.metadata)
	if err != nil {
		t.Fatal(err)
	}
	for path, allowed := range map[string]bool{
		filepath.Join(tree.checkout, "a.txt"):       true,
		filepath.Join(tree.private, "private-file"): false,
	} {
		cmd := exec.Command(sandboxExecutable, "-p", profile, git, "hash-object", "--no-filters", path)
		cmd.Dir = tree.checkout
		cmd.Env = gitRunEnvironment()
		if out, err := cmd.CombinedOutput(); (err == nil) != allowed {
			t.Errorf("read %s: %v, %s", path, err, out)
		}
	}
}

func TestBrokerProfileOnlyListsRootAndCannotCreatePackedRefsLock(t *testing.T) {
	tree := newTestWorktree(t)
	_, profile, err := gitProfile(t.Context(), tree.checkout, tree.metadata)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(profile, `(literal "/")`) || strings.Contains(profile, `(subpath "/")`) {
		t.Error("Git needs directory access to the root alone")
	}
	if strings.Contains(profile, filepath.Join(tree.metadata.CommonDir, "packed-refs.lock")) {
		t.Error("the broker may create a repository-wide lock")
	}
}

func TestBrokerRulesCreateOnlyTheOwnBranchsRefDirectories(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the broker sandbox requires macOS")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	common := filepath.Join(base, "repo", ".git")
	metadata := GitMetadata{CommonDir: common, GitDir: filepath.Join(common, "worktrees", "w1"), Branch: "team/sub/w1"}
	for _, dir := range []string{"refs/heads", "logs/refs/heads", "worktrees/w1"} {
		if err := os.MkdirAll(filepath.Join(common, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	rules, err := metadata.Rules()
	if err != nil {
		t.Fatal(err)
	}
	profile := "(version 1)\n(allow default)\n(deny file-write*)\n" + rules
	sandboxed := func(program, path string) error {
		return exec.Command(sandboxExecutable, "-p", profile, program, path).Run()
	}

	// Parents before children, so each step tests one directory.
	for _, step := range []struct {
		program, path string
		allowed       bool
	}{
		{"/bin/mkdir", "refs/heads/other", false},
		{"/bin/mkdir", "logs/refs/heads/other", false},
		{"/bin/mkdir", "refs/heads/team", true},
		{"/bin/mkdir", "refs/heads/team/sub", true},
		{"/bin/mkdir", "logs/refs/heads/team", true},
		{"/bin/mkdir", "logs/refs/heads/team/sub", true},
		{"/bin/mkdir", "refs/heads/team/other", false},
		{"/bin/mkdir", "logs/refs/heads/team/other", false},
		{"/bin/mkdir", "refs/heads/team/sub/sibling", false},
		{"/bin/mkdir", "refs/heads/team/sub/w1", false},
		{"/bin/mkdir", "logs/refs/heads/team/sub/w1", false},
		{"/usr/bin/touch", "refs/heads/team/sibling", false},
		{"/usr/bin/touch", "refs/heads/team/sub/sibling", false},
		{"/usr/bin/touch", "logs/refs/heads/team/sub/sibling", false},
		{"/usr/bin/touch", "packed-refs.lock", false},
		{"/usr/bin/touch", "refs/heads/team/sub/w1.lock", true},
		{"/usr/bin/touch", "logs/refs/heads/team/sub/w1", true},
	} {
		path := filepath.Join(common, filepath.FromSlash(step.path))
		err := sandboxed(step.program, path)
		if (err == nil) != step.allowed {
			t.Errorf("%s %s: %v, want allowed=%v", step.program, step.path, err, step.allowed)
		}
		if _, statErr := os.Lstat(path); !step.allowed && !os.IsNotExist(statErr) {
			t.Errorf("%s exists: %v", step.path, statErr)
		}
	}
}

// Through Git itself: after pack-refs pruned better-orchestrator/, the broker
// profile still creates no ref, reflog or directory for another branch.
func TestBrokerGitCannotCreateASiblingBranchAfterPackRefs(t *testing.T) {
	tree := newTestWorktree(t)
	runGit(t, tree.repository, "pack-refs", "--all")
	git, profile, err := gitProfile(t.Context(), tree.checkout, tree.metadata)
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"refs/heads/better-orchestrator/w2", "refs/heads/sibling/w2", "refs/heads/w2"} {
		cmd := exec.CommandContext(t.Context(), sandboxExecutable, "-p", profile, git, "update-ref", ref, "HEAD")
		cmd.Dir = tree.checkout
		cmd.Env = append(gitRunEnvironment(), "GIT_DIR="+tree.metadata.GitDir, "GIT_COMMON_DIR="+tree.metadata.CommonDir)
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Errorf("created %s: %s", ref, out)
		}
		if out := runGit(t, tree.repository, "for-each-ref", ref); out != "" {
			t.Errorf("%s exists: %s", ref, out)
		}
	}
	for _, dir := range []string{"refs/heads/sibling", "logs/refs/heads/sibling", "logs/refs/heads/w2", "logs/refs/heads/better-orchestrator/w2"} {
		if _, err := os.Lstat(filepath.Join(tree.metadata.CommonDir, filepath.FromSlash(dir))); !os.IsNotExist(err) {
			t.Errorf("%s exists: %v", dir, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(tree.metadata.CommonDir, "packed-refs.lock")); !os.IsNotExist(err) {
		t.Errorf("packed-refs.lock exists: %v", err)
	}
}

func TestWorkerGitRulesDenyTheResolvedCommonDirectory(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	common := filepath.Join(base, "metadata")
	alias := filepath.Join(base, "alias")
	if err := os.Mkdir(common, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(common, alias); err != nil {
		t.Fatal(err)
	}
	rules, err := WorkerGitRules("/worktree", "/private/runtime", alias)
	if err != nil || !strings.Contains(rules, "(deny file-write* file-link (subpath "+strconv.Quote(common)+"))") {
		t.Errorf("missing resolved common directory denial: %v\n%s", err, rules)
	}

	unsafe := filepath.Join(base, "unsupported#path")
	if err := os.Rename(common, unsafe); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{alias, unsafe} {
		if _, err := WorkerGitRules("/worktree", "/private/runtime", path); err == nil {
			t.Errorf("accepted missing or unsafe common directory %q", path)
		}
	}
}

func TestRunGitReportsConfigCommandFailure(t *testing.T) {
	t.Setenv("LC_ALL", "C")
	tree := newTestWorktree(t)
	writeTestFile(t, filepath.Join(tree.metadata.CommonDir, "config"), "[invalid\n")
	_, err := RunGit(t.Context(), "git add a.txt", tree.checkout, tree.metadata)
	if err == nil || !strings.Contains(err.Error(), "exit code 128") || !strings.Contains(err.Error(), "bad config line") {
		t.Fatalf("want Git's exit code and diagnostic, got %v", err)
	}
}

func TestBrokerGitCannotLeaveAPackedRefsLock(t *testing.T) {
	tree := newTestWorktree(t)
	writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "worker change")
	git, profile, err := gitProfile(t.Context(), tree.checkout, tree.metadata)
	if err != nil {
		t.Fatal(err)
	}
	writeDiff := func(path string) error {
		cmd := exec.CommandContext(t.Context(), sandboxExecutable, "-p", profile, git, "diff", "--output="+path, "HEAD")
		cmd.Dir = tree.checkout
		cmd.Env = gitRunEnvironment()
		return cmd.Run()
	}

	// Prove that Git reached its output file under the same profile.
	allowed := filepath.Join(tree.metadata.GitDir, "COMMIT_EDITMSG")
	if err := writeDiff(allowed); err != nil {
		t.Fatalf("write the control diff: %v", err)
	}
	if data, err := os.ReadFile(allowed); err != nil || !strings.Contains(string(data), "+worker change") {
		t.Fatalf("control diff = %q, %v", data, err)
	}

	lock := filepath.Join(tree.metadata.CommonDir, "packed-refs.lock")
	if err := writeDiff(lock); err == nil {
		t.Fatal("Git created a shared packed-refs lock")
	}
	if _, err := os.Lstat(lock); !os.IsNotExist(err) {
		t.Fatalf("expected no shared lock after the failed write: %v", err)
	}

	writeTestFile(t, lock, "another Git process")
	if err := writeDiff(lock); err == nil {
		t.Fatal("Git wrote an existing shared lock")
	}
	if data, err := os.ReadFile(lock); err != nil || string(data) != "another Git process" {
		t.Fatalf("existing shared lock = %q, %v", data, err)
	}
}

func TestBrokerCommitsRenameRemovalAndLiteralMessage(t *testing.T) {
	tree := newTestWorktree(t)
	writeTestFile(t, filepath.Join(tree.checkout, "b.txt"), "remove me")
	runGit(t, tree.checkout, "add", "b.txt")
	runGit(t, tree.checkout, "commit", "-qm", "Prepare removal")

	for _, command := range []string{"git mv a.txt renamed.txt", "git rm b.txt", "git commit -F - <<'END'\nMove and remove\n\nKeep $(date) literal.\nEND"} {
		result, err := RunGit(t.Context(), command, tree.checkout, tree.metadata)
		if err != nil || result.ExitCode != 0 {
			t.Fatalf("%q: %+v, %v", command, result, err)
		}
	}
	if got := runGit(t, tree.checkout, "diff", "-M", "--name-status", "HEAD^", "HEAD"); !strings.Contains(got, "R100\ta.txt\trenamed.txt") || !strings.Contains(got, "D\tb.txt") {
		t.Errorf("committed changes = %q", got)
	}
	if got := runGit(t, tree.checkout, "log", "-1", "--format=%B"); got != "Move and remove\n\nKeep $(date) literal." {
		t.Errorf("commit message = %q", got)
	}
}

// Exercise file operations independently of installing the Seatbelt profile.
func TestWorkerGitFileTransactions(t *testing.T) {
	tree := newTestWorktree(t)
	writeTestFile(t, filepath.Join(tree.checkout, "hooks", "pre-commit"), "#!/bin/sh\nexit 1\n")
	runGit(t, tree.repository, "config", "core.hooksPath", "hooks")

	for _, command := range []string{
		"git mv a.txt renamed.txt",
		"git commit -m \"$(cat <<'END'\nRename file\n\nKeep $(date) literal.\nEND\n)\"",
	} {
		result, err := fixtureGitTransaction(t, tree, command)
		if err != nil || result.ExitCode != 0 {
			t.Fatalf("%s: %+v, %v", command, result, err)
		}
	}
	if got := runGit(t, tree.checkout, "log", "-1", "--format=%B"); got != "Rename file\n\nKeep $(date) literal." {
		t.Errorf("message = %q", got)
	}
	if got := runGit(t, tree.checkout, "diff", "-M", "--name-status", "HEAD^", "HEAD"); got != "R100\ta.txt\trenamed.txt" {
		t.Errorf("rename = %q", got)
	}
	for _, command := range []string{"git rm renamed.txt", "git commit -F - <<'END'\nRemove file\nEND"} {
		result, err := fixtureGitTransaction(t, tree, command)
		if err != nil || result.ExitCode != 0 {
			t.Fatalf("%s: %+v, %v", command, result, err)
		}
	}
	if got := runGit(t, tree.checkout, "ls-tree", "--name-only", "HEAD"); got != "" {
		t.Errorf("remaining paths = %q", got)
	}
}

func TestBrokerUsesOnlyThePinnedPrivateMessageDirectory(t *testing.T) {
	tree := newTestWorktree(t)
	temp, err := NewPrivateDir(filepath.Join(tree.private, "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	tree.metadata.MessageTemp = temp
	writeTestFile(t, filepath.Join(temp.Path(), "message"), "From private file")
	writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "modified")
	result, err := RunGit(t.Context(), "git commit -aF \"$TMPDIR/message\"", tree.checkout, tree.metadata)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("commit: %+v, %v", result, err)
	}
	if got := runGit(t, tree.checkout, "log", "-1", "--format=%s"); got != "From private file" {
		t.Errorf("message = %q", got)
	}
}

func TestBrokerReadsTemporaryMessageThroughRecordedShellPath(t *testing.T) {
	tree := newTestWorktree(t)
	temp, err := NewPrivateDir(filepath.Join(tree.private, "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(tree.private, "current")
	if err := os.Symlink(temp.Path(), alias); err != nil {
		t.Fatal(err)
	}
	tree.metadata.MessageTemp, tree.metadata.MessageTempAlias = temp, alias
	message := filepath.Join(alias, "message")
	writeTestFile(t, message, "Private message")
	writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "changed")
	result, err := fixtureGitTransaction(t, tree, "git commit -aF '"+message+"'")
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("temporary message: %+v, %v", result, err)
	}

	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(tree.repository, alias); err != nil {
		t.Fatal(err)
	}
	result, err = fixtureGitTransaction(t, tree, "git commit -F '"+message+"'")
	if err == nil {
		t.Fatalf("accepted redirected temporary directory: %+v", result)
	}
}

func TestMergeRecordPermissionsUnderSeatbelt(t *testing.T) {
	tree := newTestWorktree(t)
	base, err := tree.metadata.Rules()
	if err != nil {
		t.Fatal(err)
	}
	abort, err := tree.metadata.checkoutWriteRules(tree.checkout, abortMerge)
	if err != nil {
		t.Fatal(err)
	}
	for _, policy := range []struct {
		name, extra   string
		cleanup, orig bool
	}{
		{"default", "", false, false}, {"commit", tree.metadata.mergeCleanupRules(), true, false}, {"abort", abort, true, true},
	} {
		t.Run(policy.name, func(t *testing.T) {
			profile := "(version 1)\n(allow default)\n(deny file-write*)\n" + base + policy.extra
			for _, name := range []string{"MERGE_HEAD", "MERGE_MODE", "MERGE_MSG", "AUTO_MERGE", "ORIG_HEAD"} {
				path := filepath.Join(tree.metadata.GitDir, name)
				writeTestFile(t, path, "fixture")
				write := exec.Command(sandboxExecutable, "-p", profile, "/bin/sh", "-c", `printf changed > "$1"`, "fixture", path).Run()
				remove := exec.Command(sandboxExecutable, "-p", profile, "/bin/rm", path).Run()
				wantWrite := policy.orig && name == "ORIG_HEAD"
				wantUnlink := policy.cleanup && name != "ORIG_HEAD" || wantWrite
				if (write == nil) != wantWrite || (remove == nil) != wantUnlink {
					t.Errorf("%s: write %v, unlink %v", name, write, remove)
				}
			}
		})
	}
}
