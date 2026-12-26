package core

import "github.com/jphwwu/better-orchestrator/internal/worker"

// RefusalRetryNote is what a coordinator and the user learn next to a failed
// request the model refused (Request.ModelRefused).
const RefusalRetryNote = "The model refused this request, not Better Orchestrator. The same task will probably be refused again: " +
	"rephrase the task or use another model."

// retryNote explains the risk of repeating the full task.
func (r Request) retryNote() string {
	if r.Status != failed {
		return ""
	}
	if r.UncertainWrite {
		return "A retry repeats the entire task and could duplicate changes. " + worker.UncertainWriteNote
	}
	if r.ModelRefused {
		return RefusalRetryNote
	}
	return ""
}
