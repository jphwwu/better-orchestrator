package copilot

import "github.com/jphwwu/better-orchestrator/internal/worker"

var (
	_ worker.ModelCheckSupport   = Backend{}
	_ worker.Availability        = Backend{}
	_ worker.StartRestrictor     = Backend{}
	_ worker.StartModelValidator = Backend{}
	_ worker.ModelChangeSupport  = Backend{}
	_ worker.SessionHome         = Backend{}
	_ worker.SessionStore        = Backend{}
	_ worker.SendNowSupport      = Backend{}
	_ worker.SessionAfterStop    = Backend{}
	_ worker.ModelValidator      = Backend{}
	_ worker.Describer           = Backend{}

	_ worker.ClosedWorktreeParent = Backend{}
	_ worker.LeftoverEnder        = Backend{}

	_ worker.SessionDeleter       = (*Session)(nil)
	_ worker.AccessSession        = (*Session)(nil)
	_ worker.RecordKeeper         = (*Session)(nil)
	_ worker.SpentSessionRetainer = (*Session)(nil)
	_ worker.WorktreeHolder       = (*Session)(nil)
	_ worker.StopRestorer         = (*Session)(nil)
	_ worker.WorktreeHolder       = leftSession{}
	_ worker.StopRestorer         = leftSession{}
)
