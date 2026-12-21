package sandbox

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// dependencyCacheNames are the caches of downloaded build dependencies
// below the home directory: the local Maven repository and Gradle's caches.
// They hold artifacts, no credentials; those are in ~/.m2/settings.xml,
// ~/.m2/settings-security.xml and ~/.gradle/gradle.properties, next to the
// caches and outside them (ticket 04 of the work day feedback of December
// 9, 2026).
var dependencyCacheNames = []string{".m2/repository", ".gradle/caches"}

// DependencyCaches returns the dependency caches every OpenCode and Claude
// Code worker may read without a read path, in every role: ~/.m2/repository
// and ~/.gradle/caches, each with its links resolved, if it exists. They are
// readable at the OS level already; the runtimes' own permissions need them
// named. A cache is left out when its resolved path is the root, contains
// the home directory, or lies in or contains a secret store or a state
// directory (SecretStores), so a cache that is a link to such a place opens
// nothing. A cache is never walked for links: a link in it that leads into
// a secret store stays denied by the OS, whose rules match the resolved
// path. Nothing here makes a cache writable.
func DependencyCaches(stateDirectories []string) []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	return dependencyCaches(home, stateDirectories)
}

// dependencyCaches is DependencyCaches for the home directory home.
func dependencyCaches(home string, stateDirectories []string) []string {
	return resolvedCaches(home, dependencyCacheNames, stateDirectories)
}

// resolvedCaches resolves directories below the home directory and leaves out
// each one DependencyCaches would.
func resolvedCaches(home string, names, stateDirectories []string) []string {
	stores, err := secretStores(home, stateDirectories, DenyKeychains)
	if err != nil {
		return nil
	}
	resolvedHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		return nil
	}
	canonicalHome, err := canonicalPath(resolvedHome)
	if err != nil {
		return nil
	}

	var caches []string
	for _, name := range names {
		cache, err := filepath.EvalSymlinks(filepath.Join(home, name))
		if err != nil {
			continue
		}
		if info, err := os.Stat(cache); err != nil || !info.IsDir() {
			continue
		}
		canonical, err := canonicalPath(cache)
		if err != nil || !ExpressiblePath(cache) || !ExpressiblePath(canonical) {
			continue
		}
		if within(cache, resolvedHome) || within(canonical, canonicalHome) {
			continue
		}
		if slices.ContainsFunc(stores, func(store SecretStore) bool {
			return within(store.Path, canonical) || within(canonical, store.Path)
		}) {
			continue
		}
		if !slices.Contains(caches, cache) {
			caches = append(caches, cache)
		}
	}
	return caches
}

// inDependencyCache reports whether arg names an existing regular file (or,
// with directory set, a directory, the cache itself included) in one of the
// scope's dependency caches.
// arg must be an absolute path without "..", glob or escape characters; it
// is resolved with its links, so a link in a cache that leads out of it
// does not pass.
func (c *classifier) inDependencyCache(arg string, directory bool) bool {
	if len(c.scope.DependencyCaches) == 0 || !filepath.IsAbs(arg) || strings.ContainsAny(arg, "*?[]{}\\%") ||
		slices.Contains(strings.Split(arg, "/"), "..") {
		return false
	}
	resolved, err := filepath.EvalSymlinks(arg)
	if err != nil {
		return false
	}
	info, err := os.Stat(resolved)
	if err != nil || info.IsDir() != directory || !directory && !info.Mode().IsRegular() {
		return false
	}
	return slices.ContainsFunc(c.scope.DependencyCaches, func(cache string) bool {
		return within(cache, resolved)
	})
}

// unzipFromDependencyCache allows unzip only to list an archive in a
// dependency cache (-l) or print its members to stdout (-p): the mode comes
// first and alone, the archive second, and member names after it. Every
// other form is left to the usual routing: extraction (with or without -d),
// any other or combined option ("-lo", "-pd", "--"), an option after the
// archive, an archive outside the caches, a relative path, and an archive
// name with characters unzip would match as a wildcard.
func (c *classifier) unzipFromDependencyCache(args []string) Verdict {
	if len(args) < 2 || args[0] != "-l" && args[0] != "-p" || !c.inDependencyCache(args[1], false) {
		return Ask
	}
	for _, member := range args[2:] {
		if member == "" || strings.HasPrefix(member, "-") {
			return Ask
		}
	}
	return Read
}

// javapFlags are the javap options that take no value and only choose what
// it prints.
var javapFlags = []string{
	"-c", "-p", "-l", "-s", "-v", "-verbose", "-constants", "-private", "-public", "-protected", "-package", "-sysinfo",
}

// javapClassPathOptions take a class path as the next argument.
var javapClassPathOptions = []string{"-cp", "-classpath", "--class-path"}

var javaClassName = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*([.][A-Za-z_$][A-Za-z0-9_$]*)*$`)

// javapFromDependencyCache allows javap on classes in a dependency cache:
// every class argument is a class file there, a jar:file: URL of an archive
// there, or a class name looked up only on a class path whose every entry
// lies there. The options are the printing flags of javapFlags and a class
// path; -J (JVM options, such as an agent that runs code), @argfiles,
// module and boot class path options and every other option are left to
// the usual routing, as is a class name without a class path (javap would
// search the worktree or CLASSPATH).
func (c *classifier) javapFromDependencyCache(args []string) Verdict {
	classPath, names, files := false, 0, 0
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case slices.Contains(javapFlags, arg):
		case slices.Contains(javapClassPathOptions, arg):
			if classPath || i+1 >= len(args) || !c.dependencyClassPath(args[i+1]) {
				return Ask
			}
			classPath = true
			i++
		case strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "@"):
			return Ask
		case strings.HasPrefix(arg, "jar:file:"):
			archive, entry, found := strings.Cut(strings.TrimPrefix(arg, "jar:file:"), "!/")
			if !found || entry == "" || strings.HasPrefix(archive, "//") || !c.inDependencyCache(archive, false) {
				return Ask
			}
			files++
		case strings.Contains(arg, "/"):
			if !c.inDependencyCache(arg, false) {
				return Ask
			}
			files++
		case javaClassName.MatchString(arg) && !strings.HasSuffix(arg, ".class"):
			names++
		default:
			return Ask
		}
	}
	if files+names == 0 || names != 0 && !classPath {
		return Ask
	}
	return Read
}

// dependencyClassPath reports whether every entry of a class path is an
// archive or directory in a dependency cache.
func (c *classifier) dependencyClassPath(value string) bool {
	for _, entry := range strings.Split(value, ":") {
		if !c.inDependencyCache(entry, false) && !c.inDependencyCache(entry, true) {
			return false
		}
	}
	return true
}
