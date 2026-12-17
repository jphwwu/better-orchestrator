package local

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeGoBuild is a go command whose build writes a candidate binary that
// answers the history check with checkOutput and checkExit.
func fakeGoBuild(t *testing.T, checkOutput string, checkExit int) string {
	t.Helper()
	dir := t.TempDir()
	candidate := "#!/bin/sh\n" +
		"if [ \"$1 $2\" = \"serve --check-history\" ]; then echo '" + checkOutput + "'; exit " + strconv.Itoa(checkExit) + "; fi\n" +
		"exit 0\n"
	script := "#!/bin/sh\n" +
		"while [ $# -gt 0 ]; do [ \"$1\" = -o ] && out=$2; shift; done\n" +
		"cat > \"$out\" <<'CANDIDATE'\n" + candidate + "CANDIDATE\n" +
		"chmod +x \"$out\"\n"
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	fakeSigningTools(t, dir)
	return dir
}

// fakeSigningTools puts security and codesign into dir, so no test reaches
// the user's Keychain or signs with a real identity. security lists the
// identities of FAKE_IDENTITIES; codesign records its arguments in
// FAKE_CODESIGN_LOG, fails with FAKE_CODESIGN_EXIT, sleeps FAKE_CODESIGN_SLEEP
// seconds instead of signing, and reports the hash of a file's content as its
// CDHash.
func fakeSigningTools(t *testing.T, dir string) {
	t.Helper()
	tools := map[string]string{
		"security": `#!/bin/sh
[ "$1" = find-identity ] || exit 1
printf '%s\n' "$FAKE_IDENTITIES"
echo "     0 valid identities found"
`,
		"codesign": `#!/bin/sh
[ -n "$FAKE_CODESIGN_LOG" ] && echo "$*" >> "$FAKE_CODESIGN_LOG"
if [ "$1" = -d ]; then
	for last; do :; done
	echo "CDHash=$(cksum < "$last" | cut -d' ' -f1)" >&2
	exit 0
fi
[ -n "$FAKE_CODESIGN_SLEEP" ] && exec sleep "$FAKE_CODESIGN_SLEEP"
exit "${FAKE_CODESIGN_EXIT:-0}"
`,
	}
	for name, script := range tools {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
}

// scriptCheckout lays out a main checkout on main with the update script and
// an installed binary, and returns its root.
func scriptCheckout(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "Initial", "--allow-empty"},
	} {
		if output, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	script, err := os.ReadFile(filepath.Join("..", "..", "scripts", "update-service.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string][]byte{"scripts/update-service.sh": script, "bin/better-orchestrator": []byte("#!/bin/sh\necho installed\n")} {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func runUpdateScript(t *testing.T, root, goDir string) (string, int) {
	t.Helper()
	return runUpdateScriptOn(t, root, goDir, t.TempDir())
}

// runUpdateScriptOn runs the update script against the state directory
// state, with env added to its environment.
func runUpdateScriptOn(t *testing.T, root, goDir, state string, env ...string) (string, int) {
	t.Helper()
	command := exec.CommandContext(t.Context(), "bash", filepath.Join(root, "scripts", "update-service.sh"))
	command.Env = append(os.Environ(), "PATH="+goDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"BETTER_ORCHESTRATOR_STATE_DIR="+state)
	command.Env = append(command.Env, env...)
	output, err := command.CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return string(output), exit.ExitCode()
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(output), 0
}

func TestUpdateScriptKeepsTheInstalledBinaryWhenTheNewBuildCannotRestoreTheHistory(t *testing.T) {
	root := scriptCheckout(t)
	goDir := fakeGoBuild(t, "Would close the running worker worker_OPEN: worker worker_OPEN loaded closed (records request_A.json): worker role and checkout disagree", 1)

	output, code := runUpdateScript(t, root, goDir)

	if code != 1 || !strings.Contains(output, "worker_OPEN") || !strings.Contains(output, "request_A.json") {
		t.Fatalf("update script = exit %d:\n%s", code, output)
	}
	if installed, err := os.ReadFile(filepath.Join(root, "bin", "better-orchestrator")); err != nil || string(installed) != "#!/bin/sh\necho installed\n" {
		t.Fatalf("installed binary = %q, %v", installed, err)
	}
	if _, err := os.Stat(filepath.Join(root, "bin", ".bo-new")); !os.IsNotExist(err) {
		t.Fatalf("the rejected build was left behind: %v", err)
	}
}

func TestUpdateScriptInstallsANewBuildThatRestoresTheHistory(t *testing.T) {
	root := scriptCheckout(t)
	goDir := fakeGoBuild(t, "Every record restores.", 0)

	output, code := runUpdateScript(t, root, goDir)

	if code != 0 || !strings.Contains(output, "Every record restores.") {
		t.Fatalf("update script = exit %d:\n%s", code, output)
	}
	if installed, err := os.ReadFile(filepath.Join(root, "bin", "better-orchestrator")); err != nil || !strings.Contains(string(installed), "check-history") {
		t.Fatalf("installed binary = %q, %v", installed, err)
	}
}

// A worker that is ready but belongs to an active correction loop keeps the
// script from restarting the service, as it keeps update from it: the script
// asks the new build, which applies the same rule (local.BusyWorkers). The
// workers of every conversation count, also when the script's own has none.
func TestUpdateScriptCountsTheBusyWorkersOfEveryConversation(t *testing.T) {
	root := scriptCheckout(t)
	fake := filepath.Join(t.TempDir(), "fakeservice")
	if output, err := exec.CommandContext(t.Context(), "go", "build", "-o", fake, "./testdata/fakeservice").CombinedOutput(); err != nil {
		t.Fatalf("build the fake service: %v\n%s", err, output)
	}
	installed := filepath.Join(root, "bin", "better-orchestrator")
	if output, err := exec.CommandContext(t.Context(), "cp", fake, installed).CombinedOutput(); err != nil {
		t.Fatalf("install the fake service: %v\n%s", err, output)
	}
	goDir := t.TempDir()
	build := "#!/bin/sh\nwhile [ $# -gt 0 ]; do [ \"$1\" = -o ] && out=$2; shift; done\ncp '" + fake + "' \"$out\"\n"
	if err := os.WriteFile(filepath.Join(goDir, "go"), []byte(build), 0700); err != nil {
		t.Fatal(err)
	}
	fakeSigningTools(t, goDir)

	service := exec.Command(installed, "serve")
	if err := service.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = service.Wait(); close(exited) }()
	t.Cleanup(func() { _ = service.Process.Kill(); <-exited })
	state := t.TempDir()
	pidFile := filepath.Join(state, "service.pid")
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(service.Process.Pid)), 0600); err != nil {
		t.Fatal(err)
	}
	// The service started before the build it would be restarted on.
	started := time.Now().Add(-time.Hour)
	if err := os.Chtimes(pidFile, started, started); err != nil {
		t.Fatal(err)
	}

	// All workers belong to another conversation than the script's.
	workers := `{"workers":[{"id":"worker_OTHER","name":"elsewhere","status":"working"},{"id":"worker_IDLE","status":"ready"},{"id":"worker_LOOP","name":"looping","status":"ready","in_correction_loop":true}]}`
	output, code := runUpdateScriptOn(t, root, goDir, state, "FAKE_WORKERS="+workers)

	if code != 2 || !strings.Contains(output, "elsewhere: working") || !strings.Contains(output, "looping: ready, in an active correction loop") || strings.Contains(output, "worker_IDLE") {
		t.Fatalf("update script = exit %d:\n%s", code, output)
	}
	select {
	case <-exited:
		t.Fatal("the script stopped the service while workers were busy")
	default:
	}
}

const fakeIdentities = `  1) 1111111111111111111111111111111111111111 "Developer ID Application: Jane Example (TEAM000001)"
  2) ABCDEF0123456789ABCDEF0123456789ABCDEF01 "Apple Development: Jane Example (TEAM000002)"
  3) 2222222222222222222222222222222222222222 "Apple Development: Other Example (TEAM000003)"`

func codesignCalls(t *testing.T, log string) string {
	t.Helper()
	content, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

// The new build is signed with the first Apple Development identity, by its
// hash, under the fixed identifier and with the hardened runtime, and the
// output never names the person.
func TestUpdateScriptSignsWithTheFirstAppleDevelopmentIdentity(t *testing.T) {
	root := scriptCheckout(t)
	goDir := fakeGoBuild(t, "Every record restores.", 0)
	log := filepath.Join(t.TempDir(), "codesign.log")

	output, code := runUpdateScriptOn(t, root, goDir, t.TempDir(), "FAKE_IDENTITIES="+fakeIdentities, "FAKE_CODESIGN_LOG="+log)

	if code != 0 || !strings.Contains(output, "signed with Apple Development identity") || strings.Contains(output, "Jane") ||
		strings.Contains(output, "ABCDEF0123") {
		t.Fatalf("update script = exit %d:\n%s", code, output)
	}
	if calls := codesignCalls(t, log); !strings.Contains(calls, "--force --sign ABCDEF0123456789ABCDEF0123456789ABCDEF01 --options runtime --identifier com.jphwwu.better-orchestrator "+filepath.Join(root, "bin", ".bo-new")) {
		t.Errorf("codesign calls:\n%s", calls)
	}
}

func TestUpdateScriptSignsWithTheIdentityOfTheEnvironment(t *testing.T) {
	root := scriptCheckout(t)
	goDir := fakeGoBuild(t, "Every record restores.", 0)
	log := filepath.Join(t.TempDir(), "codesign.log")

	output, code := runUpdateScriptOn(t, root, goDir, t.TempDir(), "FAKE_IDENTITIES="+fakeIdentities, "FAKE_CODESIGN_LOG="+log,
		"BETTER_ORCHESTRATOR_SIGN_IDENTITY=3333333333333333333333333333333333333333")

	if code != 0 || !strings.Contains(codesignCalls(t, log), "--sign 3333333333333333333333333333333333333333 ") {
		t.Fatalf("update script = exit %d:\n%s\n%s", code, output, codesignCalls(t, log))
	}
}

func TestUpdateScriptSignsAdHocWithoutAnIdentityAndSaysTheKeychainAsksAgain(t *testing.T) {
	root := scriptCheckout(t)
	goDir := fakeGoBuild(t, "Every record restores.", 0)
	log := filepath.Join(t.TempDir(), "codesign.log")

	output, code := runUpdateScriptOn(t, root, goDir, t.TempDir(), "FAKE_IDENTITIES=", "FAKE_CODESIGN_LOG="+log)

	if code != 0 || !strings.Contains(output, "ad-hoc") || !strings.Contains(output, "the Keychain asks again") {
		t.Fatalf("update script = exit %d:\n%s", code, output)
	}
	if calls := codesignCalls(t, log); !strings.Contains(calls, "--force --sign - --options runtime --identifier com.jphwwu.better-orchestrator ") {
		t.Errorf("codesign calls:\n%s", calls)
	}
}

// A failed signature stops the update: the installed binary stays, and the
// unsigned build is removed.
func TestUpdateScriptKeepsTheInstalledBinaryWhenCodesignFails(t *testing.T) {
	root := scriptCheckout(t)
	goDir := fakeGoBuild(t, "Every record restores.", 0)

	output, code := runUpdateScriptOn(t, root, goDir, t.TempDir(), "FAKE_IDENTITIES="+fakeIdentities, "FAKE_CODESIGN_EXIT=1")

	if code != 1 || !strings.Contains(output, "codesign could not sign") || strings.Contains(output, "Jane") || strings.Contains(output, "check-history") {
		t.Fatalf("update script = exit %d:\n%s", code, output)
	}
	if installed, err := os.ReadFile(filepath.Join(root, "bin", "better-orchestrator")); err != nil || string(installed) != "#!/bin/sh\necho installed\n" {
		t.Fatalf("installed binary = %q, %v", installed, err)
	}
	if _, err := os.Stat(filepath.Join(root, "bin", ".bo-new")); !os.IsNotExist(err) {
		t.Fatalf("the unsigned build was left behind: %v", err)
	}
}

// A codesign that waits, for example on a prompt for the private key, is
// stopped after the time limit like a failed one: nothing is replaced.
func TestUpdateScriptStopsACodesignThatDoesNotFinish(t *testing.T) {
	root := scriptCheckout(t)
	goDir := fakeGoBuild(t, "Every record restores.", 0)
	began := time.Now()

	output, code := runUpdateScriptOn(t, root, goDir, t.TempDir(), "FAKE_IDENTITIES="+fakeIdentities, "FAKE_CODESIGN_SLEEP=30",
		"BETTER_ORCHESTRATOR_CODESIGN_SECONDS=1")

	if code != 1 || !strings.Contains(output, "codesign did not finish within 1 seconds") || strings.Contains(output, "check-history") {
		t.Fatalf("update script = exit %d:\n%s", code, output)
	}
	if took := time.Since(began); took > 15*time.Second {
		t.Errorf("the script waited %s for codesign", took)
	}
	if installed, err := os.ReadFile(filepath.Join(root, "bin", "better-orchestrator")); err != nil || string(installed) != "#!/bin/sh\necho installed\n" {
		t.Fatalf("installed binary = %q, %v", installed, err)
	}
	if _, err := os.Stat(filepath.Join(root, "bin", ".bo-new")); !os.IsNotExist(err) {
		t.Fatalf("the unsigned build was left behind: %v", err)
	}
}
