package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func on() *bool { value := true; return &value }

// commitSimulatorTestList commits the list file to the repository.
func commitSimulatorTestList(t *testing.T, repository, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(repository, ".better-orchestrator"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repository, worker.SimulatorTestsPath), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, repository, "add", "-A")
	gitFixture(t, repository, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "List simulator tests")
}

// firstCodexTurn starts a Codex writer and returns the request its backend
// gets first.
func firstCodexTurn(t *testing.T, input StartInput) worker.Request {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	ctx, stop := context.WithCancel(t.Context())
	s, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); s.WaitForShutdown() })
	writer := reviewRuntime()
	s.backends.Register(worker.Codex, writer.withCodexDescription())
	input.Role, input.Task = writing, "Run the simulator tests"
	if _, err := s.Start(input); err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-writer.started:
		return req
	case <-time.After(10 * time.Second):
		t.Fatal("no turn reached the backend")
		return worker.Request{}
	}
}

// The request carries the list of the base commit, with refused lines
// ignored; without the option there is neither tool nor list.
func TestCodexWriterGetsTheSimulatorTestListOfItsBaseCommit(t *testing.T) {
	repository := initStartupTestRepository(t)
	commitSimulatorTestList(t, repository, "# tests\nxcodebuild test *\nxcrun simctl boot *\n")

	req := firstCodexTurn(t, StartInput{Repository: repository, SimulatorTests: on()})
	if !req.Descriptor.SimulatorTests || req.SimulatorTests == nil {
		t.Fatalf("descriptor %t, list %+v", req.Descriptor.SimulatorTests, req.SimulatorTests)
	}
	if len(req.SimulatorTests.Patterns) != 1 || req.SimulatorTests.Patterns[0].String() != "xcodebuild test *" ||
		len(req.SimulatorTests.Ignored) != 1 || !strings.Contains(req.SimulatorTests.Ignored[0], "line 3") {
		t.Errorf("list = %+v", req.SimulatorTests)
	}

	without := firstCodexTurn(t, StartInput{Repository: repository})
	if without.Descriptor.SimulatorTests || without.SimulatorTests != nil {
		t.Errorf("without the option: descriptor %t, list %+v", without.Descriptor.SimulatorTests, without.SimulatorTests)
	}
}

func TestStartRefusesSimulatorTestsOutsideCodexWriters(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	repository := initStartupTestRepository(t)

	for name, input := range map[string]StartInput{
		"read-only":   {Repository: repository, Task: "Read", SimulatorTests: on()},
		"OpenCode":    {Repository: repository, Task: "Write", Role: writing, Runtime: RuntimeOpenCode, Model: "provider/model", SimulatorTests: on()},
		"Claude Code": {Repository: repository, Task: "Write", Role: writing, Runtime: RuntimeClaudeCode, SimulatorTests: on()},
	} {
		if _, err := s.Start(input); err == nil || !strings.Contains(err.Error(), "simulator_tests applies only to Codex writing workers") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// The option is part of a start's submission identity: a retry with it
// replays, one without it is a new submission.
func TestSimulatorTestsArePartOfTheSubmissionIdentity(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	start := StartInput{Repository: initStartupTestRepository(t), Task: "Write", Role: writing, SubmissionID: "simulator-start", SimulatorTests: on()}

	first, err := s.Start(start)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Start(start)
	if err != nil || again.RequestID != first.RequestID {
		t.Fatalf("retry = %+v, %v", again, err)
	}
	status, err := s.Status(first.RequestID)
	if err != nil || !status.SimulatorTests {
		t.Fatalf("status = %+v, %v", status, err)
	}
	changed := start
	changed.SimulatorTests = nil
	if _, err := s.Start(changed); err == nil || !strings.Contains(err.Error(), "different submission") {
		t.Errorf("without the option: err = %v", err)
	}
}

// The new worker of a restart keeps the option.
func TestRestartCopiesSimulatorTests(t *testing.T) {
	f := startRestartFixtureWith(t, writing, restartBackend{runs: make(chan restartRun, 4)}, func(input *StartInput) {
		input.Runtime, input.Model, input.SimulatorTests = RuntimeCodex, "", on()
	})

	result, err := f.restart("gpt-other")
	if err != nil {
		t.Fatal(err)
	}
	f.nextRun(t)
	fresh, err := f.service.Status(result.RequestID)
	if err != nil || !fresh.SimulatorTests {
		t.Fatalf("new worker = %+v, %v", fresh.RequestWorkerStatus, err)
	}
}

func TestProfileSetsAndClearsSimulatorTests(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	s.SetWorkerProfilesDirectory(t.TempDir())

	profile, err := s.SaveWorkerProfile(WorkerProfileInput{Name: "ios-writer", Role: checkTestRole(writing), SimulatorTests: on()})
	if err != nil || !profile.SimulatorTests {
		t.Fatalf("saved profile = %+v, %v", profile, err)
	}
	inspected, err := s.WorkerProfile("ios-writer")
	if err != nil || !inspected.SimulatorTests {
		t.Fatalf("inspected profile = %+v, %v", inspected, err)
	}
	preview, err := s.PreviewWorkerStart(WorkerStartOptions{Profile: "ios-writer"})
	if err != nil || !preview.SimulatorTests {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	off := false
	if cleared, err := s.PreviewWorkerStart(WorkerStartOptions{Profile: "ios-writer", SimulatorTests: &off}); err != nil || cleared.SimulatorTests {
		t.Fatalf("a start's false should clear the profile's: %+v, %v", cleared, err)
	}

	edited, err := s.EditWorkerProfile(WorkerProfileInput{Name: "ios-writer", SimulatorTests: &off})
	if err != nil || edited.SimulatorTests {
		t.Fatalf("edited profile = %+v, %v", edited, err)
	}
	if _, err := s.SaveWorkerProfile(WorkerProfileInput{Name: "reader", Role: checkTestRole(readOnly), SimulatorTests: on()}); err == nil {
		t.Fatal("a read-only profile accepted simulator tests")
	}
	openCode := RuntimeOpenCode
	if _, err := s.SaveWorkerProfile(WorkerProfileInput{Name: "opencode", Role: checkTestRole(writing), Runtime: &openCode, SimulatorTests: on()}); err == nil {
		t.Fatal("an OpenCode profile accepted simulator tests")
	}
}
