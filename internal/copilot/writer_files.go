package copilot

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// checkWorktreeParent refuses a writer whose worktree another directory could
// take the place of. Copilot resolves the policy's paths again for every
// command, so a worker that moved its worktree away and left a link there
// would write where the link leads (measured). Only a parent that nothing can
// write keeps the worktree in place; the service gives a Copilot writer's
// worktree such a directory of its own.
func checkWorktreeParent(checkout string) error {
	parent := filepath.Dir(checkout)
	info, err := os.Lstat(parent)
	if err != nil {
		return fmt.Errorf("check the directory of the Copilot CLI worker's worktree: %w", err)
	}
	if !info.IsDir() || info.Mode().Perm()&0o222 != 0 {
		return fmt.Errorf("a Copilot CLI worker cannot write in %s: its worktree needs a directory of its own that is closed for writing, "+
			"or a command could put a link in its place", checkout)
	}
	if info, err = os.Lstat(checkout); err != nil || !info.IsDir() {
		return fmt.Errorf("the worktree %s of the Copilot CLI worker is not a directory", checkout)
	}
	return nil
}

// prepareAgentSettings returns the agent settings directories of the worktree
// (sandbox.AgentSettingsDirectories) as the file system spells them, and
// creates the missing ones, empty. Copilot drops a read-only rule for a path
// that does not exist, while one for an existing directory holds in every
// letter case (measured). Git does not see an empty directory.
func prepareAgentSettings(checkout string) ([]string, error) {
	var directories []string
	for _, name := range sandbox.AgentSettingsDirectories {
		path := filepath.Join(checkout, name)
		// The rule would cover a link's target and leave the link itself
		// replaceable, and a file could vanish with a merge.
		if err := ensureDirectory(path); err != nil {
			return nil, fmt.Errorf("a Copilot CLI worker cannot write in a worktree whose %s is not a directory: %w", name, err)
		}
		canonical, err := sandbox.CanonicalPath(path)
		if err != nil {
			return nil, fmt.Errorf("resolve the agent settings %s: %w", path, err)
		}
		directories = append(directories, canonical)
	}
	return directories, nil
}
