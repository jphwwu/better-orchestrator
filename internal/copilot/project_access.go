package copilot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// CheckProjectAccess is used both after profile resolution and on reopen.
// None of these options may add another path to run code or read host files.
func CheckProjectAccess(access worker.StartAccess, approvals bool) error {
	switch {
	case approvals || importsConfiguration(access) || len(access.GitHubRead) > 0 || access.SimulatorTests:
		return errors.New("project_only requires isolated Copilot CLI without approvals, user imports, skills, external MCP servers, GitHub reads or simulator tests; remove these grants or start without the profile")
	case len(access.CheckCommands) > 0 || access.EnvFile != "" || len(access.AllowLocalhost) > 0:
		return errors.New("project_only cannot cover host checks, env files or localhost ports; run checks separately")
	}
	return CheckConfigurationOptions(access)
}

// CheckProjectRuntime is advisory. Each process must also prove the release
// in initialize and report its effective sandbox, including on session/load.
func CheckProjectRuntime(ctx context.Context) error {
	path, err := binary()
	if err != nil {
		return fmt.Errorf("project_only: %w", err)
	}
	release, err := installedRelease(ctx, path)
	if err != nil {
		return fmt.Errorf("project_only: %w", err)
	}
	return checkProjectRelease(release)
}

func checkProjectRelease(release string) error {
	if runtime.GOOS != "darwin" || release != Pin {
		return fmt.Errorf("project_only requires the measured Copilot CLI %s on macOS, found %s on %s; use a separate account with only the required files", Pin, release, runtime.GOOS)
	}
	return nil
}

// An isolated session must not pick up a previous import from its home.
func checkProjectHome(home string) error {
	for _, name := range slices.Concat(userConfigurationEntries, []string{mcpConfigFile, importReceiptFile}) {
		if _, err := os.Lstat(filepath.Join(home, name)); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("project_only cannot establish an isolated Copilot home (%s); start a new worker", name)
		}
	}
	return nil
}

func checkProjectDescriptor(d worker.Descriptor, checkout string) error {
	if err := CheckProjectAccess(d.StartAccess, d.AskApprovals); err != nil {
		return err
	}
	if d.Role != worker.ReadOnly && d.Role != worker.Writing {
		return errors.New("project_only requires a read-only or writing worker")
	}
	for _, path := range d.ReadPaths {
		if !slices.Contains(d.ReadDirectories, path) {
			return fmt.Errorf("project_only: read path %q failed revalidation; start with the intended directories", path)
		}
	}
	roots := append(slices.Clone(d.ReadDirectories), checkout)
	for _, path := range roots {
		resolved, err := sandbox.CanonicalPath(path)
		info, statErr := os.Stat(path)
		if err != nil || resolved != path || statErr != nil || !info.IsDir() {
			return fmt.Errorf("project_only: directory %q is missing or changed; start with its canonical path", path)
		}
	}
	// A file tool can treat a path in the checkout as trusted without an
	// ACP permission request. Refuse escaping or unresolved links before
	// every open and task, including follow-ups on a live session.
	for _, root := range roots {
		if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.Type()&os.ModeSymlink == 0 {
				return err
			}
			target, err := filepath.EvalSymlinks(path)
			if err != nil || !slices.ContainsFunc(roots, func(dir string) bool { return contains(dir, target) }) {
				return fmt.Errorf("cannot verify the target of link %q", path)
			}
			return nil
		}); err != nil {
			return fmt.Errorf("project_only: %w; use a checkout and read paths with links only to existing project files", err)
		}
	}
	return nil
}

// Copilot loads repository instructions itself when opening a session.
// Do not let a link in those inputs bypass the command sandbox.
func checkProjectInstructions(checkout string) error {
	for _, name := range []string{"AGENTS.md", "CLAUDE.md", "GEMINI.md", ".github", ".claude"} {
		root := filepath.Join(checkout, name)
		if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("unverified instruction link %q", path)
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("project_only: %w; use a checkout with local instructions", err)
		}
	}
	return nil
}
