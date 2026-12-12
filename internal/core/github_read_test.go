package core

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestServiceFixesRelativeGitHubConfigPathsAtStartup(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH_CONFIG_DIR", "custom")
	t.Setenv("XDG_CONFIG_HOME", "xdg")
	if _, err := NewService(t.Context(), t.TempDir(), "", ""); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	for name, dir := range map[string]string{"GH_CONFIG_DIR": "custom", "XDG_CONFIG_HOME": "xdg"} {
		if got, want := os.Getenv(name), filepath.Join(cwd, dir); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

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
