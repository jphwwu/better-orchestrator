package opencode

import "github.com/jphwwu/better-orchestrator/internal/worker"

var (
	_ worker.ModelCheckSupport   = Backend{}
	_ worker.StartModelValidator = Backend{}
	_ worker.ModelChangeSupport  = Backend{}
	_ worker.ProviderSignIn      = Backend{}
	_ worker.SessionStore        = Backend{}
	_ worker.SendNowSupport      = Backend{}
	_ worker.SessionAfterStop    = Backend{}
	_ worker.ModelValidator      = Backend{}
	_ worker.Describer           = Backend{}

	_ worker.ProcessEnder   = (*Session)(nil)
	_ worker.StopObserver   = (*Session)(nil)
	_ worker.SessionDeleter = (*Session)(nil)
	_ worker.AccessSession  = (*Session)(nil)
	_ worker.RecordKeeper   = (*Session)(nil)
)
