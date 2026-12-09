package sandbox

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

var errNestedFound = errors.New("nested repository found")

// QuarantineSuffix is appended to the name of a nested .git, or to the HEAD
// of a directory with the layout of a repository, that
// QuarantineNestedRepositories moves aside; git does not recognize the
// result as a repository. A symbolic link that repositoryLinks replaces
// leaves a note under its name with this suffix.
const QuarantineSuffix = "-quarantined-by-better-orchestrator"

// nestedScan says which nested repositories walkNestedRepositories reports.
type nestedScan int

const (
	// scanEmbedded reports only directories that Git takes for a
	// repository by their layout; entries named .git are neither reported
	// nor searched.
	scanEmbedded nestedScan = iota
	// scanNested also reports entries named .git, without searching them.
	scanNested
	// scanQuarantine also searches nested .git directories, so that a
	// repository inside one (modules/*, worktrees/*) is moved aside in the
	// same pass as the directory itself.
	scanQuarantine
)

// nestedEntry is a nested repository below a checkout: an entry named .git,
// the HEAD of a directory that Git takes for a repository by its layout, or
// a symbolic link that leads out of the checkout to a repository or to a
// place where workers can write.
type nestedEntry struct {
	path   string // slash-separated, relative to the checkout
	dotGit bool
	dir    bool
	// linkTarget is the target of a symbolic link that repositoryLinks
	// replaces.
	linkTarget string
}

// QuarantineNestedRepositories moves every nested repository below checkout
// out of Git's sight by appending QuarantineSuffix: each .git (in any letter
// case) other than the worktree's own .git file, and the HEAD of each
// directory Git would take for a repository although nothing in it is named
// .git (see gitDirectoryHead). A symbolic link that leads out of checkout to
// a repository, or to a place where workers can write (WorkerWritablePlaces),
// is replaced by a note (repositoryLinks). It returns the slash-separated
// paths it moved or replaced, relative to checkout. A worker sandbox that
// cannot forbid nested repositories (Codex), or a directory moved into the
// worktree in one piece, is caught this way before git commands of the
// orchestrator or the user meet it. All writes stay inside checkout, also if
// the worker swaps a directory for a symbolic link meanwhile; only resolving
// links reads outside it.
func QuarantineNestedRepositories(checkout string, noteCreated ...func(string)) ([]string, error) {
	recordNote := func(name string) {
		for _, record := range noteCreated {
			record(name)
		}
	}
	return quarantineNestedRepositoriesRecordingNotes(checkout, WorkerWritablePlaces(), recordNote)
}

func quarantineNestedRepositories(checkout string, writable []string) ([]string, error) {
	return quarantineNestedRepositoriesRecordingNotes(checkout, writable, func(string) {})
}

func quarantineNestedRepositoriesRecordingNotes(checkout string, writable []string, recordNote func(string)) ([]string, error) {
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	var found []nestedEntry
	links, setupErr := newRepositoryLinks(checkout, writable)
	walkErrors := setupErr
	err = walkNestedRepositories(root, scanQuarantine, links, func(entry nestedEntry) error {
		found = append(found, entry)
		return nil
	}, func(_ string, err error) error {
		walkErrors = errors.Join(walkErrors, err)
		return nil
	})

	// The walk lists a directory before its contents. Moving the deepest
	// entries first keeps every path valid; a .git directory moved aside
	// keeps the layout of a repository, so its own HEAD, found inside it,
	// is moved aside as well. Only the outermost entries are reported.
	var moved []string
	for i := len(found) - 1; i >= 0; i-- {
		entry := found[i]
		var quarantineErr error
		if entry.linkTarget != "" {
			quarantineErr = replaceRepositoryLink(root, entry, recordNote)
		} else {
			_, quarantineErr = quarantine(checkout, entry.path)
		}
		if quarantineErr != nil {
			err = errors.Join(err, quarantineErr)
			continue
		}
		if !insideNestedGitDirectory(found, entry) {
			moved = append(moved, entry.path)
		}
	}
	slices.Reverse(moved)

	return moved, errors.Join(err, walkErrors)
}

// insideNestedGitDirectory reports whether entry lies inside a nested .git
// directory among found.
func insideNestedGitDirectory(found []nestedEntry, entry nestedEntry) bool {
	for _, outer := range found {
		if outer.dotGit && outer.dir && strings.HasPrefix(entry.path, outer.path+"/") {
			return true
		}
	}
	return false
}

// walkNestedRepositories walks root without following symbolic links and
// calls found for every nested repository that scan asks for, and failed
// for every directory it cannot read. With links it resolves every symbolic
// link it meets, without walking into it, and reports those that links
// asks to replace. Either callback stops the walk by
// returning an error.
func walkNestedRepositories(root *os.Root, scan nestedScan, links *repositoryLinks, found func(nestedEntry) error, failed func(string, error) error) error {
	return fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return failed(name, err)
		}

		// A link is replaced before its name counts: a link named .git
		// renamed aside would still lead where it led.
		if links != nil && name != ".git" && entry.Type()&fs.ModeSymlink != 0 {
			if target, ok := links.targetToReplace(name); ok {
				return found(nestedEntry{path: name, linkTarget: target})
			}
		}

		switch {
		case name == ".":
		case name == ".git":
			// The checkout's own: a worktree's pointer file, or the
			// directory of a main checkout, which has the layout of a
			// repository itself.
			if entry.IsDir() {
				return fs.SkipDir
			}
		case strings.EqualFold(entry.Name(), ".git"):
			if scan != scanEmbedded {
				if err := found(nestedEntry{path: name, dotGit: true, dir: entry.IsDir()}); err != nil {
					return err
				}
			}
			if entry.IsDir() && scan != scanQuarantine {
				return fs.SkipDir
			}
		case strings.EqualFold(entry.Name(), "HEAD") && path.Dir(name) != "." && gitDirectoryHead(root, name):
			// HEAD in the checkout itself is never reached: Git finds the
			// checkout's own .git first.
			return found(nestedEntry{path: name})
		}
		return nil
	})
}

// gitDirectoryHead reports whether head, a slash-separated path below root,
// makes its directory one that Git's repository discovery takes for a
// repository (is_git_directory in Git's setup.c): HEAD is a valid
// reference, and objects and refs exist next to it, or a commondir file
// points elsewhere for them. Git also accepts a repository without objects
// when GIT_OBJECT_DIRECTORY is set, so objects or refs alone suffice here.
// APFS matches names in any letter case, as Git's lookups there do. Doubt
// counts as a repository.
func gitDirectoryHead(root *os.Root, head string) bool {
	if !validHead(root, head) {
		return false
	}

	dir := path.Dir(head)
	for _, name := range []string{"objects", "refs", "commondir"} {
		if _, err := root.Lstat(dir + "/" + name); !errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}
	return false
}

// validHead mirrors validate_headref in Git's setup.c: a symbolic link
// into refs/, a symbolic reference to refs/, or an object ID. Git gives up
// on anything else, a directory included; a HEAD that exists but cannot be
// read counts as valid.
func validHead(root *os.Root, head string) bool {
	info, err := root.Lstat(head)
	if err != nil {
		return false
	}

	if info.Mode()&fs.ModeSymlink != 0 {
		target, err := root.Readlink(head)
		return err != nil || strings.HasPrefix(target, "refs/")
	}
	if !info.Mode().IsRegular() {
		return false
	}

	file, err := root.OpenFile(head, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	defer file.Close()
	content := make([]byte, 255)
	n, err := io.ReadFull(file, content)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	return validHeadContent(content[:n])
}

func validHeadContent(content []byte) bool {
	if ref, ok := bytes.CutPrefix(content, []byte("ref:")); ok {
		if bytes.HasPrefix(bytes.TrimLeft(ref, " \t\n\v\f\r"), []byte("refs/")) {
			return true
		}
	}

	// A SHA-1 object ID; a SHA-256 one starts with one as well.
	const hexDigits = 40
	if len(content) < hexDigits {
		return false
	}
	for _, c := range content[:hexDigits] {
		if !strings.ContainsRune("0123456789abcdefABCDEF", rune(c)) {
			return false
		}
	}
	return true
}

// quarantine renames the nested repository entry at path, relative to
// checkout, and returns its new path. The worker may have swapped a
// directory on the way for a symbolic link (to "." or outside) since the
// walk, so the rename runs in a sandbox that can write only inside checkout
// and never the worktree's own .git file; the kernel resolves every link
// before that check.
func quarantine(checkout, name string) (string, error) {
	if !safePath.MatchString(checkout) {
		return "", errors.New("the worktree path contains characters the sandbox rules cannot express")
	}
	target, err := availableQuarantineName(func(target string) error {
		_, err := os.Lstat(filepath.Join(checkout, target))
		return err
	}, name)
	if err != nil {
		return "", err
	}

	profile := `(version 1)
(allow default)
(deny network*)
(deny file-write*)
(allow file-write* (subpath ` + strconv.Quote(checkout) + `))
(deny file-write* (literal ` + strconv.Quote(filepath.Join(checkout, ".git")) + `))
`
	move := exec.Command(sandboxExecutable, "-p", profile, "/bin/mv", "-n", "--", name, target)
	move.Dir = checkout
	if output, err := move.CombinedOutput(); err != nil {
		return "", fmt.Errorf("move aside %s: %v: %s", name, err, strings.TrimSpace(string(output)))
	}
	if _, err := os.Lstat(filepath.Join(checkout, name)); err == nil {
		return "", fmt.Errorf("move aside %s: it is still there", name)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return target, nil
}

// availableQuarantineName returns name with QuarantineSuffix, numbered if
// the lookup finds the name taken; lookup returns the error of an lstat.
func availableQuarantineName(lookup func(string) error, name string) (string, error) {
	target := name + QuarantineSuffix
	for n := 2; n <= 1024; n++ {
		if err := lookup(target); errors.Is(err, fs.ErrNotExist) {
			return target, nil
		} else if err != nil {
			return "", err
		}
		target = name + QuarantineSuffix + "-" + strconv.Itoa(n)
	}
	return "", fmt.Errorf("no available quarantine name for %s", name)
}

// NestedRepository returns the first nested repository below checkout, or
// "" when there is none: a path named .git (in any letter case, as APFS
// matches names), other than the worktree's own .git file, or a directory
// that Git takes for a repository by its layout (see gitDirectoryHead). It
// does not follow symbolic links.
//
// A nested repository carries configuration the worker wrote. git add would
// stage it as a gitlink, and every later git status or git diff that
// descends into it, including the orchestrator's and the user's own, runs
// that configuration's filters and external diff outside any sandbox; so
// does any git command run inside a directory with the layout of a
// repository. A commit therefore asks while one exists. An unreadable
// directory counts as a nested repository.
func NestedRepository(checkout string) string {
	return firstNestedRepository(checkout, scanNested)
}

// EmbeddedRepository returns the first directory below checkout that Git
// takes for a repository by its layout although nothing in it is named
// .git, or "" when there is none. Unlike NestedRepository, it neither
// reports nor searches entries named .git, such as a submodule's. An
// unreadable directory counts as an embedded repository.
func EmbeddedRepository(checkout string) string {
	return firstNestedRepository(checkout, scanEmbedded)
}

func firstNestedRepository(checkout string, scan nestedScan) string {
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return checkout
	}
	defer root.Close()

	found := ""
	err = walkNestedRepositories(root, scan, nil, func(entry nestedEntry) error {
		found = filepath.Join(checkout, filepath.FromSlash(entry.path))
		if !entry.dotGit {
			found = filepath.Dir(found)
		}
		return errNestedFound
	}, func(name string, _ error) error {
		found = filepath.Join(checkout, filepath.FromSlash(name))
		return errNestedFound
	})
	if err != nil && found == "" {
		found = checkout
	}
	return found
}
