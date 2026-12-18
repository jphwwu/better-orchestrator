package core

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// databaseEnvFile sets HOME to a fixture, so the secret store check never
// lists the user's own stores, and writes an env file outside it and the
// state. It returns the path as the service resolves it.
func databaseEnvFile(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "db.env")
	if err := os.WriteFile(path, []byte("DB_URL=jdbc:postgresql://localhost:5432/test\nDB_PASSWORD=database-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func startDatabaseWriter(t *testing.T, envFile string, reviewer ReviewerOptions, script *checkScript) *checkFixture {
	t.Helper()
	return startCheckFixture(t, t.TempDir(), StartInput{Repository: initStartupTestRepository(t), CheckCommands: []string{"mvn -q verify"},
		Reviewer: reviewer, EnvFile: &envFile, AllowLocalhost: []int{5432}}, script)
}

// The check runs with the writer's env file and port; a failed database test
// goes back to the writer, whose correction names the open port, and the
// review that follows a passing check names the check.
func TestCheckRunsWithTheEnvFileAndPortsBeforeTheReview(t *testing.T) {
	t.Parallel()
	envFile := databaseEnvFile(t)
	script := &checkScript{answers: []sandbox.CommandRun{failedRun(1, "DatabaseIT.insert failed"), {}}}
	f := startDatabaseWriter(t, envFile, reviewerWith(1), script)
	f.edit("41")
	f.writer.reply <- "Implemented."

	original := f.wait(f.receipt.RequestID)
	if call := f.script.calls[0]; call.EnvFile != envFile || !slices.Equal(call.LocalhostPorts, []int{5432}) {
		t.Fatalf("check command = env file %q, ports %v", call.EnvFile, call.LocalhostPorts)
	}
	if original.EnvFile != envFile || !slices.Equal(original.AllowLocalhost, []int{5432}) {
		t.Fatalf("status = env file %q, ports %v", original.EnvFile, original.AllowLocalhost)
	}
	if original.Check == nil || original.Check.Status != checkFailed || original.Review != nil {
		t.Fatalf("check %+v, review %+v", original.Check, original.Review)
	}
	fix := f.turn(f.writer)
	if !strings.Contains(fix.Task, "in the host sandbox (no network but TCP to localhost on port 5432)") || strings.Contains(fix.Task, "(no network)") {
		t.Fatalf("correction task does not name the open port:\n%s", fix.Task)
	}
	f.noTurn(f.reviewer)

	f.edit("42")
	f.writer.reply <- "Fixed."
	corrected := f.wait(original.Correction.Rounds[1].WriterRequestID)
	if corrected.Check == nil || corrected.Check.Status != checkPassed {
		t.Fatalf("check after the fix = %+v", corrected.Check)
	}
	review := f.turn(f.reviewer)
	if !strings.Contains(review.Task, `The writer's check passed on the reviewed revision: the service ran "mvn -q verify"`) ||
		!strings.Contains(review.Task, "you have no database access") {
		t.Fatalf("review task does not name the passed check:\n%s", review.Task)
	}
	if review.Descriptor.EnvFile != "" || len(review.Descriptor.AllowLocalhost) != 0 {
		t.Fatalf("the reviewer got the database: %+v", review.Descriptor)
	}
}

// The writer's runtime learns the env file and ports with its descriptor.
func TestWriterDescriptorCarriesTheEnvFileAndPorts(t *testing.T) {
	t.Parallel()
	envFile := databaseEnvFile(t)
	f := startDatabaseWriter(t, envFile, ReviewerOptions{}, nil)
	f.writer.reply <- "Done."
	f.wait(f.receipt.RequestID)

	descriptor := f.workerDescriptor(f.Snapshot().Workers[0])
	if descriptor.EnvFile != envFile || !slices.Equal(descriptor.AllowLocalhost, []int{5432}) {
		t.Fatalf("descriptor = env file %q, ports %v", descriptor.EnvFile, descriptor.AllowLocalhost)
	}
}

// An env file that cannot be read during the check is the service's
// problem, not the writer's: check status error, no correction round.
func TestUnreadableEnvFileGivesCheckErrorWithoutCorrection(t *testing.T) {
	t.Parallel()
	envFile := databaseEnvFile(t)
	unreadable := &sandbox.EnvFileError{Path: envFile, Reason: "it does not exist"}
	script := &checkScript{errs: []error{unreadable}}
	f := startDatabaseWriter(t, envFile, reviewerWith(2), script)
	f.edit("41")
	f.writer.reply <- "Implemented."

	status := f.wait(f.receipt.RequestID)
	if status.Check.Status != checkError || !strings.Contains(status.Check.Error, envFile) || !errors.Is(error(unreadable), unreadable) {
		t.Fatalf("check = %+v", status.Check)
	}
	if strings.Contains(status.Check.Error, "database-secret") {
		t.Fatalf("the check error shows the file's content: %s", status.Check.Error)
	}
	f.noTurn(f.writer)
	f.noTurn(f.reviewer)
}

func TestStartRefusesEnvFileAndPortsForReadOnlyWorkersAndBadPorts(t *testing.T) {
	t.Parallel()
	envFile := databaseEnvFile(t)
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	repository := initStartupTestRepository(t)

	for name, input := range map[string]StartInput{
		"read-only env file":          {Repository: repository, Task: "Read", EnvFile: &envFile},
		"read-only port":              {Repository: repository, Task: "Read", AllowLocalhost: []int{5432}},
		"read-only OpenCode env file": {Repository: repository, Task: "Read", Runtime: RuntimeOpenCode, EnvFile: &envFile},
		"read-only OpenCode port":     {Repository: repository, Task: "Read", Runtime: RuntimeOpenCode, AllowLocalhost: []int{5432}},
	} {
		if _, err := s.Start(input); err == nil || !strings.Contains(err.Error(), "apply only to writing workers") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	for _, port := range []int{0, 65536, -1} {
		_, err := s.Start(StartInput{Repository: repository, Task: "Write", Role: writing, AllowLocalhost: []int{port}})
		if err == nil || !strings.Contains(err.Error(), "outside 1 to 65535") {
			t.Errorf("port %d: err = %v", port, err)
		}
	}
}

func TestStartRefusesAnEnvFileInsideAWorktreeWithTheRuleNamed(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	s := newStartupTestService(t, stateDir, startupTestBackend{})
	inside := filepath.Join(stateDir, "worktrees", "worker_1", "db.env")
	if err := os.MkdirAll(filepath.Dir(inside), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inside, []byte("DB_USER=tester\n"), 0600); err != nil {
		t.Fatal(err)
	}

	_, err := s.Start(StartInput{Repository: initStartupTestRepository(t), Task: "Write", Role: writing, EnvFile: &inside})
	if err == nil || !strings.Contains(err.Error(), "inside a writing worker's worktree") {
		t.Fatalf("err = %v", err)
	}
}

// The path and ports are part of a start's submission identity: a retry
// with the same ones replays, another file or port is a new submission.
func TestEnvFileAndPortsArePartOfTheSubmissionIdentity(t *testing.T) {
	t.Parallel()
	envFile := databaseEnvFile(t)
	other := filepath.Join(filepath.Dir(envFile), "other.env")
	if err := os.WriteFile(other, []byte("DB_USER=tester\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	start := StartInput{Repository: initStartupTestRepository(t), Task: "Write", Role: writing, SubmissionID: "database-start",
		EnvFile: &envFile, AllowLocalhost: []int{5432}}

	first, err := s.Start(start)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Start(start)
	if err != nil || again.RequestID != first.RequestID {
		t.Fatalf("retry = %+v, %v", again, err)
	}
	for name, change := range map[string]func(*StartInput){
		"file": func(input *StartInput) { input.EnvFile = &other },
		"port": func(input *StartInput) { input.AllowLocalhost = []int{5433} },
	} {
		changed := start
		change(&changed)
		if _, err := s.Start(changed); err == nil || !strings.Contains(err.Error(), "different submission") {
			t.Errorf("another %s: err = %v", name, err)
		}
	}
}

func TestProfileSetsAndClearsEnvFileAndPorts(t *testing.T) {
	t.Parallel()
	envFile := databaseEnvFile(t)
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	s.SetWorkerProfilesDirectory(t.TempDir())
	ports := []int{5432, 5432, 6379}
	profile, err := s.SaveWorkerProfile(WorkerProfileInput{Name: "db-writer", Role: checkTestRole(writing), EnvFile: &envFile, AllowLocalhost: &ports})
	if err != nil || profile.EnvFile != envFile || !slices.Equal(profile.AllowLocalhost, []int{5432, 6379}) {
		t.Fatalf("saved profile = %+v, %v", profile, err)
	}

	preview, err := s.PreviewWorkerStart(WorkerStartOptions{Profile: "db-writer"})
	if err != nil || preview.EnvFile != envFile || !slices.Equal(preview.AllowLocalhost, []int{5432, 6379}) {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	none := ""
	cleared, err := s.PreviewWorkerStart(WorkerStartOptions{Profile: "db-writer", EnvFile: &none, AllowLocalhost: []int{}})
	if err != nil || cleared.EnvFile != "" || len(cleared.AllowLocalhost) != 0 {
		t.Fatalf("a start's empty values should clear the profile's: %+v, %v", cleared, err)
	}

	noPorts := []int{}
	edited, err := s.EditWorkerProfile(WorkerProfileInput{Name: "db-writer", EnvFile: &none, AllowLocalhost: &noPorts})
	if err != nil || edited.EnvFile != "" || len(edited.AllowLocalhost) != 0 {
		t.Fatalf("edited profile = %+v, %v", edited, err)
	}
	if _, err := s.SaveWorkerProfile(WorkerProfileInput{Name: "reader", Role: checkTestRole(readOnly), EnvFile: &envFile}); err == nil {
		t.Fatal("a read-only profile accepted an env file")
	}
	bad := []int{70000}
	if _, err := s.SaveWorkerProfile(WorkerProfileInput{Name: "bad", AllowLocalhost: &bad}); err == nil {
		t.Fatal("a profile accepted port 70000")
	}
}

func TestPreviewNamesTheRuleThatRefusesTheEnvFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	zshrc := filepath.Join(home, ".zshrc")
	if err := os.WriteFile(zshrc, []byte("export API_KEY=x\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})

	_, err := s.PreviewWorkerStart(WorkerStartOptions{Role: writing, EnvFile: &zshrc})
	if err == nil || !strings.Contains(err.Error(), "dot entry ~/.zshrc") {
		t.Fatalf("err = %v", err)
	}
}
