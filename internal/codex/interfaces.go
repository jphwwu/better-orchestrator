package codex

import "github.com/jphwwu/better-orchestrator/internal/worker"

var (
	_ worker.SendNowSupport   = (*Backend)(nil)
	_ worker.SessionAfterStop = (*Backend)(nil)
	_ worker.Describer        = (*Backend)(nil)

	_ worker.ProcessEnder = (*Session)(nil)
)
