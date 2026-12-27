package opencode

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"time"
)

// cancelAnswerLimit bounds how long a canceled request waits for OpenCode
// to answer its prompt after session/cancel. OpenCode 2.4.6 and 2.5.1
// answer at once with stopReason cancelled and keep the session; one that
// does not answer in time is ended.
var cancelAnswerLimit = 5 * time.Second

// endCanceledTurn ends the turn of a canceled request. It stops the host
// sandbox commands Better Orchestrator runs for the turn, answers the
// permission requests OpenCode still waits for as cancelled, sends
// session/cancel and waits for OpenCode's answer to the prompt. Updates
// that arrive until then belong to the canceled turn, and the next prompt
// goes out only afterwards.
//
// An answered cancel keeps the process and its session. The process is
// ended when OpenCode does not answer within cancelAnswerLimit, when the
// cancel cannot be written (a full stdin pipe), and when OpenCode itself
// ended the process or answered with an error; the last two are what
// StopEndedSession reports.
func (s *Session) endCanceledTurn(turn *turnUpdates) {
	turn.canceled = true
	turn.endHostRuns()
	if err := turn.cancelOpenPermissions(s.context); err != nil {
		log.Printf("OpenCode session %s: could not answer a permission request of the canceled turn: %v", s.sessionID, err)
	}

	prompt := s.openPrompt
	if prompt == nil || s.retired.Load() {
		// No prompt runs, or a failed write already ended the process.
		return
	}
	if err := s.send(s.context, message{Method: "session/cancel", Params: marshal(object{"sessionId": s.sessionID})}); err != nil {
		// send retired the session and ended the process.
		return
	}

	wait, stop := context.WithTimeout(s.context, cancelAnswerLimit)
	defer stop()
	var result struct {
		StopReason string `json:"stopReason"`
	}
	err := s.await(wait, "session/prompt", "", prompt, &result, turn)
	var ended, killed string
	switch {
	case err == nil:
		select {
		case <-s.stopped:
			ended = "OpenCode ended its process after it answered session/cancel"
		default:
			return
		}
	case s.context.Err() != nil:
		// The service stops; Close ends the process.
		s.retired.Store(true)
		return
	case wait.Err() != nil:
		killed = fmt.Sprintf("OpenCode did not answer session/cancel within %s", cancelAnswerLimit)
	case errors.Is(err, errACPDisconnected):
		ended = "OpenCode ended its process after session/cancel"
	default:
		ended = fmt.Sprintf("OpenCode answered the canceled prompt with an error (%v)", err)
	}

	s.stopEnded = ended
	log.Printf("OpenCode session %s: %s; ending its process", s.sessionID, ended+killed)
	s.retired.Store(true)
	s.endProcess()
}

// endProcess ends OpenCode's process group and waits a moment for its
// output to close. The runtime directory stays until Close: the request's
// end still looks for the worker's processes by it (EndWorkerProcesses),
// which also reports an end it could not confirm.
func (s *Session) endProcess() {
	_ = s.input.Close()
	s.endProcessGroup()

	grace := time.NewTimer(time.Second)
	defer grace.Stop()
	select {
	case <-s.stopped:
	case <-grace.C:
	}
}

// endProcessGroup ends OpenCode's process group and reports whether it
// ended or had ended already. When it could not, the first such failure
// becomes what terminate returns, and the service log names it.
func (s *Session) endProcessGroup() bool {
	err := s.process.Cancel()
	if err == nil || errors.Is(err, os.ErrProcessDone) {
		return true
	}
	if s.stopErr == nil {
		s.stopErr = fmt.Errorf("could not end the process group of OpenCode ACP (pid %d): %w", s.process.Process.Pid, err)
		log.Printf("OpenCode session %s: %v", s.sessionID, s.stopErr)
	}
	return false
}

// StopEndedSession returns what showed that OpenCode itself ended the
// session or its process after a cancel, or "" when it kept them or Better
// Orchestrator ended the process (worker.StopObserver).
func (s *Session) StopEndedSession() string {
	return s.stopEnded
}

// openPermission is a permission request OpenCode waits for: what it asks
// for, and how to answer it on a context.
type openPermission struct {
	tool   string
	answer func(context.Context, string) error
}

// trackPermission records a permission request OpenCode waits for and
// returns its answer on ctx, the request's context, which answers it at most
// once.
func (turn *turnUpdates) trackPermission(ctx context.Context, callbackID, tool string, answer func(context.Context, string) error) func(string) error {
	turn.permissionMu.Lock()
	if turn.openPermissions == nil {
		turn.openPermissions = make(map[string]openPermission)
	}
	turn.openPermissions[callbackID] = openPermission{tool: tool, answer: answer}
	turn.permissionMu.Unlock()
	turn.notePermission(callbackID, tool, true)

	return func(option string) error {
		turn.permissionMu.Lock()
		_, open := turn.openPermissions[callbackID]
		delete(turn.openPermissions, callbackID)
		turn.permissionMu.Unlock()
		if !open {
			return nil
		}
		turn.notePermission(callbackID, tool, false)
		return answer(ctx, option)
	}
}

// notePermission tells the observer that a permission request opened or
// was answered.
func (turn *turnUpdates) notePermission(callbackID, tool string, open bool) {
	if turn.observePermission != nil {
		turn.observePermission(callbackID, tool, open)
	}
}

// cancelOpenPermissions answers every permission request still open as
// cancelled: ACP asks the client to do so once it cancels a prompt. It
// answers on ctx, the session's context: the canceled request's own context
// has ended and would drop the answer.
func (turn *turnUpdates) cancelOpenPermissions(ctx context.Context) error {
	turn.permissionMu.Lock()
	open := turn.openPermissions
	turn.openPermissions = nil
	turn.permissionMu.Unlock()

	var err error
	for callbackID, permission := range open {
		turn.notePermission(callbackID, permission.tool, false)
		err = errors.Join(err, permission.answer(ctx, ""))
	}
	return err
}
