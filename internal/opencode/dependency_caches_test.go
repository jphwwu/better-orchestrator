//go:build darwin

package opencode

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Every OpenCode worker reads the dependency caches without a read path:
// its tools through the session's additional directories, its commands
// through the profile, which denies every secret a link in a cache leads to
// and writes nothing there. A writer's unzip -l in a cache runs without
// asking.
func TestWorkersReadTheDependencyCachesInEveryRole(t *testing.T) {
	for name, role := range map[string]worker.Role{"read-only": worker.ReadOnly, "writing": worker.Writing} {
		t.Run(name, func(t *testing.T) {
			fixture := sandboxtest.NewSecretStoreFixture(t)
			caches := sandboxtest.NewDependencyCaches(t, fixture.Home)
			linked := filepath.Join(caches.Gradle, "linked-secret.jar")
			if err := os.Symlink(fixture.Secrets[".aws"], linked); err != nil {
				t.Fatal(err)
			}
			descriptor := worker.Descriptor{Role: role, StateDirectories: []string{fixture.State}}
			if role == worker.Writing {
				descriptor.Repository, descriptor.CommonGitDir = t.TempDir(), t.TempDir()
			}

			policy := workerPolicy(descriptor, fixture.Own)
			repository, gradle := resolvedPath(t, caches.Repository), resolvedPath(t, caches.Gradle)
			if want := []string{repository, gradle}; !reflect.DeepEqual(policy.DependencyCaches, want) {
				t.Fatalf("dependency caches = %q, want %q", policy.DependencyCaches, want)
			}
			if params := policy.newSessionParams(); !reflect.DeepEqual(params["additionalDirectories"], []string{repository, gradle}) {
				t.Errorf("session parameters = %+v", params)
			}
			// The blanket denial goes; the permission rules still refuse the
			// settings next to the caches and every other outside directory.
			denied, permissions := externalDirectoryDenied(t, policy)
			if denied {
				t.Error("a worker with dependency caches kept the denial that blocks them")
			}
			for _, settings := range append(caches.Settings, fixture.Secrets[".ssh"]) {
				if effect := openCodeEffect(permissions, "external_directory", settings); effect != "deny" {
					t.Errorf("external_directory %s = %s, want deny", settings, effect)
				}
			}

			process, err := commandInSandbox(t.Context(), "/usr/bin/true", t.TempDir(), policy, loginFiles{})
			if err != nil {
				t.Fatal(err)
			}
			caches.AssertReadOnly(t, process.Args[2], []string{linked, fixture.Secrets[".aws"]})

			scope := shellScope(policy, os.Environ())
			if !reflect.DeepEqual(scope.DependencyCaches, policy.DependencyCaches) {
				t.Errorf("shell scope caches = %q, want %q", scope.DependencyCaches, policy.DependencyCaches)
			}
			own, err := filepath.EvalSymlinks(fixture.Own)
			if err != nil {
				t.Fatal(err)
			}
			if got := sandbox.ClassifyRuntimeShell("unzip -l "+caches.Jar, own, scope, true); got != sandbox.Read {
				t.Errorf("unzip -l in the Maven repository = %v, want read", got)
			}
		})
	}
}

func resolvedPath(t *testing.T, path string) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return path
}
