package local

import (
	"context"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
)

// realNotifierAppEnv turns on the test that builds the real app. It compiles
// and signs the Swift source and starts the app with --status, which reads the
// notification permission without asking for it and posts nothing. The app
// carries a test bundle ID, so it is never the app the user allowed
// notifications for.
const realNotifierAppEnv = "BETTER_ORCHESTRATOR_TEST_NOTIFIER_BUILD"

func TestRealNotifierAppBuildsSignsAndReportsItsPermission(t *testing.T) {
	if os.Getenv(realNotifierAppEnv) == "" || goruntime.GOOS != "darwin" {
		t.Skipf("set %s=1 on macOS to build the real app", realNotifierAppEnv)
	}

	// Below the home folder, like the real app: Launch Services does not vouch
	// for an app in the temporary directory.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	directory, err := os.MkdirTemp(filepath.Join(home, "Library", "Application Support"), "better-orchestrator-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })

	// A new ID each run: the system has never seen this app, as on a new Mac.
	bundleID := "test.better-orchestrator.notifier." + rand.Text()
	app := &notifierApp{directory: directory, executable: "/bin/true", bundleID: bundleID, run: runBuildTool}
	executable, err := app.ensureInstalled(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	// Start it at once, as the service does: the system registers a new app by
	// itself only a moment later. Stdout only: the sandbox of some environments
	// adds a line on stderr.
	permission, err := exec.Command(executable, "--status").Output()
	if err != nil || !strings.HasPrefix(string(permission), "authorization=") {
		t.Fatalf("--status = %q, %v; want the permission", permission, err)
	}
	if output, err := exec.Command("/usr/bin/codesign", "--verify", "--strict", app.appPath()).CombinedOutput(); err != nil {
		t.Fatalf("codesign --verify: %v: %s", err, output)
	}
	if output, err := exec.Command("/usr/bin/codesign", "-dv", app.appPath()).CombinedOutput(); err != nil || !strings.Contains(string(output), "Identifier="+bundleID) {
		t.Fatalf("codesign -dv = %q, %v; want the test bundle ID", output, err)
	}
	// The permission reads the same whether the notification service knows the
	// app or refused it, so ask the system log which of the two happened.
	query := `process == "usernoted" AND eventMessage CONTAINS "` + bundleID + `"`
	events, err := exec.Command("/usr/bin/log", "show", "--last", "1m", "--info", "--style", "compact", "--predicate", query).Output()
	if err != nil || !strings.Contains(string(events), "Connection "+bundleID) || strings.Contains(string(events), "Failed to find or validate client") {
		t.Fatalf("the notification service did not accept the new app: %v: %s", err, events)
	}
	if again, err := app.ensureInstalled(context.Background()); err != nil || again != executable {
		t.Fatalf("second ensureInstalled = %q, %v; want the installed app reused", again, err)
	}
}
