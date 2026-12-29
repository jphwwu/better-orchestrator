package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestPSShowsRecordedWIPAcrossOverviewVersions(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_REPO", "")
	for _, tc := range []struct {
		name, path, want string
	}{
		{"overview", "/ps", "✕ failed · WIP saved · prior interruption"},
		{"snapshot fallback", "/snapshot", "✕ failed · WIP saved · prior interruption"},
		{"older overview without WIP", "/ps", "✕ no worker commit · failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := psStateDirectory(t)
			data := psSnapshot()
			writer := &data.Workers[1]
			writer.Role, writer.Commit, writer.LatestRequestID = "writing", "auto", "latest"
			writer.Name, writer.EffectiveModel, writer.Repository = strings.Repeat("W", 60), strings.Repeat("M", 60), strings.Repeat("R", 60)
			writer.RequestIDs = []string{"old", "interrupted", "latest"}
			data.Requests["old"] = core.Request{Status: "failed"}
			data.Requests["interrupted"] = core.Request{Status: "interrupted"}
			zero := 0
			latest := core.Request{
				Status: "failed", WIPCommit: strings.Repeat("a", 40), WIPMessage: "private details",
				RequestWorktreeOutcome: core.RequestWorktreeOutcome{Commits: &zero},
			}
			if tc.name == "older overview without WIP" {
				latest.WIPCommit = ""
				delete(data.Requests, "interrupted")
			}
			data.Requests["latest"] = latest
			service := startPSHandler(t, root, local.SharedSessionID, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != tc.path {
					http.NotFound(w, r)
					return
				}
				if tc.path == "/snapshot" {
					_ = json.NewEncoder(w).Encode(data)
					return
				}
				_ = json.NewEncoder(w).Encode(data.WorkerOverview())
			})

			got := callPSForTest(t.Context())
			if got.err != nil || !strings.Contains(got.output, tc.want) || !strings.Contains(got.output, "✕1") ||
				strings.Contains(got.output, "no commit") || strings.Contains(got.output, "private details") {
				t.Fatalf("ps = %+v, want %q", got, tc.want)
			}
			for line := range strings.SplitSeq(got.output, "\n") {
				if lipgloss.Width(line) > 100 || strings.Contains(line, "\x1b") {
					t.Fatalf("wide or colored row: %q", line)
				}
			}
			wantPaths := []string{"GET /ps"}
			if tc.path == "/snapshot" {
				wantPaths = append(wantPaths, "GET /snapshot")
			}
			if sent := service.sent(); !slices.Equal(sent, wantPaths) {
				t.Fatalf("ps sent %v, want %v", sent, wantPaths)
			}
		})
	}
}
