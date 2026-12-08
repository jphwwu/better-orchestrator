package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDoctorJSONReportsFailuresWithoutStartingAServiceOrWriting(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, "state")
	t.Setenv("HOME", home)
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", state)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	// No runtime on PATH: doctor must report it, and must not start a service.
	t.Setenv("PATH", t.TempDir())

	var out bytes.Buffer
	err := runDoctor(context.Background(), []string{"--json"}, &out)

	if !errors.Is(err, errReported) {
		t.Fatalf("err = %v, want errReported for a failing setup", err)
	}
	var report struct {
		OK     bool `json:"ok"`
		Checks []struct {
			ID, Status, Summary, Fix string
		} `json:"checks"`
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out.String())
	}
	if report.OK || len(report.Checks) == 0 {
		t.Errorf("report = %+v, want a failure with checks", report)
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Errorf("state directory exists (err = %v): doctor must not start the service or write", err)
	}
}

func TestDoctorRejectsArguments(t *testing.T) {
	if err := runDoctor(context.Background(), []string{"extra"}, &bytes.Buffer{}); err == nil || errors.Is(err, errReported) {
		t.Errorf("err = %v, want a usage error", err)
	}
}
