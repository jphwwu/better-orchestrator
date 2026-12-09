//go:build darwin

package claudecode

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Every Claude Code worker reads the dependency caches without a read path:
// its tools through the granted directories, its commands through the
// profile, which denies every secret a link in a cache leads to and writes
// nothing there.
func TestWorkersReadTheDependencyCachesInEveryRole(t *testing.T) {
	for name, writing := range map[string]bool{"read-only": false, "writing": true} {
		t.Run(name, func(t *testing.T) {
			fixture := sandboxtest.NewSecretStoreFixture(t)
			caches := sandboxtest.NewDependencyCaches(t, fixture.Home)
			linked := filepath.Join(caches.Repository, "linked-secret.jar")
			if err := os.Symlink(fixture.Secrets[".ssh"], linked); err != nil {
				t.Fatal(err)
			}
			descriptor := worker.Descriptor{ReadDirectories: []string{fixture.Snapshot}, StateDirectories: []string{fixture.State}}

			granted, grantedCaches := grantedDirectories(descriptor)
			repository, gradle := cachePath(t, caches.Repository), cachePath(t, caches.Gradle)
			if want := []string{fixture.Snapshot, repository, gradle}; !reflect.DeepEqual(granted, want) {
				t.Errorf("granted directories = %q, want %q", granted, want)
			}
			if want := []string{repository, gradle}; !reflect.DeepEqual(grantedCaches, want) {
				t.Errorf("dependency caches = %q, want %q", grantedCaches, want)
			}
			// The settings next to the caches are not granted.
			for _, directory := range granted {
				for _, settings := range caches.Settings {
					if isWithin(directory, cachePath(t, settings)) {
						t.Errorf("the granted directory %s holds %s", directory, settings)
					}
				}
			}
			role := worker.ReadOnly
			if writing {
				role = worker.Writing
			}
			denied := readDirectoryPermissions(t, role, granted)["deny"]
			if !slices.Contains(denied, "Edit(/"+repository+"/**)") || !slices.Contains(denied, "Edit(/"+gradle+"/**)") {
				t.Errorf("edits in the caches are not denied: %q", denied)
			}

			config := t.TempDir()
			directory := t.TempDir()
			projects := filepath.Join(config, "projects")
			profile := readOnlySandbox(fixture.Own, directory, config, projects)
			if writing {
				descriptor.Role, descriptor.Repository, descriptor.CommonGitDir = worker.Writing, t.TempDir(), t.TempDir()
				var err error
				if profile, err = writingSandbox(fixture.Own, directory, config, projects, descriptor); err != nil {
					t.Fatal(err)
				}
			}
			secrets, err := secretStoreRules(fixture.Own, directory, descriptor)
			if err != nil {
				t.Fatal(err)
			}
			caches.AssertReadOnly(t, profile+secrets, []string{linked, fixture.Secrets[".ssh"]})
		})
	}
}

func cachePath(t *testing.T, path string) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return path
}
