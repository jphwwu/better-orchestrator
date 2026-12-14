package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// emptyListStartCases are the four start lists whose explicit emptiness must
// survive a service restart: nil means the start gave no list, an empty
// slice that it gave one that is empty.
var emptyListStartCases = []struct {
	name  string
	role  string
	empty func(*StartInput)
}{
	{"github_read", "", func(input *StartInput) { input.GitHubRead = []string{} }},
	{"read_paths", "", func(input *StartInput) { input.ReadPaths = []string{} }},
	{"check_commands", writing, func(input *StartInput) { input.CheckCommands = []string{} }},
	{"allow_localhost", writing, func(input *StartInput) { input.AllowLocalhost = []int{} }},
}

// emptyListsTestService opens a service whose runtime never starts, so every
// start is admitted, recorded with its submission and fails. stop shuts the
// service down, so a second service can open the same state directory.
func emptyListsTestService(t *testing.T, stateDir string) (*Service, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	service, err := NewService(ctx, stateDir, "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	service.backends.Register(worker.OpenCode, startupTestBackend{err: errors.New("no runtime")})
	stop := func() {
		cancel()
		service.WaitForShutdown()
	}
	t.Cleanup(stop)

	return service, stop
}

// awaitFailedStart waits for a start whose runtime never opened, so its
// record, submission included, is final before the service stops.
func awaitFailedStart(t *testing.T, service *Service, receipt Receipt) {
	t.Helper()
	outcome, err := service.Wait(t.Context(), receipt.RequestID)
	if err != nil || outcome.Status != failed {
		t.Fatalf("request = %+v, %v; want the recorded failed start", outcome, err)
	}
}

func TestExplicitlyEmptyListsReplayAfterAServiceRestart(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, list := range emptyListStartCases {
		t.Run(list.name, func(t *testing.T) {
			stateDir := t.TempDir()
			service, stop := emptyListsTestService(t, stateDir)
			input := StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Role: list.role,
				SubmissionID: "empty-" + list.name, Task: "Work"}
			list.empty(&input)

			first, err := service.Start(input)
			if err != nil {
				t.Fatal(err)
			}
			awaitFailedStart(t, service, first)
			stop()

			restarted, _ := emptyListsTestService(t, stateDir)
			replay, err := restarted.Start(input)
			if err != nil || !reflect.DeepEqual(replay, first) {
				t.Fatalf("retried start after the restart = %+v, %v; want the receipt %+v", replay, err, first)
			}
		})
	}
}

func TestAnExplicitlyEmptyListDiffersFromAnOmittedOneAfterAServiceRestart(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, list := range emptyListStartCases {
		t.Run(list.name, func(t *testing.T) {
			stateDir := t.TempDir()
			service, stop := emptyListsTestService(t, stateDir)
			repository := initStartupTestRepository(t)
			empty := StartInput{Repository: repository, Runtime: RuntimeOpenCode, Role: list.role,
				SubmissionID: "empty-" + list.name, Task: "Work"}
			list.empty(&empty)
			omitted := StartInput{Repository: repository, Runtime: RuntimeOpenCode, Role: list.role,
				SubmissionID: "omitted-" + list.name, Task: "Work"}

			for _, input := range []StartInput{empty, omitted} {
				receipt, err := service.Start(input)
				if err != nil {
					t.Fatal(err)
				}
				awaitFailedStart(t, service, receipt)
			}
			stop()

			restarted, _ := emptyListsTestService(t, stateDir)
			omitting := omitted
			omitting.SubmissionID = empty.SubmissionID
			if _, err := restarted.Start(omitting); err == nil {
				t.Errorf("a retry without %s replayed a start that gave an empty list", list.name)
			}
			emptying := empty
			emptying.SubmissionID = omitted.SubmissionID
			if _, err := restarted.Start(emptying); err == nil {
				t.Errorf("a retry with an empty %s replayed a start that gave no list", list.name)
			}
		})
	}
}

func TestARecordWithoutTheListFieldsReplaysAStartThatGaveNoList(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stateDir := t.TempDir()
	service, _ := emptyListsTestService(t, stateDir)
	input := StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode,
		SubmissionID: "no-list", Task: "Read"}
	first, err := service.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	awaitFailedStart(t, service, first)

	// A record written before the fix stores none of the four lists.
	record, err := os.ReadFile(filepath.Join(stateDir, first.RequestID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(record, &document); err != nil {
		t.Fatal(err)
	}
	submission, _ := document["submission"].(map[string]any)
	for _, field := range []string{"github_read", "read_paths", "check_commands", "allow_localhost"} {
		delete(submission, field)
	}
	beforeTheFix, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	restored := copyReviewRecords(t, stateDir)
	if err := os.WriteFile(filepath.Join(restored, first.RequestID+".json"), beforeTheFix, 0600); err != nil {
		t.Fatal(err)
	}

	restarted, _ := emptyListsTestService(t, restored)
	replay, err := restarted.Start(input)
	if err != nil || !reflect.DeepEqual(replay, first) {
		t.Fatalf("replayed start from the old record = %+v, %v; want the receipt %+v", replay, err, first)
	}
}

func TestUnprofiledStartReplayKeepsLegacyDefaults(t *testing.T) {
	stateDir := t.TempDir()
	service, stop := emptyListsTestService(t, stateDir)
	input := StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Role: writing,
		SubmissionID: "defaults", Task: "Write with the defaults."}
	first, err := service.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	awaitFailedStart(t, service, first)
	stop()

	restarted, _ := emptyListsTestService(t, stateDir)
	input.Commit = worker.CommitAuto
	input.NoQuestions, input.SimulatorTests = profilePointer(false), profilePointer(false)
	if replay, err := restarted.Start(input); err != nil || !reflect.DeepEqual(replay, first) {
		t.Fatalf("replayed start = %+v, %v, want %+v", replay, err, first)
	}
}
