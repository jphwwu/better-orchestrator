package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStartAndSubmitReadTaskFilesAndStdinUnchanged(t *testing.T) {
	const task = "  First line with `quotes` and $variables\r\n\nLast line.\n\n"
	path := filepath.Join(t.TempDir(), "task with spaces.md")
	if err := os.WriteFile(path, []byte(task), 0600); err != nil {
		t.Fatal(err)
	}
	stdin, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	originalStdin := os.Stdin
	defer func() { os.Stdin = originalStdin }()
	os.Stdin = stdin

	for _, source := range []string{path, "-"} {
		t.Run(source, func(t *testing.T) {
			starter := &profileTestStarter{}
			if err := runStart(t.Context(), starter, []string{"--repo", ".", "--task-file", source}); err != nil || starter.start.Task != task {
				t.Errorf("start task = %q, error = %v", starter.start.Task, err)
			}
			if _, err := stdin.Seek(0, 0); err != nil {
				t.Fatal(err)
			}
			input, err := parseSubmitArgs([]string{"worker_1", "--task-file", source})
			if err != nil || input.Task != task {
				t.Errorf("submit task = %q, error = %v", input.Task, err)
			}
		})
	}
}

func TestStartAndSubmitRefuseInvalidTaskFilesBeforeSubmitting(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.md")
	if err := os.WriteFile(empty, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{"missing", []string{"--task-file", filepath.Join(dir, "missing.md")}, "read task file"},
		{"empty", []string{"--task-file", empty}, "task file is empty"},
		{"exclusive", []string{"--task-file", empty, "--task", ""}, "--task and --task-file exclude each other"},
	} {
		t.Run(test.name, func(t *testing.T) {
			starter := &profileTestStarter{}
			err := runStart(t.Context(), starter, append([]string{"--repo", "."}, test.args...))
			if err == nil || !strings.Contains(err.Error(), test.want) || starter.start.Repository != "" {
				t.Errorf("start called with %+v, error = %v, want %q", starter.start, err, test.want)
			}
			_, err = parseSubmitArgs(append([]string{"worker_1"}, test.args...))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("submit error = %v, want %q", err, test.want)
			}
		})
	}
}
