package core

import (
	"reflect"
	"strings"
	"testing"
)

func TestEveryWorkerStartOptionHasADecision(t *testing.T) {
	t.Parallel()
	keys := make(map[string]bool)
	for _, wire := range []any{StartInput{}, WorkerStartOptions{}, WorkerProfile{}, WorkerProfileInput{}} {
		startOptionJSONKeys(reflect.TypeOf(wire), keys)
	}
	// These identify the request, worker or conversation rather than
	// selecting how a worker starts. Profile name is the profile's key.
	for _, key := range []string{"name", "run_label", "task", "submission_id", "conversation_label"} {
		delete(keys, key)
	}

	status := make(map[string]bool)
	startOptionJSONKeys(reflect.TypeFor[RequestStatus](), status)
	seen := make(map[string]bool)
	for _, option := range startOptionDecisions {
		if !keys[option.key] {
			t.Errorf("stale start option decision for %q", option.key)
		}
		if seen[option.key] {
			t.Errorf("duplicate start option decision for %q", option.key)
		}
		seen[option.key] = true
		if option.hint != noStartHint && option.hint != updateStartHint {
			t.Errorf("%s has no older-service hint decision", option.key)
		}
		if (option.mismatch.differs != nil) == (option.mismatch.reason != "") {
			t.Errorf("%s needs either a mismatch comparison or a reason to skip it", option.key)
		}
		if (option.status.key != "") == (option.status.reason != "") {
			t.Errorf("%s needs either a status field or a reason to omit it", option.key)
		} else if option.status.key != "" && !status[option.status.key] {
			t.Errorf("%s names an unknown status field %q", option.key, option.status.key)
		}
	}
	for key := range keys {
		if !seen[key] {
			t.Errorf("%s needs decisions for the older-service hint, profile mismatch and request status", key)
		}
	}
}

func startOptionJSONKeys(wire reflect.Type, keys map[string]bool) {
	for _, field := range reflect.VisibleFields(wire) {
		if !field.IsExported() && !field.Anonymous {
			continue
		}
		if name, _, _ := strings.Cut(field.Tag.Get("json"), ","); name != "" && name != "-" {
			keys[name] = true
		}
	}
}
