package core

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type inspectionBackend struct{}

var (
	_ worker.Backend             = inspectionBackend{}
	_ worker.StartModelValidator = inspectionBackend{}
)

func (inspectionBackend) ValidateStartModel(model string, _ *string) error {
	if model != "fixture-inspector" {
		return errors.New("select fixture-inspector")
	}
	return nil
}

func (inspectionBackend) PreparesAtStart() bool { return false }

func (inspectionBackend) Open(context.Context, context.Context, worker.Descriptor, string, string) (worker.Session, worker.OpenInfo, error) {
	return nil, worker.OpenInfo{}, errors.New("fixture runs directly")
}

func (inspectionBackend) Run(_ worker.Session, req worker.Request) (worker.Session, string, error) {
	if req.Descriptor.Role != worker.ReadOnly || req.Descriptor.Model != "fixture-inspector" {
		return nil, "", errors.New("fixture received the wrong worker descriptor")
	}
	return nil, "Inspection complete.", nil
}

func TestRegisteredRuntimeStartsReadOnlyWorker(t *testing.T) {
	t.Parallel()
	s := capabilityService(t, nil)
	const runtime Runtime = "fixture-inspection"
	s.backends.Register(worker.Runtime(runtime), inspectionBackend{})

	report, err := s.RuntimeCapabilities(t.Context(), RuntimeCapabilitiesInput{})
	if err != nil || !slices.ContainsFunc(report.Runtimes, func(entry RuntimeCapabilities) bool { return entry.Runtime == runtime }) {
		t.Fatalf("registered runtime missing from capabilities: %+v, %v", report, err)
	}
	input := StartInput{Runtime: runtime, Role: readOnly, Repository: initStartupTestRepository(t), Task: "Inspect."}
	if _, err := s.Start(input); err == nil || err.Error() != "select fixture-inspector" {
		t.Fatalf("start with unspecified model = %v", err)
	}

	input.Model = "fixture-inspector"
	envFile := databaseEnvFile(t)
	simulatorTests := true
	for _, test := range []struct {
		name string
		set  func(*StartInput)
	}{
		{"allow localhost", func(input *StartInput) { input.AllowLocalhost = []int{5432} }},
		{"simulator tests", func(input *StartInput) { input.SimulatorTests = &simulatorTests }},
		{"env file", func(input *StartInput) { input.Role, input.EnvFile = writing, &envFile }},
	} {
		t.Run(test.name, func(t *testing.T) {
			options := input
			test.set(&options)
			const want = "fixture-inspection does not describe what it offers"
			if _, err := s.Start(options); err == nil || err.Error() != want {
				t.Fatalf("start = %v, want %q", err, want)
			}
		})
	}

	receipt, err := s.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	status, err := s.WaitStatus(t.Context(), receipt.RequestID)
	if err != nil || receipt.Runtime != runtime || status.Status != completed || status.Reply != "Inspection complete." {
		t.Fatalf("registered worker = %+v, %+v, %v", receipt, status, err)
	}
}
