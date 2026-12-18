package core

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLegacyWorkerStartRecordsLoadAndKeepTheirJSON(t *testing.T) {
	t.Parallel()
	history, err := os.ReadFile("testdata/legacy-worker-start.json")
	if err != nil {
		t.Fatal(err)
	}
	profile, err := os.ReadFile("testdata/legacy-worker-profiles.json")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "request_legacy.json")
	profilesPath := filepath.Join(dir, workerProfilesFile)
	for file, data := range map[string][]byte{path: history, profilesPath: profile} {
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
	}

	service := newProfileTestService(t, t.Context(), dir)
	saved, err := service.WorkerProfile("legacy-writer")
	if err != nil || saved.Model != "gpt-6.2-sol" || saved.Role != writing {
		t.Fatalf("profile = %+v, %v", saved, err)
	}
	assertStartRecordJSON(t, []byte(`[{"name":"legacy-writer","runtime":"codex","role":"writing","kind":"implementer","model":"gpt-6.2-sol","effort":"high"}]`+"\n"), []WorkerProfile{saved})

	var record historyRecord
	if err := json.Unmarshal(history, &record); err != nil {
		t.Fatal(err)
	}
	assertStartRecordJSON(t, history, record)

	// A profiled replay takes its original arguments, including explicit clears.
	replayed, err := service.Start(StartInput{
		Repository: "/fixture/repo", Profile: saved.Name, SubmissionID: "legacy-start",
		Name: "Legacy", RunLabel: "fixture", Task: "Implement.", AskApprovals: true,
		NoQuestions: profilePointer(false), SimulatorTests: profilePointer(false),
		GitHubRead: []string{}, ReadPaths: []string{}, CheckCommands: []string{},
		EnvFile: profilePointer(""), AllowLocalhost: []int{}, StallAfterSeconds: profilePointer(0),
	})
	if err != nil || !reflect.DeepEqual(replayed, record.Request.Receipt) {
		t.Fatalf("replayed receipt = %+v, %v, want %+v", replayed, err, record.Request.Receipt)
	}
	for file, want := range map[string][]byte{filepath.Join(dir, historyBackup, "request_legacy.json"): history, profilesPath: profile} {
		got, err := os.ReadFile(file)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("loaded record changed at %s: %s (%v)", file, got, err)
		}
	}
}

func assertStartRecordJSON(t *testing.T, want []byte, record any) {
	t.Helper()
	var got bytes.Buffer
	if err := json.NewEncoder(&got).Encode(record); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Bytes(), want) {
		t.Fatalf("encoded record = %s\nwant %s", got.Bytes(), want)
	}
}
