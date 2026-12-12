package core

import (
	"slices"
	"testing"
)

func TestGitHubReadProfileIsScopedAtStart(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	s.SetWorkerProfilesDirectory(t.TempDir())
	repos := []string{"org/one", "org/two"}
	if _, err := s.SaveWorkerProfile(WorkerProfileInput{Name: "reader", GitHubRead: &repos}); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ override, want []string }{{nil, repos}, {[]string{}, nil}, {[]string{"org/three"}, []string{"org/three"}}} {
		preview, err := s.PreviewWorkerStart(WorkerStartOptions{Profile: "reader", GitHubRead: test.override})
		if err != nil || !slices.Equal(preview.GitHubRead, test.want) {
			t.Fatalf("override %v: got %v, %v", test.override, preview.GitHubRead, err)
		}
	}
	for _, invalid := range []string{"https://github.com/org/repo", "org/../other", "org/*", "--repo"} {
		if _, err := s.PreviewWorkerStart(WorkerStartOptions{GitHubRead: []string{invalid}}); err == nil {
			t.Errorf("accepted %q", invalid)
		}
	}
}
