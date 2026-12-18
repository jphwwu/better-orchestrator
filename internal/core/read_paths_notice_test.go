package core

import (
	"os"
	"strings"
	"testing"
)

func startReadPathWorker(t *testing.T, runtime Runtime, withReadPath bool) (*restartFixture, string) {
	t.Helper()
	var spec string
	f := startRestartFixtureWith(t, writing, restartBackend{runs: make(chan restartRun, 4)}, func(input *StartInput) {
		input.Runtime = runtime
		if runtime == RuntimeCodex {
			input.Model = ""
		}
		if withReadPath {
			spec = reviewTestReadPath(t, os.Getenv("HOME"))
			input.ReadPaths = []string{spec}
		}
	})
	return f, spec
}

func assertReadPathNotice(t *testing.T, task, spec string) {
	t.Helper()
	for _, want := range []string{"- " + spec + "\n", "parent directories", "not readable"} {
		if !strings.Contains(task, want) {
			t.Errorf("task lacks %q:\n%s", want, task)
		}
	}
	if !strings.Contains(task, "Build the feature.") {
		t.Errorf("task lost the original request:\n%s", task)
	}
}

func TestWorkerWithReadPathsLearnsItsReadableDirectoriesAtEveryTurn(t *testing.T) {
	for _, runtime := range []Runtime{RuntimeOpenCode, RuntimeCodex} {
		t.Run(string(runtime), func(t *testing.T) {
			f, spec := startReadPathWorker(t, runtime, true)
			assertReadPathNotice(t, f.first.task, spec)

			// A restart_request hands the task to a new worker with the same read paths.
			result, err := f.restart("")
			if err != nil || result.WorkerID == "" {
				t.Fatalf("restart = %+v, %v", result, err)
			}
			assertReadPathNotice(t, f.nextRun(t).task, spec)
		})
	}
}

func TestWorkerWithoutReadPathsKeepsItsTask(t *testing.T) {
	for _, runtime := range []Runtime{RuntimeOpenCode, RuntimeCodex} {
		t.Run(string(runtime), func(t *testing.T) {
			f, _ := startReadPathWorker(t, runtime, false)
			if strings.Contains(f.first.task, "read-only") || strings.Contains(f.first.task, "not readable") {
				t.Errorf("task without read paths changed:\n%s", f.first.task)
			}
		})
	}
}
