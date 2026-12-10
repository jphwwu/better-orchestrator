package local

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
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
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("the update script needs jq")
	}
	command := exec.CommandContext(t.Context(), "bash", filepath.Join(root, "scripts", "update-service.sh"))
	command.Env = append(os.Environ(), "PATH="+goDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"BETTER_ORCHESTRATOR_STATE_DIR="+t.TempDir())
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
