package local

import (
	"context"
	"embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// The Swift source, Info.plist and icon of Better Orchestrator.app, the sender
// of the notifications the service shows itself. The service builds the app
// from these files on first need.
//
// Whoever changes one of these files raises CFBundleVersion in Info.plist: it
// is the build version, and a service rebuilds the installed app only when its
// own build version is higher (TestNotifierBuildVersionCoversItsSource fails
// until it is).
//
//go:embed notifier/main.swift notifier/Info.plist notifier/AppIcon.icns
var notifierSource embed.FS

const (
	notifierAppName    = "Better Orchestrator.app"
	notifierExecutable = "better-orchestrator-notifier"
	notifierBundleID   = "io.github.jphwwu.better-orchestrator"

	notifierBuildTimeout = 2 * time.Minute
	// notifierVerifyTimeout bounds the check of an installed app's signature.
	notifierVerifyTimeout = 10 * time.Second
	// stagingMaxAge is how old a leftover staging directory of a crashed build
	// must be before the next build removes it.
	stagingMaxAge = 10 * time.Minute

	launcherName = "open-tui.command"
)

var (
	buildVersionPattern = regexp.MustCompile(`(<key>CFBundleVersion</key>\s*<string>)(\d+)(</string>)`)
	bundleIDPattern     = regexp.MustCompile(`(<key>CFBundleIdentifier</key>\s*<string>)[^<]*(</string>)`)
)

// notifierApp builds, installs and starts Better Orchestrator.app. Every
// service on the Mac shares one installed app, so a service never replaces an
// app of a higher build version, and only the shared service writes the
// launcher script.
type notifierApp struct {
	// directory holds the app and the launcher script, under the user's home.
	directory string
	// executable is this service's own binary, which the launcher script runs
	// as the TUI.
	executable string
	// writesLauncher is set for the shared service. Another service uses the
	// launcher it finds and never changes it, so the script does not flip
	// between binaries.
	writesLauncher bool
	// bundleID and version default to the app's own; tests build with others.
	bundleID string
	version  int
	// run starts a build tool; tests replace it.
	run func(ctx context.Context, name string, args ...string) error

	// Tests shorten these; zero means the default.
	postTimeout time.Duration
	maxHelpers  int
	now         func() time.Time

	mu sync.Mutex
	// failure is why the app could not be built; the service does not try
	// again before it restarts.
	failure error

	posting posting
}

func newNotifierApp(shared bool) (*notifierApp, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return &notifierApp{
		directory:      filepath.Join(home, "Library", "Application Support", "better-orchestrator"),
		executable:     executable,
		writesLauncher: shared,
		run:            runBuildTool,
	}, nil
}

func runBuildTool(ctx context.Context, name string, args ...string) error {
	output, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w: %s", filepath.Base(name), err, tail(output))
	}
	return nil
}

// tail keeps the end of a tool's output, where its error is.
func tail(output []byte) string {
	const limit = 400
	text := strings.TrimSpace(string(output))
	if len(text) > limit {
		text = "..." + text[len(text)-limit:]
	}
	return text
}

func (a *notifierApp) appPath() string {
	return filepath.Join(a.directory, notifierAppName)
}

func (a *notifierApp) executablePath() string {
	return filepath.Join(a.appPath(), "Contents", "MacOS", notifierExecutable)
}

func (a *notifierApp) infoPlistPath() string {
	return filepath.Join(a.appPath(), "Contents", "Info.plist")
}

// embeddedBuildVersion is the build version of the source in this binary.
func embeddedBuildVersion() (int, error) {
	plist, err := notifierSource.ReadFile("notifier/Info.plist")
	if err != nil {
		return 0, err
	}
	match := buildVersionPattern.FindSubmatch(plist)
	if match == nil {
		return 0, fmt.Errorf("notifier/Info.plist has no numeric CFBundleVersion")
	}
	return strconv.Atoi(string(match[2]))
}

func (a *notifierApp) buildVersion() (int, error) {
	if a.version > 0 {
		return a.version, nil
	}
	return embeddedBuildVersion()
}

func (a *notifierApp) bundleIdentifier() string {
	if a.bundleID != "" {
		return a.bundleID
	}
	return notifierBundleID
}

// installedVersion is the build version of the installed app, or zero when the
// app is missing or broken: without its executable or Info.plist, or with a
// signature that does not verify.
func (a *notifierApp) installedVersion(ctx context.Context) int {
	if info, err := os.Stat(a.executablePath()); err != nil || info.IsDir() {
		return 0
	}
	plist, err := os.ReadFile(a.infoPlistPath())
	if err != nil {
		return 0
	}
	match := buildVersionPattern.FindSubmatch(plist)
	if match == nil {
		return 0
	}
	version, err := strconv.Atoi(string(match[2]))
	if err != nil {
		return 0
	}

	ctx, cancel := context.WithTimeout(ctx, notifierVerifyTimeout)
	defer cancel()
	if err := a.run(ctx, "/usr/bin/codesign", "--verify", "--strict", a.appPath()); err != nil {
		return 0
	}
	return version
}

// ensureInstalled returns the path of the app's executable. It builds the app
// when it is missing, broken or of a lower build version than this binary's
// source, and uses the installed one otherwise, also when it is newer: a
// service of another build never takes it back.
func (a *notifierApp) ensureInstalled(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	version, err := a.buildVersion()
	if err != nil {
		return "", err
	}
	installed := a.installedVersion(ctx)
	if installed >= version {
		return a.executablePath(), nil
	}

	// An older app that works still beats the osascript fallback.
	if a.failure == nil {
		a.failure = a.install(ctx, version)
	}
	if a.failure != nil && installed == 0 {
		return "", a.failure
	}
	return a.executablePath(), nil
}

// install builds the app next to its final place and moves it there, under a
// file lock, so two services starting together build it once.
func (a *notifierApp) install(ctx context.Context, version int) error {
	if err := os.MkdirAll(a.directory, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(a.directory, "install.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return err
	}
	defer unix.Flock(int(lock.Fd()), unix.LOCK_UN)

	// Another service may have built it, or built a newer one, while this one
	// waited for the lock.
	if a.installedVersion(ctx) >= version {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, notifierBuildTimeout)
	defer cancel()
	// Without developer tools, swiftc would open a dialog that offers to
	// install them; xcode-select does not.
	if err := a.run(ctx, "/usr/bin/xcode-select", "-p"); err != nil {
		return fmt.Errorf("no Swift toolchain: %w", err)
	}

	a.sweepStaging()
	staging, err := os.MkdirTemp(a.directory, ".build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)

	app := filepath.Join(staging, notifierAppName)
	executable := filepath.Join(app, "Contents", "MacOS", notifierExecutable)
	if err := a.stage(staging, app, executable); err != nil {
		return err
	}

	if err := a.run(ctx, "/usr/bin/swiftc", "-O", "-swift-version", "5", "-o", executable, filepath.Join(staging, "main.swift")); err != nil {
		return fmt.Errorf("build Better Orchestrator.app: %w", err)
	}
	// An ad-hoc signature is enough for an app that runs on the Mac that built it.
	if err := a.run(ctx, "/usr/bin/codesign", "--force", "--sign", "-", "--identifier", a.bundleIdentifier(), app); err != nil {
		return fmt.Errorf("sign Better Orchestrator.app: %w", err)
	}

	if err := os.RemoveAll(a.appPath()); err != nil {
		return err
	}
	return os.Rename(app, a.appPath())
}

// stage writes the source and the bundle's files into staging.
func (a *notifierApp) stage(staging, app, executable string) error {
	for _, directory := range []string{filepath.Dir(executable), filepath.Join(app, "Contents", "Resources")} {
		if err := os.MkdirAll(directory, 0755); err != nil {
			return err
		}
	}

	version, err := a.buildVersion()
	if err != nil {
		return err
	}
	plist, err := notifierSource.ReadFile("notifier/Info.plist")
	if err != nil {
		return err
	}
	plist = bundleIDPattern.ReplaceAll(plist, []byte("${1}"+a.bundleIdentifier()+"${2}"))
	plist = buildVersionPattern.ReplaceAll(plist, []byte("${1}"+strconv.Itoa(version)+"${3}"))

	files := map[string][]byte{filepath.Join(app, "Contents", "Info.plist"): plist}
	for name, destination := range map[string]string{
		"notifier/main.swift":   filepath.Join(staging, "main.swift"),
		"notifier/AppIcon.icns": filepath.Join(app, "Contents", "Resources", "AppIcon.icns"),
	} {
		content, err := notifierSource.ReadFile(name)
		if err != nil {
			return err
		}
		files[destination] = content
	}

	for path, content := range files {
		if err := os.WriteFile(path, content, 0644); err != nil {
			return err
		}
	}
	return nil
}

// sweepStaging removes what a build or launcher write that crashed left in the
// install directory.
func (a *notifierApp) sweepStaging() {
	entries, err := os.ReadDir(a.directory)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), ".build-") && !strings.HasPrefix(entry.Name(), ".open-tui-") {
			continue
		}
		if info, err := entry.Info(); err == nil && a.clock().Sub(info.ModTime()) > stagingMaxAge {
			_ = os.RemoveAll(filepath.Join(a.directory, entry.Name()))
		}
	}
}

func (a *notifierApp) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

// launcher returns the script that opens the TUI in Terminal.app, which runs a
// .command file in a new window without a permission to control it. The shared
// service writes it; another service uses an executable script it finds.
func (a *notifierApp) launcher() (string, bool) {
	path := filepath.Join(a.directory, launcherName)
	if !a.writesLauncher {
		info, err := os.Stat(path)
		return path, err == nil && info.Mode().Perm()&0100 != 0
	}
	return path, a.writeLauncher(path) == nil
}

// writeLauncher makes the script run this binary. It leaves a script that is
// right and executable alone and replaces any other atomically.
func (a *notifierApp) writeLauncher(path string) error {
	script := "#!/bin/zsh\nexec " + shellQuote(a.executable) + " tui\n"
	if existing, err := os.ReadFile(path); err == nil && string(existing) == script {
		if info, err := os.Stat(path); err == nil && info.Mode().Perm() == 0700 {
			return nil
		}
	}

	if err := os.MkdirAll(a.directory, 0700); err != nil {
		return err
	}
	staged, err := os.CreateTemp(a.directory, ".open-tui-")
	if err != nil {
		return err
	}
	defer os.Remove(staged.Name())
	if _, err := staged.WriteString(script); err != nil {
		staged.Close()
		return err
	}
	if err := staged.Close(); err != nil {
		return err
	}
	if err := os.Chmod(staged.Name(), 0700); err != nil {
		return err
	}
	return os.Rename(staged.Name(), path)
}
