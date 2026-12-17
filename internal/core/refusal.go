package core

// RefusalRetryNote is what a coordinator and the user learn next to a failed
// request the model refused (Request.ModelRefused).
const RefusalRetryNote = "The model refused this request, not Better Orchestrator. The same task will probably be refused again: " +
	"rephrase the task or use another model."

// retryNote is the note beside can_retry for a request the model refused.
func (r Request) retryNote() string {
	if r.Status == failed && r.ModelRefused {
		return RefusalRetryNote
	}
	return ""
}
