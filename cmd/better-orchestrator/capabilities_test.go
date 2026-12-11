package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type fakeCapabilities struct {
	asked core.RuntimeCapabilitiesInput
	err   error
}

func (f *fakeCapabilities) RuntimeCapabilities(_ context.Context, input core.RuntimeCapabilitiesInput) (core.RuntimeCapabilityReport, error) {
	f.asked = input
	return core.RuntimeCapabilityReport{Runtimes: []core.RuntimeCapabilities{{
		Runtime: core.RuntimeOpenCode, Name: "OpenCode", Version: "2.5.1",
		SignedIn: core.SignIn{State: core.SignInYes},
		Roles:    []core.RoleCapabilities{{Role: "writing", Capabilities: worker.Capabilities{SendNow: worker.Yes("")}}},
	}}}, f.err
}

func TestCapabilitiesPrintsTheServicesReportAsJSON(t *testing.T) {
	source := &fakeCapabilities{}
	var out bytes.Buffer

	err := runCapabilities(t.Context(), []string{"--runtime", "opencode", "--role", "writing"}, &out, source)

	var printed core.RuntimeCapabilityReport
	if err != nil || json.Unmarshal(out.Bytes(), &printed) != nil || len(printed.Runtimes) != 1 || printed.Runtimes[0].Version != "2.5.1" ||
		printed.Runtimes[0].Roles[0].SendNow.Support != worker.Supported {
		t.Fatalf("output = %q, error %v", out.String(), err)
	}
	if source.asked.Runtime != core.RuntimeOpenCode || source.asked.Role != "writing" {
		t.Errorf("asked %+v", source.asked)
	}
}

func TestCapabilitiesPassesThePlainErrorOfTheService(t *testing.T) {
	var out bytes.Buffer

	err := runCapabilities(t.Context(), nil, &out, &fakeCapabilities{err: errors.New("update the service")})

	if err == nil || err.Error() != "update the service" || out.Len() != 0 {
		t.Errorf("output %q, error %v", out.String(), err)
	}
}

func TestCapabilitiesRefusesArguments(t *testing.T) {
	for _, args := range [][]string{{"extra"}, {"--nonsense"}} {
		source := &fakeCapabilities{}
		if err := runCapabilities(t.Context(), args, new(bytes.Buffer), source); err == nil || source.asked != (core.RuntimeCapabilitiesInput{}) {
			t.Errorf("%v: error %v", args, err)
		}
	}
}
