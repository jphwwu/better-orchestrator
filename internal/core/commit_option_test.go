package core

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestPreviewResolvesTheCommitOption(t *testing.T) {
	t.Parallel()
	service := newProfileTestService(t, t.Context(), t.TempDir())

	for _, test := range []struct {
		name    string
		options WorkerStartOptions
		want    worker.CommitMode
	}{
		{"writer default", WorkerStartOptions{Role: writing}, "auto"},
		{"explicit auto", WorkerStartOptions{Role: writing, Commit: "auto"}, "auto"},
		{"explicit never", WorkerStartOptions{Role: writing, Commit: "never"}, "never"},
		{"read-only default", WorkerStartOptions{}, ""},
	} {
		preview, err := service.PreviewWorkerStart(test.options)
		if err != nil || preview.Commit != test.want {
			t.Errorf("%s: preview commit = %q, %v; want %q", test.name, preview.Commit, err, test.want)
		}
	}
}

func TestCommitOptionRejectsUnknownValuesAndReadOnlyWorkers(t *testing.T) {
	t.Parallel()
	service := newProfileTestService(t, t.Context(), t.TempDir())

	_, err := service.PreviewWorkerStart(WorkerStartOptions{Role: writing, Commit: "always"})
	if err == nil || !strings.Contains(err.Error(), `"always"`) || !strings.Contains(err.Error(), "auto or never") {
		t.Errorf("unknown value error = %v", err)
	}

	for _, role := range []string{"", readOnly} {
		for _, commit := range []worker.CommitMode{"auto", "never"} {
			_, err := service.PreviewWorkerStart(WorkerStartOptions{Role: role, Commit: commit})
			if err == nil || !strings.HasPrefix(err.Error(), "commit applies only to writing workers") {
				t.Errorf("role %q with commit %q: error = %v", role, commit, err)
			}
		}
	}

	repo := initStartupTestRepository(t)
	for _, commit := range []worker.CommitMode{"auto", "never"} {
		service = newStartupTestService(t, t.TempDir(), startupTestBackend{entered: make(chan struct{})})
		_, err := service.Start(StartInput{Repository: repo, Runtime: RuntimeOpenCode, Commit: commit, Task: "Read"})
		if err == nil || !strings.HasPrefix(err.Error(), "commit applies only to writing workers") {
			t.Errorf("read-only start with commit %q: error = %v", commit, err)
		}
		if len(service.List().Workers) != 0 {
			t.Errorf("a refused start left workers: %+v", service.List().Workers)
		}
	}
}

func TestStartRecordsTheCommitOptionForTheWorkersDescriptor(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		commit, want worker.CommitMode
	}{{"", "auto"}, {"auto", "auto"}, {"never", "never"}} {
		stateDir := t.TempDir()
		entered := make(chan struct{})
		service := newStartupTestService(t, stateDir, startupTestBackend{entered: entered})

		receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Role: writing, Commit: test.commit, Task: "Write"})
		if err != nil {
			t.Fatal(err)
		}
		<-entered

		record := readWorkerRecord(t, stateDir, receipt.RequestID)
		if record.Commit != test.want || service.workerDescriptor(record).Commit != test.want {
			t.Errorf("commit %q: worker records %q and describes %q, want %q", test.commit, record.Commit, service.workerDescriptor(record).Commit, test.want)
		}
		status, err := service.Status(receipt.RequestID)
		if err != nil || status.Commit != test.want {
			t.Errorf("commit %q: status shows %q, %v; want %q", test.commit, status.Commit, err, test.want)
		}
	}
}

func TestRetriedStartWithADifferentCommitOptionIsADifferentSubmission(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{})
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{entered: entered})
	input := StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Role: writing, Commit: "never", SubmissionID: "commit-retry", Task: "Write"}

	receipt, err := service.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if replay, err := service.Start(input); err != nil || replay.RequestID != receipt.RequestID {
		t.Fatalf("replay = %+v, %v", replay, err)
	}

	input.Commit = "auto"
	if _, err := service.Start(input); err == nil || !strings.Contains(err.Error(), "different submission") {
		t.Fatalf("a retry with another commit option: %v", err)
	}
}

func TestAnEmptyCommitOptionAndAutoAreTheSameSubmission(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{})
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{entered: entered})
	input := StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Role: writing, SubmissionID: "commit-default", Task: "Write"}

	receipt, err := service.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	<-entered

	input.Commit = worker.CommitAuto
	if replay, err := service.Start(input); err != nil || replay.RequestID != receipt.RequestID {
		t.Fatalf("replay with commit auto after an empty one = %+v, %v", replay, err)
	}
	input.Commit = ""
	if replay, err := service.Start(input); err != nil || replay.RequestID != receipt.RequestID {
		t.Fatalf("replay with an empty commit option = %+v, %v", replay, err)
	}
}

func TestProfileCarriesCommitAndCommitConvention(t *testing.T) {
	t.Parallel()
	service := newProfileTestService(t, t.Context(), t.TempDir())
	const convention = "Conventional Commits, ticket key in the footer"

	saved, err := service.SaveWorkerProfile(WorkerProfileInput{
		Name: "implementer", Role: profilePointer(writing), Commit: profilePointer(worker.CommitNever), CommitConvention: profilePointer(convention),
	})
	if err != nil || saved.Commit != "never" || saved.CommitConvention != convention {
		t.Fatalf("saved profile = %+v, %v", saved, err)
	}
	if shown, err := service.WorkerProfile("implementer"); err != nil || !reflect.DeepEqual(shown, saved) {
		t.Fatalf("shown profile = %+v, %v; want %+v", shown, err, saved)
	}

	preview, err := service.PreviewWorkerStart(WorkerStartOptions{Profile: "implementer"})
	if err != nil || preview.Commit != "never" || preview.CommitConvention != "" {
		t.Fatalf("preview with commit never = %+v, %v", preview, err)
	}
	preview, err = service.PreviewWorkerStart(WorkerStartOptions{Profile: "implementer", Commit: "auto"})
	if err != nil || preview.Commit != "auto" || preview.CommitConvention != convention {
		t.Fatalf("an explicit start setting must win: preview = %+v, %v", preview, err)
	}

	edited, err := service.EditWorkerProfile(WorkerProfileInput{Name: "implementer", Commit: profilePointer(worker.CommitMode(""))})
	if err != nil || edited.Commit != "" || edited.CommitConvention != convention {
		t.Fatalf("edited profile = %+v, %v", edited, err)
	}
	if preview, err = service.PreviewWorkerStart(WorkerStartOptions{Profile: "implementer"}); err != nil || preview.Commit != "auto" || preview.CommitConvention != convention {
		t.Fatalf("preview of an edited profile = %+v, %v", preview, err)
	}
	if edited, err = service.EditWorkerProfile(WorkerProfileInput{Name: "implementer", CommitConvention: profilePointer("")}); err != nil || edited.CommitConvention != "" {
		t.Fatalf("cleared convention = %+v, %v", edited, err)
	}
}

func TestCommitConventionIsCappedAndKeptToOneLine(t *testing.T) {
	t.Parallel()
	service := newProfileTestService(t, t.Context(), t.TempDir())

	saved, err := service.SaveWorkerProfile(WorkerProfileInput{
		Name: "lines", Role: profilePointer(writing), CommitConvention: profilePointer("  first\n\nsecond\r\n\tthird  "),
	})
	if err != nil || saved.CommitConvention != "first second third" {
		t.Fatalf("saved convention = %q, %v; want one line", saved.CommitConvention, err)
	}

	atCap := strings.Repeat("a", maxCommitConventionBytes)
	if saved, err = service.SaveWorkerProfile(WorkerProfileInput{Name: "cap", Role: profilePointer(writing), CommitConvention: profilePointer(atCap)}); err != nil || saved.CommitConvention != atCap {
		t.Fatalf("a convention at the cap: %v", err)
	}
	for _, name := range []string{"save", "edit"} {
		input := WorkerProfileInput{Name: "cap", Role: profilePointer(writing), CommitConvention: profilePointer(atCap + "b")}
		save := service.EditWorkerProfile
		if name == "save" {
			input.Name = "toolong"
			save = service.SaveWorkerProfile
		}
		if _, err := save(input); err == nil || !strings.Contains(err.Error(), "commit_convention") {
			t.Errorf("%s over the cap: error = %v", name, err)
		}
	}
	if shown, err := service.WorkerProfile("cap"); err != nil || shown.CommitConvention != atCap {
		t.Errorf("the rejected edit changed the profile: %v", err)
	}
}

func TestProfileCommitSettingsApplyToWritersOnly(t *testing.T) {
	t.Parallel()
	service := newProfileTestService(t, t.Context(), t.TempDir())

	for _, test := range []struct {
		input WorkerProfileInput
		want  string
	}{
		{WorkerProfileInput{Name: "bad", Commit: profilePointer(worker.CommitMode("always"))}, `"always"`},
		{WorkerProfileInput{Name: "reader", Role: profilePointer(readOnly), Commit: profilePointer(worker.CommitNever)}, "commit applies only to writing workers"},
		{WorkerProfileInput{Name: "reader", Role: profilePointer(readOnly), CommitConvention: profilePointer("Conventional Commits")}, "commit_convention applies only to writing workers"},
	} {
		if _, err := service.SaveWorkerProfile(test.input); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("save %+v: error = %v, want %q", test.input, err, test.want)
		}
	}

	// A profile without a role serves both kinds of start; the writer
	// settings apply when the start is a writer.
	if _, err := service.SaveWorkerProfile(WorkerProfileInput{Name: "either", Commit: profilePointer(worker.CommitNever), CommitConvention: profilePointer("Conventional Commits")}); err != nil {
		t.Fatal(err)
	}
	if preview, err := service.PreviewWorkerStart(WorkerStartOptions{Profile: "either", Role: writing}); err != nil || preview.Commit != "never" {
		t.Errorf("writer start from a profile without role = %+v, %v", preview, err)
	}
	if preview, err := service.PreviewWorkerStart(WorkerStartOptions{Profile: "either"}); err != nil || preview.Commit != "" || preview.CommitConvention != "" {
		t.Errorf("read-only start from a profile without role = %+v, %v; the writer settings must not apply", preview, err)
	}

	// A writing profile used for a read-only start keeps working.
	if _, err := service.SaveWorkerProfile(WorkerProfileInput{Name: "writer", Role: profilePointer(writing), Commit: profilePointer(worker.CommitNever)}); err != nil {
		t.Fatal(err)
	}
	if preview, err := service.PreviewWorkerStart(WorkerStartOptions{Profile: "writer", Role: readOnly}); err != nil || preview.Commit != "" {
		t.Errorf("read-only start overriding a writing profile = %+v, %v", preview, err)
	}
	if _, err := service.PreviewWorkerStart(WorkerStartOptions{Profile: "writer", Role: readOnly, Commit: "never"}); err == nil {
		t.Error("an explicit commit on a read-only start succeeded")
	}
}

// descriptorBackend records the descriptor of every request it runs, the way
// a runtime backend receives it, and completes the request.
type descriptorBackend struct {
	descriptors []worker.Descriptor
}

func (*descriptorBackend) PreparesAtStart() bool { return false }

func (*descriptorBackend) Open(context.Context, context.Context, worker.Descriptor, string, string) (worker.Session, worker.OpenInfo, error) {
	return nil, worker.OpenInfo{}, errors.New("the fixture opens sessions inside Run")
}

func (b *descriptorBackend) Run(_ worker.Session, request worker.Request) (worker.Session, string, error) {
	b.descriptors = append(b.descriptors, request.Descriptor)
	return nil, "Done.", nil
}

func TestWorkerWithCommitNeverStillCannotCommitAfterAServiceRestart(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	first := &descriptorBackend{}
	service, stop := commitRestartTestService(t, stateDir, first)

	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Role: writing, Commit: worker.CommitNever, Task: "Write"})
	if err != nil {
		t.Fatal(err)
	}
	if request, err := service.Wait(t.Context(), receipt.RequestID); err != nil || request.Status != completed {
		t.Fatalf("first request = %+v, %v", request, err)
	}
	stop()

	second := &descriptorBackend{}
	restarted, _ := commitRestartTestService(t, stateDir, second)
	followUp, err := restarted.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Continue."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if request, err := restarted.Wait(t.Context(), followUp.RequestID); err != nil || request.Status != completed {
		t.Fatalf("follow-up = %+v, %v", request, err)
	}
	if len(second.descriptors) != 1 || second.descriptors[0].Commit != worker.CommitNever {
		t.Fatalf("restored worker runs with %+v; want commit never", second.descriptors)
	}
	if status, err := restarted.Status(followUp.RequestID); err != nil || status.Commit != worker.CommitNever {
		t.Errorf("status after the restart shows commit %q, %v", status.Commit, err)
	}

	// A runtime builds its metadata from the descriptor it got; the broker
	// then refuses the commit before anything runs.
	descriptor := second.descriptors[0]
	metadata := sandbox.GitMetadata{Branch: descriptor.Branch, NoCommit: descriptor.Commit.NoCommit()}
	_, err = sandbox.RunGit(t.Context(), "git commit -m change", t.TempDir(), metadata)
	var refused *sandbox.CommitRefusedError
	if !errors.As(err, &refused) {
		t.Errorf("a commit of the restored worker: %v; want the broker's refusal", err)
	}
}

func commitRestartTestService(t *testing.T, stateDir string, backend worker.Backend) (*Service, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	service, err := NewService(ctx, stateDir, "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	service.backends.Register(worker.OpenCode, backend)
	stop := func() {
		cancel()
		service.WaitForShutdown()
	}
	t.Cleanup(stop)

	return service, stop
}

func TestProfileCommitSettingsReachTheWorkersDescriptor(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	entered := make(chan struct{})
	service := newStartupTestService(t, stateDir, startupTestBackend{entered: entered})
	service.SetWorkerProfilesDirectory(t.TempDir())
	const convention = "Conventional Commits, ticket key in the footer"
	if _, err := service.SaveWorkerProfile(WorkerProfileInput{
		Name: "implementer", Runtime: profilePointer(RuntimeOpenCode), Role: profilePointer(writing), CommitConvention: profilePointer(convention),
	}); err != nil {
		t.Fatal(err)
	}

	receipt, err := service.Start(StartInput{Profile: "implementer", Repository: initStartupTestRepository(t), Task: "Write"})
	if err != nil {
		t.Fatal(err)
	}
	<-entered

	record := readWorkerRecord(t, stateDir, receipt.RequestID)
	descriptor := service.workerDescriptor(record)
	if descriptor.Commit != worker.CommitAuto || descriptor.CommitConvention != convention {
		t.Errorf("descriptor commit = %q, convention = %q", descriptor.Commit, descriptor.CommitConvention)
	}
	if charter := descriptor.Charter("/worktree"); !strings.Contains(charter, convention) {
		t.Errorf("the charter lacks the convention:\n%s", charter)
	}
}
