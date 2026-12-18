package core

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCleanupStatusIgnoresRequiredFilter(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	for name, value := range map[string]string{"a.txt": "one", ".gitattributes": "a.txt filter=fixture\n"} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"add", "."}, {"config", "filter.fixture.required", "true"}} {
		if _, err := gitOutput(t.Context(), repo, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("two"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Service{}).inspectCleanup(t.Context(), Worker{Repository: repo}); err != nil {
		t.Fatalf("cleanup read used the required filter: %v", err)
	}
}
