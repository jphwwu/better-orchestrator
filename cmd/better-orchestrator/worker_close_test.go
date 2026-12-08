package main

import (
	"os"
	"strings"
	"testing"
)

func TestReadmeDocumentsWorkerCloseCommandToolAndConditions(t *testing.T) {
	data, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"close WORKER_ID", "`close_worker` with `worker_id`", "calling conversation owns the worker",
		"`ready` with no queued request, pending approval, or pending worker question"} {
		if !strings.Contains(string(data), text) {
			t.Errorf("README is missing %q", text)
		}
	}
}
