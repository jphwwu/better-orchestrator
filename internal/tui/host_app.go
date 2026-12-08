package tui

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	goruntime "runtime"
	"strconv"
	"strings"
	"time"
)

// appBundle is what host app detection needs to know about an app.
type appBundle struct {
	ID string
	// Background is set for an app without windows of its own, such as a
	// command-line tool packaged as an app, which no click can bring forward.
	Background bool
}

// hostAppSources are the facts host app detection reads, so tests can supply
// their own.
type hostAppSources struct {
	getenv func(string) string
	// ancestors lists the executables of the TUI's parent processes, the
	// nearest first.
	ancestors func() []string
	// bundle reads the Info.plist of the app at a path.
	bundle func(appPath string) (appBundle, bool)
}

func systemHostAppSources() hostAppSources {
	return hostAppSources{getenv: os.Getenv, ancestors: processAncestors, bundle: readAppBundle}
}

// terminalProgramApps maps the TERM_PROGRAM of terminals that set it to their
// bundle IDs. The Claude desktop app and Terminal.app do not both set it
// reliably, which is why detection looks at the process chain first.
var terminalProgramApps = map[string]string{
	"Apple_Terminal": "com.apple.Terminal",
	"iTerm.app":      "com.googlecode.iterm2",
	"ghostty":        "com.mitchellh.ghostty",
	"WezTerm":        "com.github.wez.wezterm",
	"vscode":         "com.microsoft.VSCode",
}

// detectHostApp names the app that hosts the TUI, by bundle ID, so a click on
// a notification can bring it to the front. The first app with windows in the
// process chain wins: it is the one whose terminal runs the TUI, also inside
// the Claude desktop app, whose helper processes sit inside its bundle. A TUI
// started under tmux or screen, which detach from the terminal, falls back to
// the app that launched the environment (__CFBundleIdentifier) and then to
// TERM_PROGRAM. It returns an empty string for an unknown host.
func detectHostApp(sources hostAppSources) string {
	seen := make(map[string]bool)
	for _, executable := range sources.ancestors() {
		appPath := outermostAppBundle(executable)
		if appPath == "" || seen[appPath] {
			continue
		}
		seen[appPath] = true

		if bundle, ok := sources.bundle(appPath); ok && bundle.ID != "" && !bundle.Background {
			return bundle.ID
		}
	}

	if id := sources.getenv("__CFBundleIdentifier"); id != "" {
		return id
	}
	return terminalProgramApps[sources.getenv("TERM_PROGRAM")]
}

// outermostAppBundle returns the path of the app that contains an executable,
// or an empty string for an executable outside any app. Helpers nested in an
// app's Frameworks folder belong to the outer app.
func outermostAppBundle(executable string) string {
	const suffix = ".app/"
	index := strings.Index(executable, suffix)
	if index < 0 {
		return ""
	}
	return executable[:index+len(".app")]
}

type processEntry struct {
	parent     int
	executable string
}

// parseProcessTable reads the output of ps -axo pid=,ppid=,comm=.
func parseProcessTable(table string) map[int]processEntry {
	processes := make(map[int]processEntry)
	scanner := bufio.NewScanner(strings.NewReader(table))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 3 {
			continue
		}
		pid, pidErr := strconv.Atoi(fields[0])
		parent, parentErr := strconv.Atoi(fields[1])
		if pidErr != nil || parentErr != nil {
			continue
		}

		// The command is the rest of the line, so a path with spaces stays whole.
		line := strings.TrimSpace(scanner.Text())
		line = strings.TrimSpace(strings.TrimPrefix(line, fields[0]))
		line = strings.TrimSpace(strings.TrimPrefix(line, fields[1]))
		processes[pid] = processEntry{parent: parent, executable: line}
	}
	return processes
}

// ancestorPaths lists the executables of a process's parents, the nearest
// first, and stops at the root or at a process it already visited.
func ancestorPaths(processes map[int]processEntry, pid int) []string {
	var paths []string
	visited := map[int]bool{pid: true}
	for {
		parent := processes[pid].parent
		entry, ok := processes[parent]
		if !ok || parent <= 0 || visited[parent] {
			return paths
		}
		visited[parent] = true
		paths = append(paths, entry.executable)
		pid = parent
	}
}

func processAncestors() []string {
	if goruntime.GOOS != "darwin" {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	table, err := exec.CommandContext(ctx, "/bin/ps", "-axo", "pid=,ppid=,comm=").Output()
	if err != nil {
		return nil
	}
	return ancestorPaths(parseProcessTable(string(table)), os.Getpid())
}

// readAppBundle reads an app's bundle ID and whether it has windows from its
// Info.plist, with plutil, which ships with macOS. It extracts the three keys
// one by one, so other entries (dates, data) cannot make it skip the app.
func readAppBundle(appPath string) (appBundle, bool) {
	plist := appPath + "/Contents/Info.plist"
	return bundleFromPlist(func(key string) (string, bool) { return extractPlistValue(plist, key) })
}

// bundleFromPlist builds an appBundle from the values of an Info.plist.
func bundleFromPlist(value func(key string) (string, bool)) (appBundle, bool) {
	id, ok := value("CFBundleIdentifier")
	if !ok || id == "" {
		return appBundle{}, false
	}

	background := false
	for _, key := range []string{"LSBackgroundOnly", "LSUIElement"} {
		if text, ok := value(key); ok && plistTrue(text) {
			background = true
		}
	}
	return appBundle{ID: id, Background: background}, true
}

// plistTrue reads a boolean that an Info.plist wrote as a boolean, a number or
// a string.
func plistTrue(text string) bool {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "true", "yes", "1":
		return true
	}
	return false
}

// extractPlistValue prints one key of a plist as plain text; ok is false when
// the key is missing or the file is unreadable.
func extractPlistValue(plist, key string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "/usr/bin/plutil", "-extract", key, "raw", "-o", "-", "--", plist).Output()
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(output)), true
}
