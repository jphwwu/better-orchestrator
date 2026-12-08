package main

import (
	"os"
	"strings"
	"testing"
)

func TestReferenceDocumentsWorkerCloseCommandToolAndConditions(t *testing.T) {
	data, err := os.ReadFile("../../docs/reference.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"close WORKER_ID", "`close_worker` with `worker_id`", "calling conversation owns the worker",
		"`ready` with no queued request, pending approval, or pending worker question"} {
		if !strings.Contains(string(data), text) {
			t.Errorf("reference is missing %q", text)
		}
	}
}
