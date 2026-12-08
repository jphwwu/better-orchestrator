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
// notification permission without asking for it and posts nothing.
const realNotifierAppEnv = "BETTER_ORCHESTRATOR_TEST_NOTIFIER_BUILD"

func TestRealNotifierAppBuildsSignsAndReportsItsPermission(t *testing.T) {
	if os.Getenv(realNotifierAppEnv) == "" || goruntime.GOOS != "darwin" {
		t.Skipf("set %s=1 on macOS to build the real app", realNotifierAppEnv)
	}

	app := &notifierApp{directory: t.TempDir(), executable: "/bin/true", run: runBuildTool}
	executable, err := app.ensureInstalled(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if output, err := exec.Command("/usr/bin/codesign", "--verify", "--strict", app.appPath()).CombinedOutput(); err != nil {
		t.Fatalf("codesign --verify: %v: %s", err, output)
	}
	output, err := exec.Command(executable, "--status").Output()
	if err != nil || !strings.HasPrefix(string(output), "authorization=") {
		t.Fatalf("--status = %q, %v; want the permission", output, err)
	}
}
