package main

import "testing"

func TestCLIProjectOnlyStartAndPreview(t *testing.T) {
	s := &profileTestStarter{}
	for _, args := range [][]string{{"--project-only"}, {"--preview", "--project-only"}} {
		if err := runStart(t.Context(), s, args); err != nil {
			t.Fatal(err)
		}
	}
	if !s.start.ProjectOnly || !s.preview.ProjectOnly {
		t.Fatal("project_only was lost")
	}
}
