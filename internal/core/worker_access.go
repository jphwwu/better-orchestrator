package core

// workerCaller is an identified or unidentified caller of the shared service,
// or a caller with access to every worker (the TUI or a private session).
type workerCaller struct {
	ownerID    string
	allWorkers bool
}

type workerAction string

const (
	cancelWorkerAction    workerAction = "cancel it"
	restartWorkerAction   workerAction = "restart it"
	dismissFindingAction  workerAction = "dismiss the finding"
	answerQuestionAction  workerAction = "answer it"
	interruptWorkerAction workerAction = "interrupt it"
	sendNowWorkerAction   workerAction = "send to it"
	closeWorkerAction     workerAction = "close"
	claimWorkerAction     workerAction = "claim"
	waitWorkerAction      workerAction = "wait for it"
)

// refusal checks only ownership. The action still decides when to check,
// which error to return, and what the worker's state allows.
func (caller workerCaller) refusal(ownerID string, action workerAction) string {
	switch {
	case action == claimWorkerAction && caller.ownerID == "":
		return "claim requires a conversation identity"
	case caller.allWorkers:
		return ""
	case ownerID == "":
		if action == closeWorkerAction {
			return "worker has no owning conversation"
		}
	case caller.ownerID == ownerID:
		return ""
	case caller.ownerID == "":
		switch action {
		case closeWorkerAction:
			return "close requires a conversation identity"
		case answerQuestionAction:
			return "answer it from its conversation or in the TUI"
		default:
			return "worker belongs to a conversation; " + string(action) + " from that conversation or in the TUI"
		}
	default:
		if action == claimWorkerAction {
			return "worker already belongs to another conversation"
		}
		return "worker belongs to another conversation"
	}
	return ""
}
