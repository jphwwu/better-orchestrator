package sandbox

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// javaVirtualMachines is where macOS installs JDKs (/usr/libexec/java_home
// looks there). The JDKs hold no user data.
const javaVirtualMachines = "/Library/Java/JavaVirtualMachines"

// mavenWrapperNames is where the Maven Wrapper keeps the Maven distributions it
// downloaded. The directory holds programs, no settings and no credentials.
var mavenWrapperNames = []string{".m2/wrapper/dists"}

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
// local Maven repository and the run's sanitized copy of the user's Maven
// settings (ticket 04 of the work day feedback of December 8, 2026), and
// Gradle's caches (ticket 04 of December 9). ./mvnw starts the Maven it
// unpacked below ~/.m2/wrapper/dists, so a build reads and runs that too, but
// never writes it. Nothing else of ~/.m2 and nothing of ~/.gradle but the caches is readable:
// settings.xml can hold server passwords in plain text, settings-security.xml
// the master password that decrypts the others, gradle.properties tokens.
func javaReadPaths(paths hostPaths) (subpaths, literals []string) {
	subpaths = append(subpaths, javaVirtualMachines)
	if home := javaHome(paths); home != "" {
		subpaths = append(subpaths, home)
	}
	// The Maven repository and Gradle's caches (DependencyCaches), left out
	// when one leads into a secret store, the home directory or a state
	// directory of the service.
	caches := slices.Concat(dependencyCaches(paths.home, paths.state), resolvedCaches(paths.home, mavenWrapperNames, paths.state))
	for _, cache := range caches {
		if !slices.Contains(subpaths, cache) && expressibleToolchainDir(cache, paths) {
			subpaths = append(subpaths, cache)
		}
	}
	if paths.mavenSettings != "" {
		literals = append(literals, paths.mavenSettings)
	}
	return subpaths, literals
}

// maxMavenSettingsSize bounds the settings file Better Orchestrator reads.
const maxMavenSettingsSize = 1 << 20

// writeMavenSettings writes a copy of the user's ~/.m2/settings.xml without
// its servers and proxies into dir, mode 0600, and returns the copy's path. dir
// must be a directory the sandbox can neither write nor replace (the run's
// marker directory), so a command cannot swap the copy for a link. Mirrors,
// profiles and repository IDs stay, so offline resolution still matches the
// repository IDs recorded in _remote.repositories. It returns "" without a
// settings file and, after logging why, when the file cannot be read or
// parsed; Maven then runs with its defaults, unable to read the original.
func writeMavenSettings(home, dir string) string {
	settings := filepath.Join(home, ".m2", "settings.xml")
	if _, err := os.Lstat(settings); errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	sanitized, err := readMavenSettings(settings)
	if err == nil {
		copied := filepath.Join(dir, "maven-settings.xml")
		if err = os.WriteFile(copied, sanitized, 0600); err == nil {
			return copied
		}
	}
	log.Printf("host sandbox: Maven runs without the user's settings: %v", err)
	return ""
}

// readMavenSettings reads the settings file, following a link (dotfiles
// setups link it), and returns it without servers and proxies.
func readMavenSettings(path string) ([]byte, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(resolved)
	switch {
	case err != nil:
		return nil, err
	case !info.Mode().IsRegular():
		return nil, fmt.Errorf("%s is not a regular file", resolved)
	case info.Size() > maxMavenSettingsSize:
		return nil, fmt.Errorf("%s is larger than %d bytes", resolved, maxMavenSettingsSize)
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return nil, err
	}
	sanitized, err := withoutMavenCredentials(data)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", resolved, err)
	}
	return sanitized, nil
}

// credentialElements are the children of the settings root that hold
// passwords: server credentials and proxy logins. Maven runs offline in the
// sandbox, so it needs neither.
var credentialElements = map[string]bool{"servers": true, "proxies": true}

// withoutMavenCredentials returns the settings document without the servers
// and proxies elements of its settings root. It parses the whole document and
// cuts those elements out by their byte offsets, so everything else stays as
// written, namespaces and comments included.
func withoutMavenCredentials(data []byte) ([]byte, error) {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	decoder.Strict = true
	var cuts [][2]int64
	// RawToken keeps the offsets exact but does not match end elements to
	// start elements; open does.
	var open []xml.Name
	roots := 0
	var start int64
	for {
		offset := decoder.InputOffset()
		token, err := decoder.RawToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch element := token.(type) {
		case xml.StartElement:
			open = append(open, element.Name)
			switch {
			case len(open) == 1:
				roots++
				if element.Name.Local != "settings" || roots > 1 {
					return nil, errors.New("the document is not a Maven settings element")
				}
			case len(open) == 2 && credentialElements[element.Name.Local]:
				start = offset
			}
		case xml.EndElement:
			if len(open) == 0 || open[len(open)-1] != element.Name {
				return nil, fmt.Errorf("unexpected end element %s", element.Name.Local)
			}
			if len(open) == 2 && credentialElements[element.Name.Local] {
				cuts = append(cuts, [2]int64{start, decoder.InputOffset()})
			}
			open = open[:len(open)-1]
		}
	}
	if roots != 1 || len(open) != 0 {
		return nil, errors.New("the document is not a complete Maven settings element")
	}

	var sanitized bytes.Buffer
	kept := int64(0)
	for _, cut := range cuts {
		sanitized.Write(data[kept:cut[0]])
		kept = cut[1]
	}
	sanitized.Write(data[kept:])
	return sanitized.Bytes(), nil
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
//   - --settings: the sanitized copy of the user's settings (writeMavenSettings),
//     if there is one; the original is not readable.
//   - MAVEN_SKIP_RC: mvn sources ~/.mavenrc and Homebrew's etc/mavenrc, which
//     the sandbox does not let it read; /bin/sh would stop at the failed read.
//
// settings must not contain white space, which separates MAVEN_ARGS; the
// marker directory's path has none.
func mavenEnvironment(settings string) []string {
	args := "MAVEN_ARGS=--offline -Daether.syncContext.named.factory=rwlock-local"
	if settings != "" {
		args += " --settings " + settings
	}
	return []string{args, "MAVEN_SKIP_RC=1"}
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
