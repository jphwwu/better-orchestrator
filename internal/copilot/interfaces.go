package copilot

import "github.com/jphwwu/better-orchestrator/internal/worker"

var (
	_ worker.SessionStore     = Backend{}
	_ worker.SendNowSupport   = Backend{}
	_ worker.SessionAfterStop = Backend{}
	_ worker.ModelValidator   = Backend{}
	_ worker.Describer        = Backend{}

	_ worker.SessionDeleter       = (*Session)(nil)
	_ worker.AccessSession        = (*Session)(nil)
	_ worker.RecordKeeper         = (*Session)(nil)
	_ worker.SpentSessionRetainer = (*Session)(nil)
)
