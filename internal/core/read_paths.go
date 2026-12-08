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

// workerRuntimePrefix starts the names of the runtime and host sandbox
// directories the runtimes create for their workers in the temporary
// directories (better-orchestrator-claude-…, better-orchestrator-opencode-…).
const workerRuntimePrefix = "better-orchestrator-"

// resolveReadPaths resolves the read_paths of a worker start to absolute
// directories without symbolic links, in order and without duplicates. It
// fails on the first path that does not resolve to a directory or that a
// refusal rule covers; the error names the path and the rule.
func (s *Service) resolveReadPaths(paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	rules, err := s.readPathRules()
	if err != nil {
		return nil, err
	}

	var resolved []string
	for _, path := range paths {
		directory, err := rules.resolve(path)
		if err == nil {
			err = linksStayInside(directory)
		}
		if err != nil {
			return nil, err
		}
		if !slices.Contains(resolved, directory) {
			resolved = append(resolved, directory)
		}
	}
	return resolved, nil
}

// readDirectories are the directories outside the checkout a worker's
// runtime grants it read access to: the diff snapshot of a worker started
// with diff_base, and each read path that still resolves to itself and
// passes the refusal rules. A read path that was replaced, for example by a
// link into a refused directory, after the worker started is left out.
func (s *Service) readDirectories(w Worker) []string {
	var directories []string
	if w.DiffBase != nil && w.DiffBase.Snapshot != "" {
		directories = append(directories, w.DiffBase.Snapshot)
	}
	if len(w.ReadPaths) == 0 {
		return directories
	}

	rules, err := s.readPathRules()
	if err != nil {
		log.Printf("worker %s opens without its read paths: %v", w.ID, err)
		return directories
	}
	for _, path := range w.ReadPaths {
		resolved, err := rules.resolve(path)
		if err == nil && resolved != path {
			err = fmt.Errorf("read path %q now resolves to %q", path, resolved)
		}
		if err != nil {
			log.Printf("worker %s opens without a read path: %v", w.ID, err)
			continue
		}
		directories = append(directories, path)
	}
	return directories
}

// readPathRules are the directories a read path must stay clear of.
type readPathRules struct {
	home string
	// state are the service's state directories: the session's and the
	// user state root with the worker profiles.
	state []string
	// temporary are the temporary directories that hold the workers'
	// runtime and host sandbox directories.
	temporary []string
}

func (s *Service) readPathRules() (readPathRules, error) {
	home, err := os.UserHomeDir()
	if err == nil {
		home, err = filepath.EvalSymlinks(home)
	}
	if err != nil {
		return readPathRules{}, fmt.Errorf("resolve the home directory to check read paths: %w", err)
	}

	rules := readPathRules{home: home}
	for _, dir := range []string{s.stateDir, s.workerProfilesDirectory} {
		if dir == "" {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			dir = resolved
		}
		rules.state = append(rules.state, dir)
	}
	for _, dir := range []string{os.TempDir(), "/tmp"} {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			rules.temporary = append(rules.temporary, resolved)
		}
	}
	return rules, nil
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
	case !sandbox.ExpressiblePath(resolved):
		return "", fmt.Errorf("%s contains characters the sandbox rules cannot express", named)
	}
	if rule := rules.refusal(resolved); rule != "" {
		return "", fmt.Errorf("%s is refused: %s", named, rule)
	}
	return resolved, nil
}

// maxReadPathEntries bounds the entries linksStayInside looks at.
const maxReadPathEntries = 100_000

// linksStayInside fails if a symbolic link in the read path leads out of it
// or does not resolve. OpenCode checks a path by its name and reads through
// a link wherever it leads (checked with OpenCode 2.4.6), so a link inside a
// read path would open every file it points to. The check runs once at
// start: no worker can create a link there later, because the read path is
// not writable in any worker sandbox.
func linksStayInside(directory string) error {
	entries := 0
	return filepath.WalkDir(directory, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("read path %q: check it for links: %w", directory, err)
		}
		if entries++; entries > maxReadPathEntries {
			return fmt.Errorf("read path %q has more than %d entries to check for links that lead out of it; name a smaller directory", directory, maxReadPathEntries)
		}
		if entry.Type()&os.ModeSymlink == 0 {
			return nil
		}
		target, err := filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("read path %q is refused: it contains the link %q, which does not resolve", directory, path)
		}
		if target != directory && !strings.HasPrefix(target, directory+"/") {
			return fmt.Errorf("read path %q is refused: it contains the link %q, which leads out of it to %q", directory, path, target)
		}
		return nil
	})
}

// refusal names the rule that refuses the resolved path, or returns "".
// macOS file systems ignore case by default, so the comparisons do too.
func (rules readPathRules) refusal(path string) string {
	home := rules.home
	if withinIgnoringCase(path, home) {
		return "it is the home directory, a parent of it or the root directory"
	}
	if relative, ok := belowIgnoringCase(home, path); ok {
		first, _, _ := strings.Cut(relative, "/")
		if strings.HasPrefix(first, ".") {
			return "it is in the dot directory ~/" + first + " directly under the home directory, which holds credentials and configuration"
		}
		if withinIgnoringCase(filepath.Join(home, "Library", "Keychains"), path) {
			return "it is in ~/Library/Keychains"
		}
	}
	for _, temporary := range rules.temporary {
		if withinIgnoringCase(path, temporary) {
			return "it contains the temporary directory " + temporary + ", which holds the workers' runtime directories"
		}
		if relative, ok := belowIgnoringCase(temporary, path); ok && strings.HasPrefix(strings.ToLower(relative), workerRuntimePrefix) {
			return "it is in a worker's runtime directory"
		}
	}
	for _, state := range rules.state {
		if withinIgnoringCase(state, path) || withinIgnoringCase(path, state) {
			return "it overlaps the service's state directory " + state + ", which holds the workers' own state"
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
