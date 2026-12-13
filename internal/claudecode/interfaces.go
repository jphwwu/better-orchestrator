package claudecode

import "github.com/jphwwu/better-orchestrator/internal/worker"

var (
	_ worker.StartModelValidator = Backend{}
	_ worker.SendNowSupport      = Backend{}
	_ worker.SessionAfterStop    = Backend{}
	_ worker.Describer           = Backend{}

	_ worker.ProcessEnder = (*Session)(nil)
	_ worker.RecordKeeper = (*Session)(nil)
)
