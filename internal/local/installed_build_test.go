package local

import (
	debugbuild "debug/buildinfo"
	"os"
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
)

func TestInstalledBuildReadsTheBinaryOnDisk(t *testing.T) {
	executable, err := resolvedExecutable()
	if err != nil {
		t.Fatal(err)
	}
	disk, err := debugbuild.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	if got := InstalledBuild(); got == nil || *got != buildinfo.From(disk) {
		t.Errorf("InstalledBuild = %v, want the build of %s", got, executable)
	}
}

func TestInstalledBuildIsUnknownForAFileThatIsNoGoBinary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "binary")
	if err := os.WriteFile(path, []byte("not a binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := installedBuildOf(path); got != nil {
		t.Errorf("installedBuildOf = %v, want nil", got)
	}
}
