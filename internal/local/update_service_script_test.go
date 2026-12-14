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
	return dir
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
