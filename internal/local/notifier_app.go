package local

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// The Swift source, Info.plist and icon of Better Orchestrator.app, the sender
// of the notifications the service shows itself. The service builds the app
// from these files on first need.
//
//go:embed notifier/main.swift notifier/Info.plist notifier/AppIcon.icns
var notifierSource embed.FS

const (
	notifierAppName    = "Better Orchestrator.app"
	notifierExecutable = "better-orchestrator-notifier"
	notifierBundleID   = "io.github.jphwwu.better-orchestrator"
	// notifierHashFile holds the hash of the source an installed app was built
	// from, so a change to the source rebuilds the app.
	notifierHashFile = "source-hash"
	// notifierBuildVersion changes when the build commands change, so that
	// apps built the old way are built again.
	notifierBuildVersion = "1"

	notifierBuildTimeout = 2 * time.Minute
	// notifierPostTimeout bounds the wait for the system to take a
	// notification. The first notification waits for the user's answer to the
	// permission prompt.
	notifierPostTimeout = 2 * time.Minute

	// Exit codes of the app, see notifier/main.swift.
	notifierExitNotAllowed = 3
)

// Notification is one desktop notification the service shows itself.
type Notification struct {
	Title string
	Body  string
	// HostApp is the bundle ID of the app that hosts the connected TUI, empty
	// when it is unknown. A click brings it to the front.
	HostApp string
	// TUIOpen is set when a TUI is connected. With no TUI open and no host
	// app, a click opens the TUI in Terminal.app.
	TUIOpen bool
}

// notifierApp builds, installs and starts Better Orchestrator.app.
type notifierApp struct {
	// directory holds the app and the launcher script, under the user's home.
	directory string
	// executable is this service's own binary, which the launcher script runs
	// as the TUI.
	executable string
	// run starts a build tool; tests replace it.
	run func(ctx context.Context, name string, args ...string) error

	mu sync.Mutex
	// failure is why the app could not be built; the service does not try
	// again before it restarts.
	failure error
}

func newNotifierApp() (*notifierApp, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return &notifierApp{
		directory:  filepath.Join(home, "Library", "Application Support", "better-orchestrator"),
		executable: executable,
		run:        runBuildTool,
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

// sourceHash identifies the files the app is built from.
func sourceHash() (string, error) {
	hash := sha256.New()
	hash.Write([]byte(notifierBuildVersion))
	for _, name := range []string{"notifier/main.swift", "notifier/Info.plist", "notifier/AppIcon.icns"} {
		content, err := notifierSource.ReadFile(name)
		if err != nil {
			return "", err
		}
		hash.Write([]byte(name))
		hash.Write(content)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func (a *notifierApp) upToDate(hash string) bool {
	if info, err := os.Stat(a.executablePath()); err != nil || info.IsDir() {
		return false
	}
	installed, err := os.ReadFile(filepath.Join(a.appPath(), "Contents", "Resources", notifierHashFile))
	return err == nil && string(installed) == hash
}

// ensureInstalled returns the path of the app's executable. It builds the app
// when it is missing or built from other source, and reuses it otherwise.
func (a *notifierApp) ensureInstalled(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.failure != nil {
		return "", a.failure
	}
	hash, err := sourceHash()
	if err != nil {
		return "", err
	}
	if a.upToDate(hash) {
		return a.executablePath(), nil
	}

	if err := a.install(ctx, hash); err != nil {
		a.failure = err
		return "", err
	}
	return a.executablePath(), nil
}

// install builds the app next to its final place and moves it there, under a
// file lock, so two services starting together build it once.
func (a *notifierApp) install(ctx context.Context, hash string) error {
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

	// A second service may have built it while this one waited for the lock.
	if a.upToDate(hash) {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, notifierBuildTimeout)
	defer cancel()
	// Without developer tools, swiftc would open a dialog that offers to
	// install them; xcode-select does not.
	if err := a.run(ctx, "/usr/bin/xcode-select", "-p"); err != nil {
		return fmt.Errorf("no Swift toolchain: %w", err)
	}

	staging, err := os.MkdirTemp(a.directory, ".build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)

	app := filepath.Join(staging, notifierAppName)
	executable := filepath.Join(app, "Contents", "MacOS", notifierExecutable)
	for _, directory := range []string{filepath.Dir(executable), filepath.Join(app, "Contents", "Resources")} {
		if err := os.MkdirAll(directory, 0755); err != nil {
			return err
		}
	}

	source := filepath.Join(staging, "main.swift")
	for name, destination := range map[string]string{
		"notifier/main.swift":   source,
		"notifier/Info.plist":   filepath.Join(app, "Contents", "Info.plist"),
		"notifier/AppIcon.icns": filepath.Join(app, "Contents", "Resources", "AppIcon.icns"),
	} {
		content, err := notifierSource.ReadFile(name)
		if err != nil {
			return err
		}
		if err := os.WriteFile(destination, content, 0644); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(app, "Contents", "Resources", notifierHashFile), []byte(hash), 0644); err != nil {
		return err
	}

	if err := a.run(ctx, "/usr/bin/swiftc", "-O", "-swift-version", "5", "-o", executable, source); err != nil {
		return fmt.Errorf("build Better Orchestrator.app: %w", err)
	}
	// An ad-hoc signature is enough for an app that runs on the Mac that built it.
	if err := a.run(ctx, "/usr/bin/codesign", "--force", "--sign", "-", "--identifier", notifierBundleID, app); err != nil {
		return fmt.Errorf("sign Better Orchestrator.app: %w", err)
	}

	if err := os.RemoveAll(a.appPath()); err != nil {
		return err
	}
	return os.Rename(app, a.appPath())
}

// tuiLauncher writes the script that opens the TUI in Terminal.app and returns
// its path. Terminal runs a .command file in a new window without asking for
// permission to control it.
func (a *notifierApp) tuiLauncher() (string, error) {
	script := "#!/bin/zsh\nexec " + shellQuote(a.executable) + " tui\n"
	path := filepath.Join(a.directory, "open-tui.command")
	if existing, err := os.ReadFile(path); err == nil && string(existing) == script {
		return path, nil
	}

	if err := os.MkdirAll(a.directory, 0700); err != nil {
		return "", err
	}
	staged, err := os.CreateTemp(a.directory, ".open-tui-")
	if err != nil {
		return "", err
	}
	defer os.Remove(staged.Name())
	if _, err := staged.WriteString(script); err != nil {
		staged.Close()
		return "", err
	}
	if err := staged.Close(); err != nil {
		return "", err
	}
	if err := os.Chmod(staged.Name(), 0700); err != nil {
		return "", err
	}
	return path, os.Rename(staged.Name(), path)
}

// post shows the notification through the app, which builds first when it must.
// It returns once the system took the notification. The app then keeps running
// until the user clicks it or its own timeout ends.
func (a *notifierApp) post(ctx context.Context, notification Notification) error {
	executable, err := a.ensureInstalled(ctx)
	if err != nil {
		return err
	}
	return startNotifier(ctx, executable, a.arguments(notification))
}

// arguments are the command line that posts a notification and sets where a
// click leads: the host app of the TUI, or without a TUI, Terminal.app with
// the TUI.
func (a *notifierApp) arguments(notification Notification) []string {
	args := []string{"--title", notification.Title, "--body", notification.Body}
	switch {
	case notification.HostApp != "":
		args = append(args, "--activate", notification.HostApp)
	case !notification.TUIOpen:
		if launcher, err := a.tuiLauncher(); err == nil {
			args = append(args, "--open-tui", launcher)
		}
	}
	return args
}

var errNotifierNotAllowed = errors.New("notifications are not allowed for Better Orchestrator.app")

// startNotifier starts the app and waits until it reports that the system took
// the notification. The process keeps running afterwards, to route the click,
// so it is not tied to ctx: only a failure before the report ends it.
func startNotifier(ctx context.Context, executable string, args []string) error {
	posted := make(chan struct{})
	var stderr bytes.Buffer
	process := exec.Command(executable, args...)
	process.Stdout = &postedSignal{posted: posted}
	process.Stderr = &limitedWriter{buffer: &stderr}
	if err := process.Start(); err != nil {
		return err
	}

	exited := make(chan error, 1)
	go func() { exited <- process.Wait() }()

	timer := time.NewTimer(notifierPostTimeout)
	defer timer.Stop()
	select {
	case <-posted:
		return nil
	case err := <-exited:
		select {
		case <-posted:
			return nil
		default:
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == notifierExitNotAllowed {
			return fmt.Errorf("%w: %s", errNotifierNotAllowed, strings.TrimSpace(stderr.String()))
		}
		if err == nil {
			return errors.New("Better Orchestrator.app ended without posting the notification")
		}
		return fmt.Errorf("Better Orchestrator.app: %w: %s", err, strings.TrimSpace(stderr.String()))
	case <-timer.C:
		_ = process.Process.Kill()
		return errors.New("Better Orchestrator.app did not post the notification in time")
	case <-ctx.Done():
		_ = process.Process.Kill()
		return ctx.Err()
	}
}

// postedSignal closes posted when the app writes its first line.
type postedSignal struct {
	once   sync.Once
	posted chan struct{}
}

func (s *postedSignal) Write(data []byte) (int, error) {
	if bytes.Contains(data, []byte("posted")) {
		s.once.Do(func() { close(s.posted) })
	}
	return len(data), nil
}

// limitedWriter keeps the first kilobyte of what the app says on stderr.
type limitedWriter struct{ buffer *bytes.Buffer }

func (w *limitedWriter) Write(data []byte) (int, error) {
	if room := 1024 - w.buffer.Len(); room > 0 {
		w.buffer.Write(data[:min(room, len(data))])
	}
	return len(data), nil
}

// macNotifier shows notifications through Better Orchestrator.app and falls
// back to osascript when the app is unavailable.
type macNotifier struct {
	app      *notifierApp
	fallback func(ctx context.Context, title, body string) error

	reportFallback sync.Once
}

func newMacNotifier() *macNotifier {
	app, err := newNotifierApp()
	if err != nil {
		log.Printf("Better Orchestrator.app is unavailable, notifications use osascript: %v", err)
		return &macNotifier{fallback: displayOsascriptNotification}
	}
	return &macNotifier{app: app, fallback: displayOsascriptNotification}
}

// fallbackTimeout bounds one osascript notification.
const fallbackTimeout = 5 * time.Second

// display shows the notification. It falls back to osascript when the app
// cannot be built or started, the Mac has no Swift toolchain, or the user did
// not allow its notifications, and logs why once.
func (n *macNotifier) display(ctx context.Context, notification Notification) error {
	var err error
	if n.app == nil {
		err = errors.New("no install directory")
	} else if err = n.app.post(ctx, notification); err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	n.reportFallback.Do(func() {
		log.Printf("Better Orchestrator.app cannot show notifications, using osascript instead (its sender is Script Editor): %v", err)
	})
	fallbackContext, cancel := context.WithTimeout(ctx, fallbackTimeout)
	defer cancel()
	return n.fallback(fallbackContext, notification.Title, notification.Body)
}
