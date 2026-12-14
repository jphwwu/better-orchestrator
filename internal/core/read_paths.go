package core

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// resolveReadPaths resolves the read_paths of a worker start to absolute
// directories without symbolic links, in order and without duplicates. It
// fails on the first path that does not resolve to a directory, that a
// refusal rule covers or whose links fail the same location rules; the error
// names the path and the rule. repository is the worker's repository, or ""
// when a preview names none.
func (s *Service) resolveReadPaths(paths []string, repository string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	rules, err := s.readPathRules(repository)
	if err != nil {
		return nil, err
	}

	var resolved []string
	for _, path := range paths {
		directory, err := rules.resolve(path)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(resolved, directory) {
			resolved = append(resolved, directory)
		}
	}
	for _, directory := range resolved {
		if err := rules.checkLinks(directory, resolved); err != nil {
			return nil, err
		}
	}
	return resolved, nil
}

// readDirectories are the directories outside the checkout a worker's
// runtime grants it read access to: the diff snapshot of a worker started
// with diff_base, and each read path that still resolves to itself, passes
// the refusal rules and contains only links to permitted targets. A read path that
// changed after the worker started, for example by a link a git pull
// brought in, is left out and logged.
func (s *Service) readDirectories(w Worker) []string {
	directories, err := s.checkedReadDirectories(w)
	if err != nil {
		log.Printf("worker %s opens without refused read paths: %v", w.ID, err)
	}

	return directories
}

// checkedReadDirectories reports refused paths to callers that require every
// read path, such as a reviewer that needs the writer's context.
func (s *Service) checkedReadDirectories(w Worker) ([]string, error) {
	var directories []string
	if w.DiffBase != nil && w.DiffBase.Snapshot != "" {
		directories = append(directories, w.DiffBase.Snapshot)
	}
	if len(w.ReadPaths) == 0 {
		return directories, nil
	}

	rules, err := s.readPathRules(w.Repository)
	if err != nil {
		return directories, err
	}

	var refusals error
	var named []string
	for _, path := range w.ReadPaths {
		resolved, err := rules.resolve(path)
		if err == nil && resolved != path {
			err = fmt.Errorf("read path %q now resolves to %q", path, resolved)
		}
		if err != nil {
			refusals = errors.Join(refusals, err)
			continue
		}
		named = append(named, path)
	}
	for _, path := range named {
		if err := rules.checkLinks(path, named); err != nil {
			refusals = errors.Join(refusals, err)
			continue
		}
		directories = append(directories, path)
	}

	return directories, refusals
}

// readPathRules are the directories a read path must stay clear of. All are
// resolved without symbolic links.
type readPathRules struct {
	home string
	// state are the service's state directories: the session's, which
	// also holds the writing workers' worktrees, and the user state root
	// with the worker profiles.
	state []string
	// temporary are the temporary directories that hold the workers' runtime
	// and host sandbox directories.
	temporary []string
	// repository is the worker's repository, or "".
	repository string
}

func (s *Service) readPathRules(repository string) (readPathRules, error) {
	home, err := os.UserHomeDir()
	if err == nil {
		home, err = filepath.EvalSymlinks(home)
	}
	if err != nil {
		return readPathRules{}, fmt.Errorf("resolve the home directory to check read paths: %w", err)
	}

	rules := readPathRules{home: home}
	for _, dir := range s.stateDirectories() {
		rules.state = append(rules.state, resolvedIfPossible(dir))
	}
	for _, dir := range []string{os.TempDir(), "/tmp"} {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			rules.temporary = append(rules.temporary, resolved)
		}
	}
	if repository != "" {
		if absolute, err := filepath.Abs(repository); err == nil {
			rules.repository = resolvedIfPossible(absolute)
		}
	}
	return rules, nil
}

// SessionsDirectory is the directory below the user state root that holds
// the state directory of each private service.
const SessionsDirectory = "sessions"

// stateDirectories are the service's state directories as absolute paths:
// the session's, with the writing workers' worktrees, and the user state
// root, which holds every session's. Read paths must stay clear of them,
// and the worker profiles deny reading them (sandbox.SecretStores).
func (s *Service) stateDirectories() []string {
	var directories []string
	for _, dir := range []string{s.stateDir, s.workerProfilesDirectory} {
		if dir == "" {
			continue
		}
		if absolute, err := filepath.Abs(dir); err == nil && !slices.Contains(directories, absolute) {
			directories = append(directories, absolute)
		}
	}
	return directories
}

func resolvedIfPossible(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// resolve checks one read path and returns it resolved.
func (rules readPathRules) resolve(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("read path %q must be an absolute path", path)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("read path %q does not resolve to an existing directory: %w", path, errors.Unwrap(err))
	}
	named := fmt.Sprintf("read path %q", path)
	if resolved != filepath.Clean(path) {
		named = fmt.Sprintf("read path %q (resolves to %q)", path, resolved)
	}

	info, err := os.Stat(resolved)
	switch {
	case err != nil:
		return "", fmt.Errorf("%s: %w", named, err)
	case !info.IsDir():
		return "", fmt.Errorf("%s is not a directory", named)
	}
	if rule := rules.refusal(resolved); rule != "" {
		return "", fmt.Errorf("%s is refused: %s", named, rule)
	}
	return resolved, nil
}

// maxReadPathEntries bounds the entries checked for one read path.
const maxReadPathEntries = 100_000

// checkLinks validates what OpenCode can reach when it opens a link by name.
func (rules readPathRules) checkLinks(directory string, readPaths []string) error {
	// Walk each reachable directory once, including when links point back to
	// an ancestor or two directories link to each other.
	type linkedDirectory struct{ target, link string }
	pending := []linkedDirectory{{target: directory}}
	seen := map[string]bool{}
	entries := 0
	visit := func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("%q cannot be checked for links (%w); name a subdirectory that is readable throughout", path, err)
		}
		if entry.IsDir() {
			if seen[path] {
				return filepath.SkipDir
			}
			seen[path] = true
		}
		if entries++; entries > maxReadPathEntries {
			return fmt.Errorf("it has more than %d entries to check for links; name a subdirectory", maxReadPathEntries)
		}
		if entry.Type()&os.ModeSymlink == 0 {
			return nil
		}
		target, err := filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("link %q does not resolve: %w", path, err)
		}
		if target == directory || strings.HasPrefix(target, directory+"/") {
			return nil // the walk already covers the original read path
		}
		if rule := rules.refusal(target); rule != "" {
			return fmt.Errorf("link %q resolves to %q: %s", path, target, rule)
		}
		candidate := newCandidate(target)
		if candidate.within(rules.home) && !slices.ContainsFunc(readPaths, candidate.hasAncestor) {
			return fmt.Errorf("link %q resolves to %q under the home directory, outside the worker's named read paths", path, target)
		}
		info, err := os.Stat(target)
		if err != nil {
			return fmt.Errorf("link %q resolves to %q: %w", path, target, err)
		}
		if info.IsDir() {
			pending = append(pending, linkedDirectory{target: target, link: path})
		} else if !info.Mode().IsRegular() {
			return fmt.Errorf("link %q resolves to %q, which is not a regular file or directory", path, target)
		}
		return nil
	}
	for len(pending) > 0 {
		next := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if err := filepath.WalkDir(next.target, visit); err != nil {
			if next.link != "" {
				err = fmt.Errorf("through link %q: %w", next.link, err)
			}
			return fmt.Errorf("read path %q is refused: %w", directory, err)
		}
	}
	return nil
}

// firmlinkVolumes holds the system and data volumes. Their firmlinks give
// directories such as /Users a second name (/System/Volumes/Data/Users)
// that EvalSymlinks keeps, so no path below it can be a read path.
const firmlinkVolumes = "/System/Volumes"

// refusal names the rule that refuses the resolved path, or returns "".
func (rules readPathRules) refusal(path string) string {
	if !sandbox.ExpressiblePath(path) {
		return "it contains characters the sandbox rules cannot express"
	}
	if withinIgnoringCase(firmlinkVolumes, path) {
		return "it is in " + firmlinkVolumes + ", whose firmlinks give other directories a second name; name the directory by its usual path"
	}
	return rules.protectedOverlap(path)
}

// protectedOverlap names the rule for a protected directory the path is in
// or contains, or returns "". Each rule compares names, ignoring case as
// macOS file systems do by default, and file identities, which also catch
// a second name of the same directory.
func (rules readPathRules) protectedOverlap(path string) string {
	candidate := newCandidate(path)

	home := rules.home
	if candidate.contains(home) {
		return "it is the home directory, a parent of it or the root directory"
	}
	if dot := candidate.childOf(home, func(name string) bool { return strings.HasPrefix(name, ".") }); dot != "" {
		return "it is in the dot directory ~/" + dot + " directly under the home directory, which holds credentials and configuration"
	}
	keychains := filepath.Join(home, "Library", "Keychains")
	if candidate.within(keychains) || candidate.contains(keychains) {
		return "it is in or contains ~/Library/Keychains"
	}
	prefix := strings.ToLower(sandbox.RuntimeDirectoryPrefix)
	for _, temporary := range rules.temporary {
		if candidate.contains(temporary) {
			return "it contains the temporary directory " + temporary + ", which holds the workers' runtime directories"
		}
		if candidate.childOf(temporary, func(name string) bool { return strings.HasPrefix(strings.ToLower(name), prefix) }) != "" {
			return "it is in a worker's runtime directory"
		}
	}
	for _, state := range rules.state {
		if candidate.within(state) || candidate.contains(state) {
			return "it overlaps the service's state directory " + state + ", which holds the workers' own state and the writing workers' worktrees"
		}
	}
	if rules.repository != "" && candidate.contains(rules.repository) {
		return "it contains the worker's repository " + rules.repository + "; name a directory beside the repository"
	}
	return ""
}

// readPathCandidate is a resolved read path with the identities of it and
// its ancestors, nearest first.
type readPathCandidate struct {
	path      string
	ancestors []identifiedPath
}

type identifiedPath struct {
	path string
	info os.FileInfo
}

func newCandidate(path string) readPathCandidate {
	return readPathCandidate{path: path, ancestors: identities(path)}
}

// identities are path and its ancestors up to the root, nearest first, with
// their file information. Ancestors that cannot be stat'ed are skipped.
func identities(path string) []identifiedPath {
	var found []identifiedPath
	for current := filepath.Clean(path); ; current = filepath.Dir(current) {
		if info, err := os.Stat(current); err == nil {
			found = append(found, identifiedPath{current, info})
		}
		if current == filepath.Dir(current) {
			return found
		}
	}
}

// within reports whether the candidate is target or below it.
func (c readPathCandidate) within(target string) bool {
	if withinIgnoringCase(target, c.path) {
		return true
	}
	return c.hasAncestor(target)
}

// Grant access by file identity so different case works on a case-insensitive
// volume and never grants a second directory on a case-sensitive one.
func (c readPathCandidate) hasAncestor(target string) bool {
	info, err := os.Stat(target)
	if err != nil {
		return false
	}
	for _, ancestor := range c.ancestors {
		if os.SameFile(ancestor.info, info) {
			return true
		}
	}
	return false
}

// contains reports whether target is the candidate or below it.
func (c readPathCandidate) contains(target string) bool {
	if withinIgnoringCase(c.path, target) {
		return true
	}
	if len(c.ancestors) == 0 || c.ancestors[0].path != filepath.Clean(c.path) {
		return false
	}
	for _, ancestor := range identities(target) {
		if os.SameFile(c.ancestors[0].info, ancestor.info) {
			return true
		}
	}
	return false
}

// childOf returns the name of the directory directly below parent that holds
// the candidate, if that name matches; otherwise "".
func (c readPathCandidate) childOf(parent string, matches func(name string) bool) string {
	if relative, ok := belowIgnoringCase(parent, c.path); ok {
		first, _, _ := strings.Cut(relative, "/")
		if matches(first) {
			return first
		}
	}
	parentInfo, err := os.Stat(parent)
	if err != nil {
		return ""
	}
	for i := 0; i+1 < len(c.ancestors); i++ {
		child, above := c.ancestors[i], c.ancestors[i+1]
		if above.path == filepath.Dir(child.path) && os.SameFile(above.info, parentInfo) && matches(filepath.Base(child.path)) {
			return filepath.Base(child.path)
		}
	}
	return ""
}

// withinIgnoringCase reports whether path is parent or below it, ignoring case.
func withinIgnoringCase(parent, path string) bool {
	parent, path = strings.ToLower(parent), strings.ToLower(path)
	return parent == "/" || path == parent || strings.HasPrefix(path, parent+"/")
}

// belowIgnoringCase returns path relative to parent if path is strictly below it,
// ignoring case. The relative path keeps the case of path.
func belowIgnoringCase(parent, path string) (string, bool) {
	if !withinIgnoringCase(parent, path) || strings.EqualFold(parent, path) {
		return "", false
	}
	return path[len(strings.TrimSuffix(parent, "/"))+1:], true
}
