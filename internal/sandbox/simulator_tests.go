package sandbox

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// simulatorTestActions are the xcodebuild actions a repository's list of
// simulator tests may name: a test run and its two halves.
var simulatorTestActions = map[string]bool{"test": true, "test-without-building": true, "build-for-testing": true}

var errNotSimulatorTest = errors.New("only xcodebuild test, test-without-building and build-for-testing can be simulator tests")

// ParseSimulatorTestPattern reads one line of a repository's simulator
// tests, such as "xcodebuild test *": the grant pattern language and its
// rules, limited to xcodebuild with a test action. xcrun and simctl are
// never allowed, as for every grant.
func ParseSimulatorTestPattern(line string) (Pattern, error) {
	pattern, err := ParsePattern(line)
	if err != nil {
		return Pattern{}, err
	}
	if pattern.words[0] != "xcodebuild" || !simulatorTestActions[pattern.words[1]] {
		return Pattern{}, errNotSimulatorTest
	}
	return pattern, nil
}

// SimulatorTestInvocation checks a command a Codex writer asks the service
// to run as a simulator test, in cwd: a single xcodebuild command that
// Grantable accepts (program and path arguments inside the worktree), with
// a test action and only simulator destinations.
func SimulatorTestInvocation(command, cwd string, scope Scope) (Invocation, error) {
	invocation, err := Grantable(command, cwd, scope)
	if err != nil {
		return Invocation{}, err
	}
	words := invocation.words
	if words[0] != "xcodebuild" || len(words) < 2 || !simulatorTestActions[words[1]] {
		return Invocation{}, errNotSimulatorTest
	}

	destinations := 0
	for index, word := range words {
		if word != "-destination" {
			continue
		}
		if index+1 == len(words) || !strings.Contains(words[index+1], "Simulator") {
			return Invocation{}, errors.New("every -destination must be a simulator destination, such as 'platform=iOS Simulator,name=iPhone 17'")
		}
		destinations++
	}
	if destinations == 0 {
		return Invocation{}, errors.New("a simulator test needs a simulator destination, such as -destination 'platform=iOS Simulator,name=iPhone 17'")
	}
	return invocation, nil
}

// simulatorTestServices are the Mach services a simulator test needs beyond
// the host profile's and CoreSimulator's (ADR 0013): power management,
// without which xcodebuild test refuses to start ("Failed to prevent
// system sleep"), and the Instruments arbiter, through which xcodebuild's
// service hub reaches the test runner.
var simulatorTestServices = []string{"com.apple.PowerManagement.control", "com.apple.dt.instruments.dtarbiter.xpc"}

// instrumentsSecurityService authorizes xcodebuild's service hub
// (DTServiceHub); without it the hub fails ("failed to bless service hub")
// and the test runner hangs before it connects.
const instrumentsSecurityService = "com.apple.dt.instruments.dtsecurity.xpc"

// testManagerSocket is the socket of the user's testmanagerd, which
// connects xcodebuild with the test runner in the simulator.
const testManagerSocket = `^/private/var/tmp/com[.]apple[.]launchd[.][^/]+/com[.]apple[.]testmanagerd[.]unix-domain[.]socket$`

// simulatorTestRules widen the host profile for a simulator test, as
// measured with xcodebuild test on macOS 27 and Xcode 27 (ADR 0013). Still
// no network and no writes outside the worktree and the private
// directories, but:
//   - the CoreSimulator, power management, Instruments arbiter and
//     Instruments security services, and testmanagerd's socket;
//   - reads of the simulators and their runtimes;
//   - a pseudo-terminal of its own, which xcodebuild opens for the test
//     runner's output;
//   - signals to processes outside the sandbox, and process information
//     of processes Seatbelt counts as "others", among them the test runner
//     that CoreSimulator started: xcodebuild checks that it still runs. A
//     command can also end another process of the user; the arguments and
//     environment of the user's processes stay closed (ProcessRules,
//     TestSimulatorTestRulesKeepOtherProcessesArgumentsClosed);
//   - the temporary files the asset catalog compiler's agent creates in
//     /private/tmp when it does not get the private TMPDIR.
func simulatorTestRules(paths hostPaths) string {
	quote := strconv.Quote
	uuid := strings.Join([]string{hexPart(8), hexPart(4), hexPart(4), hexPart(4), hexPart(12)}, "-")
	return `(allow mach-lookup (global-name-regex #"^com\.apple\.CoreSimulator\.") ` + filters("global-name", simulatorTestServices...) + `
  (xpc-service-name ` + quote(instrumentsSecurityService) + `))
(allow network-outbound (regex #"` + testManagerSocket + `"))
(allow file-read-data file-read-xattr (subpath ` + quote(filepath.Join(paths.home, "Library/Developer/CoreSimulator")) + `)
  (literal ` + quote(filepath.Join(paths.home, "Library/Developer/Xcode/SDKToSimulatorIndexMapping.plist")) + `)
  (subpath "/private/var/run/com.apple.security.cryptexd/mnt"))
(allow file-read-data file-write-data (literal "/dev/ptmx")
  (require-all (regex #"^/dev/ttys[0-9]+$") (extension "com.apple.sandbox.pty")))
(allow signal (require-not (target same-sandbox)))
(allow process-info-pidinfo (target others))
(allow file-read-data file-read-xattr file-write* (regex #"^/private/tmp/` + uuid + `(/|$)")
  (regex #"^/private/tmp/Untitled-` + randomPart(8) + `[.]uicatalog(-journal)?(/|$)"))
`
}

// hexPart matches length upper-case hexadecimal digits.
func hexPart(length int) string {
	return strings.Repeat("[0-9A-F]", length)
}

func simulatorTestProfile(paths hostPaths, tag string) (string, error) {
	profile, err := hostProfile(paths, tag)
	if err != nil {
		return "", err
	}
	return profile + tagDenials(simulatorTestRules(paths)+envFileDenial(paths), tag), nil
}

// RunSimulatorTest runs a simulator test the service checked
// (SimulatorTestInvocation) like RunCommand, in the host profile widened
// by simulatorTestRules. Core Foundation sees a home in the private
// temporary directory, so SwiftPM keeps its caches there rather than in
// the user's, which the profile does not let it write; the simulators stay
// where CoreSimulator keeps them.
//
// Processes CoreSimulator starts in a simulator, the test runner and the
// app under test among them, run outside Seatbelt: code a listed test runs
// there can write anywhere the user can (docs/worktree-commands.md).
func RunSimulatorTest(ctx context.Context, command HostCommand) (CommandRun, error) {
	return runHostCommand(ctx, command, simulatorTestProfile, func(paths *hostPaths) error {
		home := filepath.Join(paths.temp, "simulator-home")
		developer := filepath.Join(home, "Library", "Developer")
		for _, dir := range []string{filepath.Join(home, "Library", "Caches"), developer} {
			if err := os.MkdirAll(dir, 0700); err != nil {
				return err
			}
		}
		link := filepath.Join(developer, "CoreSimulator")
		if err := os.Remove(link); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := os.Symlink(filepath.Join(paths.home, "Library", "Developer", "CoreSimulator"), link); err != nil {
			return err
		}
		// xcodebuild can build for the wrong platform with an SDKROOT the
		// service added (hostEnvironment); the user's own stays.
		if os.Getenv("SDKROOT") == "" {
			paths.env = slices.DeleteFunc(paths.env, func(entry string) bool { return strings.HasPrefix(entry, "SDKROOT=") })
		}
		paths.env = append(paths.env, "CFFIXED_USER_HOME="+home,
			"SWIFTPM_MODULECACHE_OVERRIDE="+filepath.Join(paths.cache, "clang-module-cache"))
		return nil
	})
}
