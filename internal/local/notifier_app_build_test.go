package local

import (
	"context"
	"os"
	"os/exec"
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

	app := &notifierApp{directory: t.TempDir(), executable: "/bin/true", bundleID: "test.better-orchestrator.notifier", run: runBuildTool}
	executable, err := app.ensureInstalled(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if output, err := exec.Command("/usr/bin/codesign", "--verify", "--strict", app.appPath()).CombinedOutput(); err != nil {
		t.Fatalf("codesign --verify: %v: %s", err, output)
	}
	if output, err := exec.Command("/usr/bin/codesign", "-dv", app.appPath()).CombinedOutput(); err != nil || !strings.Contains(string(output), "Identifier=test.better-orchestrator.notifier") {
		t.Fatalf("codesign -dv = %q, %v; want the test bundle ID", output, err)
	}
	// Stdout only: the sandbox of some environments adds a line on stderr.
	output, err := exec.Command(executable, "--status").Output()
	if err != nil || !strings.HasPrefix(string(output), "authorization=") {
		t.Fatalf("--status = %q, %v; want the permission", output, err)
	}
	if again, err := app.ensureInstalled(context.Background()); err != nil || again != executable {
		t.Fatalf("second ensureInstalled = %q, %v; want the installed app reused", again, err)
	}
}
