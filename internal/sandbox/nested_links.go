package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// WorkerWritablePlaces returns the directories outside their worktrees
// where writing workers can create files: /private/tmp, where the OpenCode,
// Claude Code and host sandbox runtime directories and the Swift driver's
// TemporaryDirectory.* live, /private/var/tmp, the orchestrator's own
// temporary directory, where each Codex worker gets its private one, and
// Claude Code's projects directory, where each Claude Code worker writes
// the folder of its checkout. The Copilot homes, whose private directories
// their workers write, lie in the service's state directory, which only the
// caller of QuarantineNestedRepositories knows.
func WorkerWritablePlaces() []string {
	places := []string{"/private/tmp", "/private/var/tmp", os.TempDir()}
	config := os.Getenv("CLAUDE_CONFIG_DIR")
	if home, err := os.UserHomeDir(); config == "" && err == nil {
		config = filepath.Join(home, ".claude")
	}
	if config != "" {
		places = append(places, filepath.Join(config, "projects"))
	}
	return places
}

// repositoryLinks decides which symbolic links below a checkout the
// quarantine replaces. Git resolves a link before its discovery and then
// searches upward from the physical path, so a git status run inside a
// link, by the user's shell prompt or IDE terminal, uses the configuration
// of a repository at or above the link's target outside every sandbox. A
// link out of the checkout is replaced when Git finds a repository there
// now, or when its target, or any directory on the way to it, lies in a
// place where workers can write, whatever is there now, dangling included:
// any worker could plant a repository there, or swap a name on the way for
// a link to one, after the quarantine passed. Links inside the checkout are left to the walk, which
// meets them and their targets anyway.
type repositoryLinks struct {
	// checkout is the checkout's physical path: resolving starts there, so
	// links on the way to the checkout itself never count.
	checkout     string
	checkoutInfo []os.FileInfo
	// pathToCheckout holds the checkout and the directories above it. The
	// orchestrator relies on them for the checkout itself, so a path
	// through them back into the checkout does not count.
	pathToCheckout []os.FileInfo
	writable       []writablePlace
	// known caches whether Git's discovery stops at a directory.
	known map[string]bool
}

// writablePlace is a directory where workers can write. Below existing, the
// nearest directory there is, planned holds the names that lead to a place
// that does not exist yet. A name "*" stands for any one.
type writablePlace struct {
	existing os.FileInfo
	planned  []string
}

func planWritablePlace(path string) (writablePlace, error) {
	var place writablePlace
	// Everything from the first "*" on is planned, also where a directory
	// has that very name.
	if before, after, found := strings.Cut(filepath.Clean(path)+"/", "/*/"); found {
		path = before + "/"
		place.planned = append([]string{"*"}, strings.FieldsFunc(after, func(r rune) bool { return r == '/' })...)
	}
	for path = filepath.Clean(path); ; path = filepath.Dir(path) {
		info, err := os.Stat(path)
		if err == nil {
			place.existing = info
			return place, nil
		}
		if !missing(err) {
			return writablePlace{}, err
		}
		place.planned = append([]string{filepath.Base(path)}, place.planned...)
	}
}

// leadsTo reports whether names, a path below existing, starts with the
// planned ones. They are compared without their letter case.
func (p writablePlace) leadsTo(names []string) bool {
	if len(names) < len(p.planned) {
		return false
	}
	for i, name := range p.planned {
		if name != "*" && !strings.EqualFold(name, names[i]) {
			return false
		}
	}
	return true
}

// inWritablePlace reports whether path is a writable place or lies below
// one. Like withinAny it compares directories, not paths.
func (l *repositoryLinks) inWritablePlace(path string) bool {
	var below []string
	for ; ; path = filepath.Dir(path) {
		if info, err := os.Stat(path); err == nil {
			for _, place := range l.writable {
				if os.SameFile(info, place.existing) && place.leadsTo(below) {
					return true
				}
			}
		}
		if path == filepath.Dir(path) {
			return false
		}
		below = append([]string{filepath.Base(path)}, below...)
	}
}

// newRepositoryLinks returns nil and the error when checkout cannot be
// checked. Writable places that do not exist are skipped, planned ones not.
// A planned place that cannot be looked up is left out and reported in the
// error, next to links that cover all the others.
func newRepositoryLinks(checkout string, writable, planned []string) (*repositoryLinks, error) {
	physical, err := filepath.EvalSymlinks(checkout)
	var info os.FileInfo
	if err == nil {
		info, err = os.Stat(physical)
	}
	if err != nil {
		return nil, fmt.Errorf("check the symbolic links in %s: %w", checkout, err)
	}
	links := &repositoryLinks{checkout: physical, checkoutInfo: []os.FileInfo{info}, known: map[string]bool{}}
	for dir := physical; ; dir = filepath.Dir(dir) {
		if info, err := os.Stat(dir); err == nil {
			links.pathToCheckout = append(links.pathToCheckout, info)
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	for _, place := range writable {
		if info, err := os.Stat(place); err == nil {
			links.writable = append(links.writable, writablePlace{existing: info})
		}
	}
	var unchecked error
	for _, path := range planned {
		place, err := planWritablePlace(path)
		if err != nil {
			unchecked = errors.Join(unchecked, fmt.Errorf("check the symbolic links in %s that lead to %s: %w", checkout, path, err))
			continue
		}
		links.writable = append(links.writable, place)
	}
	return links, unchecked
}

// targetToReplace returns the target of the link name, a slash-separated
// path below the checkout, and whether the quarantine replaces the link. A
// link that cannot be resolved for another reason than a missing target
// counts as one to replace.
func (l *repositoryLinks) targetToReplace(name string) (string, bool) {
	link := filepath.Join(l.checkout, filepath.FromSlash(name))
	throughWritable := false
	target, err := resolveOnDisk(l.checkout, name, func(directory, entry string) {
		// A ".." from a directory on the path to the checkout leads to
		// the next one up, which no worker can swap either.
		if withinAny(directory, l.checkoutInfo) || l.onPathToCheckout(entry) || entry == "" && l.onPathToCheckout(directory) {
			return
		}
		if l.inWritablePlace(directory) {
			throughWritable = true
		}
	})
	if err != nil {
		if target, err = os.Readlink(link); err != nil || target == "" {
			target = "a target that could not be resolved"
		}
		return target, true
	}
	if throughWritable {
		return target, true
	}
	if withinAny(target, l.checkoutInfo) {
		return "", false
	}
	if l.inWritablePlace(target) {
		return target, true
	}
	if info, err := os.Stat(target); err != nil || !info.IsDir() {
		return "", false
	}

	for dir := target; ; dir = filepath.Dir(dir) {
		if l.stopsDiscovery(dir) {
			return target, true
		}
		if dir == filepath.Dir(dir) {
			return "", false
		}
	}
}

// resolveOnDisk resolves the slash-separated relative path from the
// directory start one name at a time, as the kernel does, and calls lookup
// with every directory in which it looks up a name on the way and the entry
// found there, empty for "..": whoever can write there can swap that entry
// for a link to elsewhere. A ".." applies to
// the directory reached so far, never to the text of a link. When a name
// does not exist, the rest is appended as it stands, so that a dangling
// link's target is known as well; a ".." in that rest cannot be resolved and
// is an error.
func resolveOnDisk(start, path string, lookup func(directory, entry string)) (string, error) {
	pending := strings.Split(path, "/")
	reached := start
	for followed := 0; len(pending) > 0; {
		name := pending[0]
		pending = pending[1:]
		if name == "" || name == "." {
			continue
		}
		if name == ".." {
			lookup(reached, "")
			reached = filepath.Dir(reached)
			continue
		}

		next := filepath.Join(reached, name)
		lookup(reached, next)
		info, err := os.Lstat(next)
		if missing(err) {
			if slices.Contains(pending, "..") {
				return "", fmt.Errorf("resolve %s: %w", path, err)
			}
			return filepath.Join(append([]string{next}, pending...)...), nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			reached = next
			continue
		}

		if followed++; followed > 255 {
			return "", fmt.Errorf("resolve %s: %w", path, syscall.ELOOP)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", err
		}
		if filepath.IsAbs(target) {
			reached = "/"
		}
		pending = append(strings.Split(target, "/"), pending...)
	}
	return reached, nil
}

// onPathToCheckout reports whether entry is the checkout or a directory
// above it, itself and not through a link.
func (l *repositoryLinks) onPathToCheckout(entry string) bool {
	if entry == "" {
		return false
	}
	info, err := os.Lstat(entry)
	if err != nil || !info.IsDir() {
		return false
	}
	return slices.ContainsFunc(l.pathToCheckout, func(dir os.FileInfo) bool { return os.SameFile(info, dir) })
}

// missing reports whether err says that a path does not exist, also because
// a part of it is a file.
func missing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// OutsideWritableRoots checks a physical path against the identities of the
// worker's writable roots. An unidentifiable root cannot establish trust.
func OutsideWritableRoots(path string, roots ...string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	var dirs []os.FileInfo
	for _, root := range roots {
		info, err := os.Stat(root)
		if err != nil || !info.IsDir() {
			return false
		}
		dirs = append(dirs, info)
	}
	return !withinAny(path, dirs)
}

// withinAny reports whether path is one of dirs or lies below one. It
// compares directories, not paths: a resolved link keeps the letter case it
// was written in, and the data volume's firmlink /System/Volumes/Data
// reaches every directory under a second path. Parts of path that do not
// exist are skipped.
func withinAny(path string, dirs []os.FileInfo) bool {
	for ; ; path = filepath.Dir(path) {
		if info, err := os.Stat(path); err == nil {
			for _, dir := range dirs {
				if os.SameFile(info, dir) {
					return true
				}
			}
		}
		if path == filepath.Dir(path) {
			return false
		}
	}
}

// stopsDiscovery reports whether Git's discovery stops at dir: it holds an
// entry named .git, or a HEAD that makes it a repository by its layout.
// Doubt counts as a repository.
func (l *repositoryLinks) stopsDiscovery(dir string) bool {
	if known, ok := l.known[dir]; ok {
		return known
	}
	stops := holdsRepository(dir)
	l.known[dir] = stops
	return stops
}

func holdsRepository(dir string) bool {
	if _, err := os.Lstat(filepath.Join(dir, ".git")); !errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if _, err := os.Lstat(filepath.Join(dir, "HEAD")); errors.Is(err, fs.ErrNotExist) {
		return false
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return true
	}
	defer root.Close()
	return gitDirectoryHead(root, "HEAD")
}

// replaceRepositoryLink removes the symbolic link entry.path below root and
// leaves a note in an ignored directory under an available quarantine name.
// Renaming the link would not help: it would still lead where it led.
func replaceRepositoryLink(root *os.Root, entry nestedEntry) error {
	err := func() error {
		info, err := root.Lstat(entry.path)
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			return errors.New("it is no longer a symbolic link")
		}
		noteDir, err := availableQuarantineName(func(name string) error {
			_, err := root.Lstat(name)
			return err
		}, entry.path)
		if err != nil {
			return err
		}

		if err := root.Remove(entry.path); err != nil {
			return err
		}
		return writeQuarantineNote(root, noteDir, entry.linkTarget)
	}()
	if err != nil {
		return fmt.Errorf("replace the link %s: %w", entry.path, err)
	}
	return nil
}

func writeQuarantineNote(root *os.Root, name, target string) error {
	if err := root.Mkdir(name, 0700); err != nil {
		return err
	}
	dir, err := root.OpenRoot(name)
	if err != nil {
		return err
	}
	defer dir.Close()

	// A symlink swapped in for the new directory must not receive the ignore.
	entry, err := root.Lstat(name)
	if err != nil {
		return err
	}
	opened, err := dir.Stat(".")
	if err != nil {
		return err
	}
	if !entry.IsDir() || !os.SameFile(entry, opened) {
		return errors.New("the quarantine note directory was replaced")
	}

	note := fmt.Sprintf("Better Orchestrator removed a symbolic link to %s here: Git finds a repository there, "+
		"or a worker could place one there or redirect a link on the way, and a git command run inside the link would use its configuration "+
		"outside every sandbox.\n", target)
	for _, file := range []struct{ name, contents string }{
		{".gitignore", "*\n"},
		{"README.txt", note},
	} {
		out, err := dir.OpenFile(file.name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, err = out.WriteString(file.contents)
		if err := errors.Join(err, out.Close()); err != nil {
			return err
		}
	}
	return nil
}
