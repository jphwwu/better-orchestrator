package worker

import "testing"

func TestLookupOnAMissingRegistryReportsTheRuntimeAsUnsupported(t *testing.T) {
	var registry *Registry
	if backend, err := registry.Lookup(Runtime("codex")); backend != nil || err == nil {
		t.Fatalf("Lookup on a nil registry = %v, %v; want no backend and an error", backend, err)
	}
}
