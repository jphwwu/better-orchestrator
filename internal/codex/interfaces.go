package codex

import "github.com/jphwwu/better-orchestrator/internal/worker"

var (
	_ worker.PlanLimitsRefresher = (*Backend)(nil)
	_ worker.ModelPicker         = (*Backend)(nil)
	_ worker.StartModelValidator = (*Backend)(nil)
	_ worker.ModelChangeSupport  = (*Backend)(nil)
	_ worker.UnthrottledCommands = (*Backend)(nil)
	_ worker.SendNowSupport      = (*Backend)(nil)
	_ worker.SessionAfterStop    = (*Backend)(nil)
	_ worker.Describer           = (*Backend)(nil)

	_ worker.ProcessEnder = (*Session)(nil)
)
