package opencode

import (
	"fmt"
	"os"

	"github.com/jphwwu/better-orchestrator/internal/processgroup"
)

// guardRuntimeDirectory removes the directories when the returned cleanup
// runs, or when this process dies before it can.
func guardRuntimeDirectory(directories ...string) (func(), error) {
	// The guard also receives EOF when the coordinator is killed before it
	// can close the ACP session. Give ACP and its own server lease time to
	// close before crash cleanup.
	lease, exited, err := processgroup.Guard(`if ! IFS= read -r done; then /bin/sleep 1; fi
exec /bin/rm -rf -- "$@"`, "opencode-runtime-cleanup", directories...)
	if err != nil {
		return nil, fmt.Errorf("could not start the OpenCode runtime cleanup guard: %w", err)
	}

	return func() {
		_, _ = lease.WriteString("done\n")
		_ = lease.Close()
		<-exited
		for _, directory := range directories {
			_ = os.RemoveAll(directory)
		}
	}, nil
}

func (s *Session) cleanupRuntime() {
	if s.cleanup != nil {
		s.cleanup()
		return
	}

	_ = os.RemoveAll(s.temporaryDirectory)
}
