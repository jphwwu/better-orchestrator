package sandbox

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

// GitWritePolicy records worker-specific inputs permitted by the Git broker.
type GitWritePolicy struct {
	MergeBase        string     // the selected ref, the recorded source branch, or a pinned commit
	MessageTempAlias string     // optional service-owned TMPDIR link (Codex)
	MessageTemp      PrivateDir // the private temporary directory of worker shell commands
	// KeepAgentSettings keeps Git from removing the directories
	// AgentSettingsDirectories names when a merge or its abort empties them.
	// Copilot's sandbox protects a directory only while it exists.
	KeepAgentSettings bool
}

// GitMetadata locates the shared Git data a worker's own-branch commits
// write. All paths are absolute with symbolic links resolved.
type GitMetadata struct {
	GitWritePolicy
	// CommonDir is the repository's shared Git directory.
	CommonDir string
	// GitDir is the worktree's private directory, CommonDir/worktrees/<name>.
	GitDir string
	// Branch is the worker's branch without "refs/heads/".
	Branch string
	// NoCommit is the worker's option commit: never. RunGit refuses every
	// command of a line that commits and still stages. WorktreeMetadata
	// does not set it; the runtime sets it on the verified metadata.
	NoCommit bool
	// WIPRequest is the ID of the request whose partial work CommitWIP saves.
	// The broker records it with the commit, before the branch moves.
	WIPRequest string
}

var (
	safeBranch = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]*$`)
	// SBPL strings and regular expressions are written without escapes
	// below, so a path may only contain these characters.
	safePath = regexp.MustCompile(`^/[A-Za-z0-9_./ @+,~-]*$`)
)

// WorktreeMetadata returns the Git metadata of the linked worktree at
// checkout. The worktree's .git file must point at gitDir, which must be
// commonDir/worktrees/<name>.
func WorktreeMetadata(checkout, commonDir, gitDir, branch string) (GitMetadata, error) {
	if commonDir == "" || gitDir == "" || branch == "" {
		return GitMetadata{}, errors.New("the worktree's Git metadata is not recorded")
	}

	resolve := func(path string) string {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return ""
		}
		return resolved
	}
	metadata := GitMetadata{CommonDir: resolve(commonDir), GitDir: resolve(gitDir), Branch: branch}
	if err := metadata.Validate(); err != nil {
		return GitMetadata{}, err
	}

	file, err := os.OpenFile(filepath.Join(checkout, ".git"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return GitMetadata{}, fmt.Errorf("open the worktree's .git file: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return GitMetadata{}, errors.New("the worktree's .git pointer must be a regular file")
	}
	pointer, err := io.ReadAll(io.LimitReader(file, 8192))
	if err != nil {
		return GitMetadata{}, fmt.Errorf("read the worktree's .git file: %w", err)
	}
	target, found := strings.CutPrefix(strings.TrimSpace(string(pointer)), "gitdir: ")
	if found && !filepath.IsAbs(target) {
		target = filepath.Join(checkout, target)
	}
	if !found || resolve(target) != metadata.GitDir {
		return GitMetadata{}, errors.New("the worktree's .git file does not point at its recorded Git directory")
	}

	return metadata, nil
}

// Validate reports whether the metadata describes a linked worktree of the
// repository and paths the sandbox rules can express.
func (m GitMetadata) Validate() error {
	switch {
	case !filepath.IsAbs(m.CommonDir) || !filepath.IsAbs(m.GitDir):
		return errors.New("Git metadata paths must be absolute")
	case filepath.Dir(m.GitDir) != filepath.Join(m.CommonDir, "worktrees"):
		return errors.New("the worktree's Git directory is not inside the repository's worktrees directory")
	case !safePath.MatchString(m.CommonDir) || !safePath.MatchString(m.GitDir):
		return errors.New("the Git directory path contains characters the sandbox rules cannot express")
	case !safeBranch.MatchString(m.Branch) || strings.Contains(m.Branch, "..") ||
		strings.HasSuffix(m.Branch, ".lock") || strings.HasSuffix(m.Branch, "/") || strings.Contains(m.Branch, "//"):
		return fmt.Errorf("branch %q cannot be expressed in the sandbox rules", m.Branch)
	}
	return nil
}

// Rules grants the broker's Git process its worktree index, own ref and
// reflogs, Git locks and loose object creation. Worker profiles never use it.
//
// It may also create the directories between refs/heads and the branch's
// ref, and between logs/refs/heads and its reflog: for the branch
// better-orchestrator/worker_X these are refs/heads/better-orchestrator and
// logs/refs/heads/better-orchestrator. git pack-refs --all, also from an
// automatic git gc, prunes them once every loose ref below is packed. No other
// directory, no other branch's ref or reflog and no packed-refs.lock.
func (m GitMetadata) Rules() (string, error) {
	if err := m.Validate(); err != nil {
		return "", err
	}

	literal := func(path string) string { return "(literal " + strconv.Quote(path) + ")" }
	var files []string
	for _, name := range []string{brokerIndex, brokerIndex + ".lock", "HEAD.lock", "COMMIT_EDITMSG", filepath.Join("logs", "HEAD")} {
		files = append(files, literal(filepath.Join(m.GitDir, name)))
	}
	refs := filepath.Join(m.CommonDir, "refs", "heads")
	reflogs := filepath.Join(m.CommonDir, "logs", "refs", "heads")
	ref := filepath.Join(refs, filepath.FromSlash(m.Branch))
	reflog := filepath.Join(reflogs, filepath.FromSlash(m.Branch))
	files = append(files, literal(ref), literal(ref+".lock"), literal(reflog))

	// Validate rejects ".." and absolute branches, so both walks end at their base.
	var dirs []string
	for _, leaf := range []struct{ base, path string }{{refs, ref}, {reflogs, reflog}} {
		for dir := filepath.Dir(leaf.path); dir != leaf.base; dir = filepath.Dir(dir) {
			dirs = append(dirs, literal(dir))
		}
	}

	var refDirs string
	if len(dirs) > 0 {
		refDirs = "(allow file-write-create (require-all (vnode-type DIRECTORY) (require-any " + strings.Join(dirs, " ") + ")))\n"
	}
	return "(allow file-write* (require-all (vnode-type REGULAR-FILE) (require-any " + strings.Join(files, " ") + ")))\n" +
		refDirs +
		m.objectRules(), nil
}

func (m GitMetadata) worktreeFileRule(operation, name string) string {
	return "(allow " + operation + " (require-all (vnode-type REGULAR-FILE) (literal " + strconv.Quote(filepath.Join(m.GitDir, name)) + ")))\n"
}

// Git unlinks these files when completing or aborting a merge. Its ref
// transaction acquires a lock while deleting AUTO_MERGE.
func (m GitMetadata) mergeCleanupRules() string {
	rules := m.worktreeFileRule("file-write*", "AUTO_MERGE.lock")
	for _, name := range []string{"AUTO_MERGE", "MERGE_HEAD", "MERGE_MODE", "MERGE_MSG"} {
		rules += m.worktreeFileRule("file-write-unlink", name)
	}
	return rules
}

func (m GitMetadata) objectRules() string {
	hexDigit := "[0-9a-f]"
	objectName := strings.Repeat(hexDigit, 38) + "(" + strings.Repeat(hexDigit, 24) + ")?"
	objects := regexPath(filepath.Join(m.CommonDir, "objects")) + "/[0-9a-f][0-9a-f]"
	return `(allow file-write-create (require-all (vnode-type DIRECTORY) (regex #"^` + objects + `$")))` + "\n" +
		`(allow file-write-create (require-all (vnode-type REGULAR-FILE) (regex #"^` + objects + "/" + objectName + `$")))` + "\n" +
		`(allow file-write* (require-all (vnode-type REGULAR-FILE) (regex #"^` + objects + `/tmp_obj_[A-Za-z0-9]+$")))` + "\n"
}

// AgentSettingsDirectories are the directories at the root of a worktree that
// no worker may write, in any letter case (agentSettingsRules).
var AgentSettingsDirectories = []string{".codex", ".agents"}

// agentSettingsPattern matches those directories and, with a path or an end
// after it, everything below them.
func agentSettingsPattern(checkout string) string {
	return "^" + regexPath(checkout) + "/[.]([cC][oO][dD][eE][xX]|[aA][gG][eE][nN][tT]([sS]|\u017f))"
}

// agentSettingsRules keep a worker from writing the .codex and .agents
// directories at the root of its worktree. Codex starts the MCP servers and
// hooks configured there outside of any sandbox once the folder is trusted,
// and protects the same names from its own workers. file-link covers a second
// name for an existing file, through which it could be changed. The patterns
// spell out every letter case, which the file system does not distinguish;
// \u017f is the long s, which it takes for an s.
func agentSettingsRules(checkout string) string {
	return `(deny file-write* file-link (regex #"` + agentSettingsPattern(checkout) + `(/|$)"))` + "\n"
}

// WorkerGitRules protects the worktree root and its Git pointer, including
// nested repositories. A hard link out of the common directory would expose
// the same inode through a writable worktree name.
func WorkerGitRules(checkout, private, common string) (string, error) {
	if !safePath.MatchString(checkout) {
		return "", errors.New("the worktree path contains characters the sandbox rules cannot express")
	}

	// Only worker-owned trees may supply hard links. Otherwise a file
	// protected in the runtime could enter the broker's readable worktree.
	rules := "(deny file-link (require-not (require-any (subpath " + strconv.Quote(checkout) +
		") (subpath " + strconv.Quote(private) + "))))\n" +
		"(deny file-write-unlink (literal " + strconv.Quote(checkout) + "))\n" +
		"(deny file-write* file-link (literal " + strconv.Quote(filepath.Join(checkout, ".git")) + "))\n" +
		`(deny file-write* (regex #"^` + regexPath(checkout) + `/.+/[.][gG][iI][tT](/|$)"))` + "\n" +
		agentSettingsRules(checkout)
	if common != "" {
		resolved, err := filepath.EvalSymlinks(common)
		if err != nil {
			return "", fmt.Errorf("resolve the shared Git directory: %w", err)
		}
		if !safePath.MatchString(resolved) {
			return "", errors.New("the shared Git directory path cannot be expressed in the sandbox rules")
		}
		rules += "(deny file-write* file-link (subpath " + strconv.Quote(resolved) + "))\n"
	}
	return rules, nil
}

// Limit Git's checkout edits to the same files a writer may edit. Keep the
// root, the worktree pointer and nested Git metadata protected. A merge of
// the base and its abort may write agent settings, which are then the
// repository's own.
func (m GitMetadata) checkoutWriteRules(checkout string, kind brokerStepKind) (string, error) {
	if !safePath.MatchString(checkout) {
		return "", errors.New("invalid worktree path")
	}
	rules := "(allow file-write* (subpath " + strconv.Quote(checkout) + "))\n" +
		"(deny file-write-unlink (literal " + strconv.Quote(checkout) + "))\n" +
		"(deny file-write* (regex #\"^" + regexPath(checkout) + "/(.+/)?[.][gG][iI][tT](/|$)\"))\n"
	if m.KeepAgentSettings && (kind == mergeBase || kind == abortMerge) {
		rules += `(deny file-write-unlink (regex #"` + agentSettingsPattern(checkout) + `$"))` + "\n"
	}
	// Abort uses Git's reset machinery and its own-branch locks. Moving
	// paths and merging file contents need no branch or reflog writes.
	if kind == abortMerge {
		return rules + m.mergeCleanupRules() + m.worktreeFileRule("file-write*", "ORIG_HEAD.lock") + m.worktreeFileRule("file-write*", "ORIG_HEAD"), nil
	}
	rules += "(deny file-write* (subpath " + strconv.Quote(m.CommonDir) + "))\n"
	names := []string{brokerIndex, brokerIndex + ".lock"}
	if kind == mergeBase {
		rules += m.objectRules()
		names = append(names, "AUTO_MERGE", "AUTO_MERGE.lock")
	} else {
		rules += "(deny file-link)\n" + agentSettingsRules(checkout)
	}
	for _, name := range names {
		rules += "(allow file-write* (require-all (vnode-type REGULAR-FILE) (literal " +
			strconv.Quote(filepath.Join(m.GitDir, name)) + ")))\n"
	}
	return rules, nil
}

// regexPath writes a path that matches safePath as a regular expression.
func regexPath(path string) string {
	var escaped strings.Builder
	for _, r := range path {
		if strings.ContainsRune(".+", r) {
			escaped.WriteString("[" + string(r) + "]")
			continue
		}
		escaped.WriteRune(r)
	}
	return escaped.String()
}

// gitOverrides disable automatic helpers during worker Git commands: hooks
// (including a core.hooksPath inside the worktree), the fsmonitor, automatic
// garbage collection and maintenance, and submodules, whose configuration
// lives in directories the worker can write. They also stop a partial clone
// from fetching missing objects over the network.
var gitOverrides = []string{
	"core.hooksPath=/dev/null", "core.fsmonitor=false", "gc.auto=0", "maintenance.auto=false",
	"diff.ignoreSubmodules=all", "submodule.recurse=false", "fetch.recurseSubmodules=false",
}

// GitEnvironment returns the environment entries that apply gitOverrides to
// every git command of a worker, keeping configuration the user already
// passes in GIT_CONFIG_PARAMETERS. Command-line configuration outranks every
// configuration file.
func GitEnvironment() []string {
	return gitEnvironment(os.Getenv("GIT_CONFIG_PARAMETERS"))
}

// ScopedGitEnvironment applies the worker policy without inheriting user configuration variables.
func ScopedGitEnvironment() []string { return gitEnvironment("") }

func gitEnvironment(parameters string) []string {
	for _, override := range gitOverrides {
		parameters = strings.TrimSpace(parameters + " '" + override + "'")
	}
	return []string{"GIT_CONFIG_PARAMETERS=" + parameters, "GIT_NO_LAZY_FETCH=1", "GIT_PAGER=cat"}
}

// CacheEnvironment points temporary files and the Go build cache at the
// worker's private directory, which its sandbox lets it write. The user's
// own caches stay read-only.
func CacheEnvironment(private string) []string {
	return []string{
		"TMPDIR=" + private,
		"GOTMPDIR=" + private,
		"GOCACHE=" + filepath.Join(private, "go-build"),
		// xcrun, behind Apple's /usr/bin/git, keeps a lookup cache in
		// TMPDIR; it must not trust one the worker planted there.
		"xcrun_nocache=1",
	}
}
