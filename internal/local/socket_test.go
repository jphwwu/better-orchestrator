package local

import (
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
)

func TestListenExplainsASocketPathTooLongForTheSystem(t *testing.T) {
	limit, known := maxSocketPath[goruntime.GOOS]
	if !known {
		t.Skip("no known socket path limit on this system")
	}

	dir := t.TempDir()
	for len(socketPath(dir, coordinator)) <= limit {
		dir = filepath.Join(dir, strings.Repeat("d", 20))
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}

	_, err := listen(dir, coordinator)
	if err == nil || !strings.Contains(err.Error(), stateDirectoryEnv) {
		t.Fatalf("listen error = %v, want a hint to %s", err, stateDirectoryEnv)
	}
}
