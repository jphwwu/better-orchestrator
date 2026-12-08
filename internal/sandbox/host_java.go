package sandbox

import (
	"os"
	"path/filepath"
	"strings"
)

// javaVirtualMachines is where macOS installs JDKs (/usr/libexec/java_home
// looks there). The JDKs hold no user data.
const javaVirtualMachines = "/Library/Java/JavaVirtualMachines"

// mavenRepository is the user's local Maven repository below the home
// directory. The host sandbox reads it like the Go module cache and never
// writes it: a command must not plant an artifact that the user's own builds
// would run later.
func mavenRepository(home string) string {
	return filepath.Join(home, ".m2", "repository")
}

// javaReadPaths returns the subpaths and literals a Java or Maven build may
// read besides the toolchain paths: the installed JDKs, the JDK JAVA_HOME
// names (jenv and SDKMAN put links or JDKs below the home directory), the
// local Maven repository and the user's Maven settings, which the owner
// allowed (ticket 04 of the work day feedback of December 8, 2026). Nothing
// else of ~/.m2 is readable: settings-security.xml holds the master password
// that decrypts the passwords in settings.xml.
func javaReadPaths(paths hostPaths) (subpaths, literals []string) {
	subpaths = append(subpaths, javaVirtualMachines)
	if home := javaHome(paths); home != "" {
		subpaths = append(subpaths, home)
	}
	if repository, err := filepath.EvalSymlinks(mavenRepository(paths.home)); err == nil && expressibleToolchainDir(repository, paths) {
		subpaths = append(subpaths, repository)
	}
	literals = append(literals, filepath.Join(paths.home, ".m2", "settings.xml"))
	return subpaths, literals
}

// javaHome returns the resolved JAVA_HOME of the command if it is a JDK the
// profile can express: a directory with a release file and bin/java, so a
// JAVA_HOME pointing at the home directory or a dot directory with other
// contents does not become readable.
func javaHome(paths hostPaths) string {
	home := lookupEnv(paths.env, "JAVA_HOME")
	if home == "" {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(home)
	if err != nil || !expressibleToolchainDir(resolved, paths) {
		return ""
	}
	for _, file := range []string{"release", filepath.Join("bin", "java")} {
		if info, err := os.Stat(filepath.Join(resolved, file)); err != nil || !info.Mode().IsRegular() {
			return ""
		}
	}
	return resolved
}

// mavenEnvironment makes Maven work with the read-only local repository.
// Maven 3.9 and later read MAVEN_ARGS before the command line's arguments.
//   - --offline: the host sandbox has no network; a missing artifact fails
//     with Maven's own offline message instead of a connection error.
//   - Maven Resolver 2 (Maven 3.10, 4) locks artifacts with lock files in
//     ~/.m2/repository/.locks, which the sandbox does not let it create.
//     rwlock-local locks within the JVM only, the default of Resolver 1;
//     nothing writes the repository here, so there is nothing to coordinate
//     with other processes.
//   - MAVEN_SKIP_RC: mvn sources ~/.mavenrc and Homebrew's etc/mavenrc, which
//     the sandbox does not let it read; /bin/sh would stop at the failed read.
func mavenEnvironment() []string {
	return []string{
		"MAVEN_ARGS=--offline -Daether.syncContext.named.factory=rwlock-local",
		"MAVEN_SKIP_RC=1",
	}
}

// jvmAttachRules let a JVM in the sandbox attach to another JVM of the same
// sandbox, as Mockito's inline mock maker does to its own test JVM through
// Byte Buddy. Byte Buddy starts a second java process for it, which sends the
// test JVM SIGQUIT (allowed within the sandbox). The test JVM then binds the
// Unix socket $TMPDIR/.java_pid<pid>.tmp, renames it to .java_pid<pid>, and
// the helper connects to it. The profile's network denial refused the bind
// and EscapeRules' Unix socket denial the connect (checked on macOS 27.0.1,
// Temurin 25, Mockito 5.23); process-info was not involved.
//
// Both are allowed only for these socket names in the private temporary
// directory, which only this worker's sandbox runs can write. A JVM outside
// the sandbox keeps its socket in the user's temporary directory and cannot
// be signaled from here, so the rules reach no JVM outside the sandbox.
// They must follow EscapeRules, which they narrow.
func jvmAttachRules(temp string) string {
	socket := `(regex #"^` + regexPath(temp) + `/[.]java_pid[0-9]+([.]tmp)?$")`
	return `(allow network-bind ` + socket + `)
(allow network-outbound ` + socket + `)
`
}

// expressibleToolchainDir reports whether dir can become a readable subpath:
// an absolute path the profile can express that neither is nor contains the
// home directory.
func expressibleToolchainDir(dir string, paths hostPaths) bool {
	return filepath.IsAbs(dir) && safePath.MatchString(dir) && dir != "/" && dir != paths.home &&
		!strings.HasPrefix(paths.home, dir+"/")
}
