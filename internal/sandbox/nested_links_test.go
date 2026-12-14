package sandbox

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// linkedCheckout is a repository with the links, name to target.
func linkedCheckout(t *testing.T, root string, links map[string]string) string {
	t.Helper()
	checkout := filepath.Join(root, "checkout")
	gitInit(t, checkout)
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(checkout, name)); err != nil {
			t.Fatal(err)
		}
	}
	return checkout
}

func TestPlaceThatCannotBeCheckedKeepsTheOthersInTheLinkQuarantine(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every directory")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	closed, shared := filepath.Join(root, "closed"), filepath.Join(root, "shared")
	if err := errors.Join(os.Mkdir(shared, 0o700), os.Mkdir(closed, 0)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
	checkout := linkedCheckout(t, root, map[string]string{"shared": shared, "home": filepath.Join(root, "homes", "worker")})

	moved, err := quarantineNestedRepositories(checkout, []string{shared}, filepath.Join(closed, "homes"), filepath.Join(root, "homes"))

	if !errors.Is(err, fs.ErrPermission) {
		t.Errorf("error = %v, want the place that could not be checked", err)
	}
	slices.Sort(moved)
	if want := []string{"home", "shared"}; !slices.Equal(moved, want) {
		t.Errorf("moved %q, want %q", moved, want)
	}
}

// A directory that is really named "*" does not narrow the wildcard.
func TestWildcardPlaceCoversEveryNameNextToADirectoryNamedLikeIt(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sessions", "*", "homes"), 0o700); err != nil {
		t.Fatal(err)
	}
	checkout := linkedCheckout(t, root, map[string]string{
		"other": filepath.Join(root, "sessions", "other", "homes", "worker"), "star": filepath.Join(root, "sessions", "*", "homes", "worker"),
	})

	moved, err := quarantineNestedRepositories(checkout, nil, filepath.Join(root, "sessions", "*", "homes"))

	slices.Sort(moved)
	if want := []string{"other", "star"}; err != nil || !slices.Equal(moved, want) {
		t.Errorf("moved %q, %v, want %q", moved, err, want)
	}
}
