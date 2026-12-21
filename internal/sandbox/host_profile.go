package sandbox

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// hostPaths are the resolved directories of one host sandbox run.
type hostPaths struct {
	worktree, temp, cache string
	// dir is the command's working directory, the worktree or below it.
	dir string
	// common is the repository's shared Git directory, or empty.
	common string
	// read are the worker's read paths, readable but not writable.
	read []string
	// marker is the run's own directory below which the sandbox may write;
	// only this run's processes may write it (ProcessMarker).
	marker string
	home   string
	env    []string
	// mavenSettings is the run's sanitized copy of the user's Maven
	// settings in marker, or empty (writeMavenSettings).
	mavenSettings string
	// readOnly marks a run of a read-only worker (RunDependencyCacheCommand).
	readOnly bool
	// state are the service's state directories; a dependency cache that
	// leads into one stays unreadable (dependencyCaches).
	state []string
	// envFile is the env file the run read, which stays unreadable for the
	// command; masker hides its values in the output.
	envFile string
	masker  *Masker
	// ports are the localhost TCP ports the command may connect to.
	ports []int
}

// resolveHostPaths checks that the caller's directories exist, that the
// private directories are still the ones created for them, and that the
// profile can express them.
func resolveHostPaths(command HostCommand) (hostPaths, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return hostPaths{}, err
	}
	if home, err = filepath.EvalSymlinks(home); err != nil {
		return hostPaths{}, err
	}
	if !safePath.MatchString(home) {
		return hostPaths{}, errors.New("the home directory path cannot be expressed in the sandbox rules")
	}

	directory := func(name, path string) (string, error) {
		if path == "" || !filepath.IsAbs(path) {
			return "", fmt.Errorf("the %s must be an absolute path", name)
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", fmt.Errorf("resolve the %s: %w", name, err)
		}
		info, err := os.Stat(resolved)
		switch {
		case err != nil:
			return "", err
		case !info.IsDir():
			return "", fmt.Errorf("the %s is not a directory", name)
		case !safePath.MatchString(resolved):
			return "", fmt.Errorf("the %s path contains characters the sandbox rules cannot express", name)
		case resolved == "/" || resolved == home || strings.HasPrefix(home, resolved+"/"):
			return "", fmt.Errorf("the %s must not be or contain the home directory", name)
		}
		return resolved, nil
	}

	paths := hostPaths{home: home, state: command.StateDirectories}
	if paths.worktree, err = directory("worktree", command.Worktree); err != nil {
		return hostPaths{}, err
	}
	paths.dir = paths.worktree
	if command.Dir != "" {
		if paths.dir, err = directory("working directory", command.Dir); err != nil {
			return hostPaths{}, err
		}
		if paths.dir != paths.worktree && !strings.HasPrefix(paths.dir, paths.worktree+"/") {
			return hostPaths{}, errors.New("the working directory must be inside the worktree")
		}
	}
	private := func(name string, dir PrivateDir) (string, error) {
		if err := dir.verify(); err != nil {
			return "", fmt.Errorf("refused the %s: %w", name, err)
		}
		return directory(name, dir.Path())
	}
	if paths.temp, err = private("temporary directory", command.TempDir); err != nil {
		return hostPaths{}, err
	}
	if paths.cache, err = private("cache directory", command.CacheDir); err != nil {
		return hostPaths{}, err
	}
	if command.CommonGitDir != "" {
		if paths.common, err = directory("shared Git directory", command.CommonGitDir); err != nil {
			return hostPaths{}, err
		}
		for _, private := range []string{paths.temp, paths.cache} {
			if pathsOverlapping(private, paths.common) {
				return hostPaths{}, errors.New("the private directories must not overlap the shared Git directory")
			}
		}
	}
	for _, path := range command.ReadPaths {
		read, err := directory("read path", path)
		if err != nil {
			return hostPaths{}, err
		}
		for _, own := range []string{paths.worktree, paths.temp, paths.cache} {
			if pathsOverlapping(read, own) {
				return hostPaths{}, errors.New("a read path must not overlap the worktree or the private directories")
			}
		}
		paths.read = append(paths.read, read)
	}
	paths.env = hostEnvironment(paths)
	return paths, nil
}

func pathsOverlapping(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/") || a == "/" || b == "/"
}

// hostEnvironment passes the variables that select the user's toolchain
// and locale and nothing else of Better Orchestrator's environment, which
// can hold credentials. Temporary files and caches go to the private
// directories.
func hostEnvironment(paths hostPaths) []string {
	env := []string{"HOME=" + paths.home}
	if os.Getenv("PATH") == "" {
		env = append(env, "PATH=/usr/bin:/bin:/usr/sbin:/sbin")
	}
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		switch name {
		case "PATH":
			path, _ := RemoveClaudePathEntries(value, paths.home)
			env = append(env, "PATH="+PathWithDeveloperTools(path))
		case "USER", "LOGNAME", "SHELL":
			env = append(env, entry)
		case "SDKROOT":
			if value != "" {
				env = append(env, entry)
			}
		default:
			if LocaleVariable(name) || ToolchainVariable(name) {
				env = append(env, entry)
			}
		}
	}
	if sdk := lookupEnv(env, "SDKROOT"); sdk == "" {
		if sdk = SDKRootWithDeveloperTools(lookupEnv(env, "PATH")); sdk != "" {
			env = append(env, "SDKROOT="+sdk)
		}
	}

	env = append(env, buildEnvironment(paths.temp, paths.cache)...)
	env = append(env,
		"GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0",
		// The user's Git configuration can hold credentials and is not
		// readable; the tools must not look for it.
		"GIT_CONFIG_GLOBAL=/dev/null", "XDG_CONFIG_HOME="+filepath.Join(paths.temp, "config"),
	)
	return append(env, ScopedGitEnvironment()...)
}

// PathWithDeveloperTools puts the active developer directory's tools in front
// of /usr/bin in path. Apple's shims in /usr/bin (git, clang, swift, …)
// look the tool up through xcrun, whose cache in the user's temporary
// directory the host sandbox does not let them write, and print an error
// for each call. The tools are the ones the shims would run.
func PathWithDeveloperTools(path string) string {
	_, tools := developerTools()
	entries := filepath.SplitList(path)
	index := slices.Index(entries, "/usr/bin")
	if index < 0 || len(tools) == 0 {
		return path
	}
	return strings.Join(slices.Concat(entries[:index], tools, entries[index:]), string(filepath.ListSeparator))
}

// developerTools returns the active developer directory and its tool
// directories, or nothing when the sandbox cannot read the directory.
func developerTools() (string, []string) {
	developer := os.Getenv("DEVELOPER_DIR")
	if developer == "" {
		developer, _ = os.Readlink("/private/var/db/xcode_select_link")
	}
	if !developerDirectory.MatchString(developer) {
		return "", nil
	}
	var tools []string
	for _, dir := range []string{"usr/bin", "Toolchains/XcodeDefault.xctoolchain/usr/bin"} {
		if info, err := os.Stat(filepath.Join(developer, dir)); err == nil && info.IsDir() {
			tools = append(tools, filepath.Join(developer, dir))
		}
	}
	return developer, tools
}

// SDKRootWithDeveloperTools returns the macOS SDK of the active developer
// directory when PathWithDeveloperTools puts that directory's tools in front
// of /usr/bin in path, else "". Only Apple's /usr/bin shim sets the SDK; the
// developer directory's own clang finds no headers (stdlib.h) without
// SDKROOT. The SDK is looked up without xcrun.
func SDKRootWithDeveloperTools(path string) string {
	if PathWithDeveloperTools(path) == path {
		return ""
	}
	developer, _ := developerTools()
	return macOSSDK(developer)
}

// macOSSDK returns the macOS SDK of a developer directory, or "".
func macOSSDK(developer string) string {
	for _, sdk := range []string{
		filepath.Join(developer, "Platforms/MacOSX.platform/Developer/SDKs/MacOSX.sdk"),
		filepath.Join(developer, "SDKs/MacOSX.sdk"),
	} {
		if info, err := os.Stat(sdk); err == nil && info.IsDir() {
			return sdk
		}
	}
	return ""
}

// developerDirectory matches developer directories the host sandbox can
// read: Xcode's and the Command Line Tools'.
var developerDirectory = regexp.MustCompile(`^(/Applications/Xcode[^/]*[.]app/Contents/Developer|/Library/Developer/CommandLineTools)/?$`)

// lookupEnv returns the value of name in env.
func lookupEnv(env []string, name string) string {
	value := ""
	for _, entry := range env {
		if found, ok := strings.CutPrefix(entry, name+"="); ok {
			value = found
		}
	}
	return value
}

// usersTemporaryDirectory is the path of the user's temporary directory, T
// in /var/folders, which the host sandbox hides (swiftTemporaryDirectory),
// also by the data volume's firmlink path /System/Volumes/Data/private/var.
// A rule on T alone does not stop lookups below it (macOS 27.0.1), so the
// profile denies T and every path below it. The developer tools look T up
// on every run, which stays unreported; a command's path below T is
// reported, so a run that needed it can ask (Host sandbox denial).
const usersTemporaryDirectory = `^(/System/Volumes/Data)?/private/var/folders/[^/]+/[^/]+/T`

// swiftTemporaryDirectory matches the randomly named directories the Swift
// driver creates in /private/tmp inside the host sandbox, with the exact
// length of their random part; Seatbelt's regular expressions know no
// counted repetition, so it is spelled out.
//
// SwiftPM, Swift Build and the Swift driver keep their work in the user's
// temporary directory whatever TMPDIR says, because Foundation takes it from
// confstr(_CS_DARWIN_USER_TEMP_DIR), and Swift Build starts its tools
// without TMPDIR (checked with Xcode 27.2). The user's own, unsandboxed
// SwiftPM, Swift Build and Xcode runs use the same directory, and
// fsgetpath(2) turns an inode number into a path whatever the read rules
// say; a command could find a running build's directory there and, for
// example, replace the package manifest SwiftPM compiled before SwiftPM runs
// it. So the profile hides the directory: it denies file-test-existence on
// it and everything below it, which fsgetpath also needs, and the dirhelper
// service that creates it. confstr then falls back to TMPDIR, which is the
// private temporary directory, and tools started without TMPDIR fall back
// to /var/tmp or /private/tmp; the Swift driver's link step lands in
// /private/tmp/TemporaryDirectory.<6>. Concurrent host sandbox runs of
// different workers share those directories, which stays between sandboxes.
// No path below the user's temporary directory resolves in the sandbox.
var swiftTemporaryDirectory = `^/private/tmp/TemporaryDirectory[.]` + randomPart(6) + `(/|$)`

// randomPart matches a random name part of length characters.
func randomPart(length int) string {
	return strings.Repeat("[A-Za-z0-9]", length)
}

// developerToolsCache matches the developer tools' caches in the user's
// cache directory.
const developerToolsCache = `^/private/var/folders/[^/]+/[^/]+/C/com[.]apple[.]DeveloperTools/`

// hostReadAllowlist returns the SBPL filters of what a command may read:
// the worktree and the private directories, the shared Git directory, the
// worker's read paths, system and toolchain resources, JDKs, and the Go,
// SwiftPM and Maven caches, which can hold private modules (javaReadPaths).
func hostReadAllowlist(paths hostPaths) []string {
	home := func(path string) string { return filepath.Join(paths.home, path) }

	subpaths := []string{
		paths.worktree, paths.temp, paths.cache, filepath.Join(paths.marker, "run"),
		"/System", "/usr", "/bin", "/sbin", "/private/etc", "/private/var/db/timezone", "/dev/fd",
		"/Library/Apple", "/Library/Developer", "/Library/Frameworks", "/Library/Preferences/Logging",
		home("Library/Caches/org.swift.swiftpm"), home("Library/org.swift.swiftpm"), home(".swiftpm"),
		home("Library/Caches/com.apple.DeveloperTools"), home("Library/Developer/DVTDownloads/Assets"),
	}
	// Homebrew's toolchain, not its var (databases, logs) or etc (service
	// configuration).
	for _, dir := range []string{"bin", "sbin", "lib", "include", "share", "opt", "Cellar", "Frameworks", "libexec"} {
		subpaths = append(subpaths, filepath.Join("/opt/homebrew", dir))
	}
	if paths.common != "" {
		subpaths = append(subpaths, paths.common)
	}
	subpaths = append(subpaths, paths.read...)
	subpaths = append(subpaths, goDirectories(paths)...)
	javaSubpaths, javaLiterals := javaReadPaths(paths)
	subpaths = append(subpaths, javaSubpaths...)

	literals := []string{
		"/", "/opt", "/opt/homebrew", "/dev/null", "/dev/zero", "/dev/random", "/dev/urandom", "/dev/tty", "/dev/dtracehelper", "/dev/autofs_nowait",
		"/private/var/db/xcode_select_link",
		"/Library/Preferences/.GlobalPreferences.plist", "/Library/Preferences/com.apple.dt.Xcode.plist",
		"/Library/Preferences/com.apple.networkd.plist",
		home(".CFUserTextEncoding"),
		home("Library/Preferences/.GlobalPreferences.plist"), home("Library/Preferences/.GlobalPreferences_m.plist"),
		home("Library/Developer/Xcode/XcodeToMetalToolchainIndexMapping.plist"),
	}
	literals = append(literals, javaLiterals...)

	var filters []string
	for _, path := range subpaths {
		filters = append(filters, "(subpath "+strconv.Quote(path)+")")
	}
	for _, path := range literals {
		if safePath.MatchString(path) {
			filters = append(filters, "(literal "+strconv.Quote(path)+")")
		}
	}
	return append(filters,
		`(regex #"^/Applications/Xcode[^/]*[.]app(/|$)")`,
		`(regex #"^`+regexPath(home("Library/Preferences/ByHost"))+`/[.]GlobalPreferences[.][0-9A-F-]+[.]plist$")`,
		`(regex #"`+developerToolsCache+`")`,
		`(regex #"`+swiftTemporaryDirectory+`")`,
	)
}

// goDirectories returns the Go installation and module cache the command
// uses, if the profile can express them. A Go root must contain the runtime
// sources, so a GOPATH holding a go binary does not become readable.
func goDirectories(paths hostPaths) []string {
	var roots []string
	if root := lookupEnv(paths.env, "GOROOT"); root != "" {
		roots = append(roots, root)
	}
	if goBinary, err := exec.LookPath("go"); err == nil {
		if resolved, err := filepath.EvalSymlinks(goBinary); err == nil {
			roots = append(roots, filepath.Dir(filepath.Dir(resolved)))
		}
	}

	var dirs []string
	for _, root := range roots {
		if _, err := os.Stat(filepath.Join(root, "src", "runtime", "runtime.go")); err == nil {
			dirs = append(dirs, root)
		}
	}

	modules := lookupEnv(paths.env, "GOMODCACHE")
	if modules == "" {
		gopath, _, _ := strings.Cut(lookupEnv(paths.env, "GOPATH"), string(filepath.ListSeparator))
		if gopath == "" {
			gopath = filepath.Join(paths.home, "go")
		}
		modules = filepath.Join(gopath, "pkg", "mod")
	}
	dirs = append(dirs, modules)

	var expressible []string
	for _, dir := range dirs {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			dir = resolved
		}
		if filepath.IsAbs(dir) && safePath.MatchString(dir) && dir != "/" && dir != paths.home {
			expressible = append(expressible, dir)
		}
	}
	return expressible
}

// hostMachServices are the system services a build or test may look up:
// user and group lookups, notifications and logging.
// Every other service is denied, among them those that reach the network
// for a client (nsurlsessiond), read data outside the allowlist (the
// pasteboard, Spotlight, the keychain) or start programs outside the
// sandbox (LaunchServices, CoreSimulator).
var hostMachServices = []string{
	"com.apple.system.opendirectoryd.libinfo", "com.apple.system.opendirectoryd.membership",
	"com.apple.system.notification_center",
	"com.apple.logd", "com.apple.system.logger",
}

// hostQuietServices are denied without a report: the developer tools look
// them up on every run and work without them (checked with go test and
// swift test on macOS 27.0.1, Xcode 27.2). Reporting them would make every
// build look denied. The dirhelper would create the user's temporary
// directory, which the profile hides (swiftTemporaryDirectory).
var hostQuietServices = []string{
	"com.apple.lsd.modifydb", "com.apple.lsd.mapdb", "com.apple.coreservices.quarantine-resolver",
	"com.apple.CoreServices.coreservicesd", "com.apple.DiskArbitration.diskarbitrationd",
	"com.apple.distributed_notifications@Uv3", "com.apple.FSEvents", "com.apple.SystemConfiguration.configd",
	"com.apple.metadata.mds", "com.apple.security.syspolicy", "com.apple.security.syspolicy.exec",
	"com.apple.analyticsd", "com.apple.bsd.dirhelper", "com.apple.mobileassetd.v2", "com.apple.diagnosticd",
}

// hostProfile builds the host sandbox profile. Every reported denial
// carries tag, so the run can find its own denials in the system log.
func hostProfile(paths hostPaths, tag string) (string, error) {
	git, err := WorkerGitRules(paths.worktree, paths.temp, paths.common)
	if err != nil {
		return "", err
	}

	quote := strconv.Quote
	home := func(path string) string { return filepath.Join(paths.home, path) }
	run := filepath.Join(paths.marker, "run")

	// Tools list the directories above their working directory; the names
	// there are not the command's business, nor worth a report.
	private := []string{paths.worktree, paths.temp, paths.cache, run}
	var ancestors []string
	for _, dir := range append(private, paths.home) {
		for parent := dir; parent != "/"; parent = filepath.Dir(parent) {
			readable := slices.ContainsFunc(private, func(dir string) bool {
				return parent == dir || strings.HasPrefix(parent, dir+"/")
			})
			if !readable {
				ancestors = append(ancestors, parent)
			}
		}
	}

	// The worktree and the private directories themselves cannot be removed,
	// moved or replaced: a link in their place would make the next run's
	// profile allow writes where it points.
	profile := `(version 1)
(allow default)
(deny network*)
` + localhostRules(paths.ports) + `(deny file-read-data file-read-xattr)
(allow file-read-data file-read-xattr ` + strings.Join(hostReadAllowlist(paths), " ") + `)
(deny file-read-data file-read-xattr (subpath "/usr/local/var") (subpath "/usr/local/etc"))
(deny file-write*)
(allow file-write* (subpath ` + quote(paths.worktree) + `) (subpath ` + quote(paths.temp) + `) (subpath ` + quote(paths.cache) + `)
  (subpath ` + quote(run) + `) (literal "/dev/null") (literal "/dev/tty") (literal "/dev/dtracehelper")
  (regex #"` + swiftTemporaryDirectory + `"))
(deny file-write-unlink (literal ` + quote(run) + `))
(deny file-write-unlink file-write-create (literal ` + quote(paths.worktree) + `) (literal ` + quote(paths.temp) + `) (literal ` + quote(paths.cache) + `))
(deny mach-lookup)
(allow mach-lookup ` + filters("global-name", hostMachServices...) + `)
(deny mach-lookup (global-name-regex #"^com\.apple\.CoreSimulator\."))
(deny user-preference-read)
(allow user-preference-read ` + filters("preference-domain", "kCFPreferencesAnyApplication", "com.apple.dt.Xcode", "com.apple.dt.xcodebuild") + `)
(deny signal)
(allow signal (target same-sandbox))
(deny file-test-existence (regex #"` + usersTemporaryDirectory + `/"))
` + git + `(deny file-write* (regex #"^` + regexPath(paths.worktree) + `/[.][gG][iI][tT](/|$)"))
` + EscapeRules() + jvmAttachRules(paths.temp)
	// After every rule that allows reading, also a read path that holds it.
	profile += envFileDenial(paths)
	ghStores, err := GitHubConfigStores(paths.home)
	if err != nil {
		return "", err
	}
	for _, store := range ghStores {
		profile += denyRead(store)
	}

	// The quiet rules come last, so they decide. xcrun falls back to
	// /private/tmp for its lookup cache (xcrun_db, xcrun_db-<suffix> in older
	// versions), which the user's own tools may read; it stays unreadable and
	// unwritable there too, without a report.
	profile += `(deny file-read-data file-read-xattr file-write* (subpath ` + quote(home("Library/Application Support/go/telemetry")) + `) (with no-report))
(deny file-read-data file-read-xattr ` + filters("literal", ancestors...) + ` (with no-report))
(deny file-read-data file-read-xattr ` + filters("literal", home("Library/Preferences/com.apple.dt.xcodebuild.plist"),
		home("Library/Preferences/com.apple.dt.Xcode.plist"), home("Library/Preferences/com.apple.CoreSimulator.plist")) + `
  (subpath ` + quote(home("Library/Preferences/com.apple.LaunchServices")) + `) (with no-report))
(deny file-write* (regex #"` + developerToolsCache + `")
  ` + filters("subpath", home("Library/Caches/org.swift.swiftpm"), home("Library/org.swift.swiftpm"), home(".swiftpm")) + `
  (subpath ` + quote(home("Library/Caches/com.apple.DeveloperTools")) + `) (subpath "/private/var/tmp/swift-generated-sources") (with no-report))
(deny user-preference-read (preference-domain "com.apple.CoreSimulator") (with no-report))
(deny job-creation (with no-report))
(deny file-test-existence (regex #"` + usersTemporaryDirectory + `$") (with no-report))
(deny file-read-data file-write* (regex #"^/private/tmp/xcrun_db(-|$)") (with no-report))
(deny mach-lookup ` + filters("global-name", hostQuietServices...) + ` (with no-report))
`
	return tagDenials(profile, tag), nil
}

// localhostRules let a command connect over TCP to localhost on each port.
// Seatbelt's localhost covers 127.0.0.1, ::1 and the Mac's own interface
// addresses, not the rest of 127.0.0.0/8 (measured on macOS 27); it cannot
// express loopback alone. Name resolution of localhost needs no
// mDNSResponder, whose socket stays closed (EscapeRules).
func localhostRules(ports []int) string {
	var rules strings.Builder
	for _, port := range ports {
		rules.WriteString(`(allow network-outbound (remote tcp "localhost:` + strconv.Itoa(port) + `"))
`)
	}
	return rules.String()
}

// filters writes one SBPL filter of kind for each value.
func filters(kind string, values ...string) string {
	var written []string
	for _, value := range values {
		written = append(written, "("+kind+" "+strconv.Quote(value)+")")
	}
	return strings.Join(written, " ")
}

// tagDenials adds a message with tag to every deny rule that does not
// already say whether and how it reports.
func tagDenials(profile, tag string) string {
	var tagged strings.Builder
	depth, start := 0, 0
	inString, escaped := false, false
	for i := 0; i < len(profile); i++ {
		c := profile[i]
		switch {
		case inString:
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
		case c == '"':
			inString = true
		case c == '(':
			if depth == 0 {
				tagged.WriteString(profile[start:i])
				start = i
			}
			depth++
		case c == ')':
			depth--
			if depth == 0 {
				form := profile[start : i+1]
				if strings.HasPrefix(form, "(deny") && !strings.Contains(form, "(with ") {
					form = form[:len(form)-1] + " (with message " + strconv.Quote(tag) + "))"
				}
				tagged.WriteString(form)
				start = i + 1
			}
		}
	}
	tagged.WriteString(profile[start:])
	return tagged.String()
}

// envFileDenial keeps the run's env file unreadable. A profile appends it
// after every rule that allows reading; a profile that widens the host
// profile appends it again after its own rules.
func envFileDenial(paths hostPaths) string {
	if paths.envFile == "" {
		return ""
	}
	return `(deny file-read-data file-read-xattr (literal ` + strconv.Quote(paths.envFile) + `))
`
}
