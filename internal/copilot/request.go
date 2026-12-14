package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// cancelAnswerLimit bounds how long a canceled request waits for Copilot to
// answer its open prompts after session/cancel. Copilot answered within
// about 1.5 s (measured); OpenCode has the same limit. A Copilot that does
// not answer in time is ended. Tests shorten it.
var cancelAnswerLimit = 5 * time.Second

// idleLimit bounds how long a request that did not complete waits for Copilot's
// session.idle, which arrived within milliseconds of the answer (measured).
var idleLimit = time.Second

// turn maps what Copilot streams during one request onto it. A request
// writes one prompt, and one more for every message sent now; it ends once
// Copilot answered all of them. Copilot's notifications carry no prompt or
// turn ID, so everything that arrives until then belongs to the request,
// also after a cancel.
type turn struct {
	session *Session
	req     worker.Request
	id      string
	credits requestCredits

	// Only the goroutine of run uses these.
	text strings.Builder
	// refused are the operations refused during the turn, for the reply.
	refused []refusal
	// unanswered is the last refusal while the model has not gone on after
	// it. One that is left when a prompt ends made Copilot end the turn,
	// which stopReason does not tell (measured for reject_once); cut keeps it,
	// also when another prompt of the request follows.
	unanswered, cut *refusal
	// sessionError is the message of a session.error event.
	sessionError       string
	creditCapExhausted bool
	// model is the model Copilot reported for the last model call.
	model                string
	modelCallOpen        bool
	modelStartedInPrompt bool
	promptReplyStart     int
	// separate starts the text that follows on a new paragraph: a prompt
	// of the request answered end_turn while another one is still open,
	// whose turn follows.
	separate bool
	// closing is the answer that ended the request.
	closing promptAnswer
	// turnEnded is set once a prompt of the request answered end_turn.
	turnEnded     bool
	promptWritten bool
	// taken is set once Copilot reported the request's prompt, and overtaken
	// when it called a model before that (beforeItsPrompt).
	taken, overtaken bool
	// idle is set while Copilot reports that nothing of the session runs.
	idle bool

	// steps are the tool calls of the turn.
	steps steps

	// mu guards the prompts of the request, which a message sent now adds
	// from another goroutine.
	mu sync.Mutex
	// firstText is the text of the request's own prompt, and firstSeen
	// whether its user.message arrived.
	firstText string
	firstSeen bool
	// open are the IDs of the prompts Copilot has not answered yet.
	open map[string]bool
	// ended is set once no further prompt may go out: every prompt is
	// answered, or the request is canceled.
	ended bool
	// canceled is set once session/cancel went out.
	canceled bool
	// sentNow are the messages sent now that wait for their user.message.
	sentNow []*sentNow
	// finished closes when run returns.
	finished chan struct{}

	// gitCalls are the calls of the Git tool.
	gitCalls *gitToolRequest
}

// promptAnswer is Copilot's answer to a session/prompt.
type promptAnswer struct {
	StopReason string       `json:"stopReason"`
	Usage      *promptUsage `json:"usage"`
	// err is the error Copilot answered with instead.
	err error
}

// run sends the request's prompt and maps the turn until Copilot answered
// every prompt of the request, or the process ends. A cancel sends
// session/cancel and keeps the process (cancel).
func (s *Session) run(req worker.Request) (string, error) {
	s.receiveMu.Lock()
	defer s.receiveMu.Unlock()
	s.drainIdle()
	if err := exhaustedCreditsError(s.creditMeter.state, s.maxCredits); err != nil {
		return "", errors.Join(err, s.retryExhaustionWrite())
	}
	if !s.conn.running() && req.Cancel.Err() == nil {
		return "", errUnsent
	}
	if req.ObserveUsage != nil && s.model != "" {
		req.ObserveUsage(worker.UsageUpdate{
			RequestedModel: req.Descriptor.Model, EffectiveModel: s.model, EffectiveEffort: s.effort, VerifiedModel: s.model,
		})
	}

	t := &turn{session: s, req: req, id: req.RequestID, open: map[string]bool{}, finished: make(chan struct{}), steps: steps{calls: map[string]*step{}}}
	t.credits.record = req.RecordCopilotCredits
	defer close(t.finished)
	stop, cancel := context.WithCancel(req.Cancel)
	defer cancel()
	defer context.AfterFunc(req.Service, cancel)()
	t.gitCalls = s.gitTool.begin(stop, t.gitToolEnded)
	reply, err := t.converse()
	t.setModelCall(false)
	if t.promptWritten {
		t.credits.finish(s, req.Cancel.Err() != nil)
	}

	if !t.windDown(err == nil && req.Cancel.Err() == nil) {
		err = errors.Join(err, errors.New("a Git command of the worker did not end in time, so Better Orchestrator ended Copilot CLI"))
	}
	if t.promptWritten {
		s.drainIdle()
		saveErr := s.retryExhaustionWrite()
		if detail := s.creditMeter.state.Exhausted; detail != "" && req.Cancel.Err() == nil {
			if !t.creditCapExhausted {
				err = errors.Join(errors.New(detail), err)
			}
			if saveErr != nil {
				err = errors.Join(err, saveErr)
			}
		}
	}
	return reply, err
}

// windDown waits until the Git calls of the request ended, since it must not
// end while the broker still writes, and reports whether they did in time.
// Meanwhile it takes what Copilot sends after its last answer.
//
// Copilot must not go on working then. A background command outlives
// session/cancel, and once it ends, also when the service ends it, Copilot
// starts a turn of its own to look at the result. That turn runs commands
// outside of any request, and session/cancel does not stop it (all measured).
// So the first model call ends the process, and unless the request completed,
// so does a session that is not idle within idleLimit.
func (t *turn) windDown(completed bool) (gitEnded bool) {
	s := t.session
	ended := make(chan bool, 1)
	go func() { ended <- s.gitTool.end(t.gitCalls) }()
	limit := time.NewTimer(idleLimit)
	defer limit.Stop()
	idle, messages := completed || t.idle, s.conn.messages
	for waiting := true; waiting || !idle && messages != nil; {
		select {
		case gitEnded = <-ended:
			if waiting = false; !gitEnded {
				s.conn.endProcessGroup()
			}
		case event, ok := <-messages:
			if !ok {
				messages = nil
				continue
			}
			idle = idle || sessionEventType(event) == "session.idle"
			if s.handleIdle(event) {
				s.stopWorking()
			}
		case <-limit.C:
			if !idle {
				s.stopWorking()
			}
		}
	}
	return gitEnded
}

// sessionEventType is the type of a Copilot session event, or "".
func sessionEventType(event message) string {
	var params struct {
		Type string `json:"type"`
	}
	if event.Method != sessionEventMethod || !decode(event.Params, &params) {
		return ""
	}
	return params.Type
}

// converse sends the request's prompt and returns its reply.
func (t *turn) converse() (string, error) {
	s, req := t.session, t.req
	text := s.prompt(req.Task)
	req.PromptSent()
	id := s.conn.newID()
	t.mu.Lock()
	t.firstText, t.open[string(id)] = text, true
	t.mu.Unlock()
	if err := s.conn.requestAs(req.Cancel, id, "session/prompt", t.promptParams(text), nil); err != nil {
		if req.Cancel.Err() != nil {
			// The canceled prompt could not be written: Copilot stopped
			// reading, and its process is ended.
			s.endProcess()
			return "", nil
		}
		return "", fmt.Errorf("the Copilot CLI did not take the prompt: %w", err)
	}
	t.promptWritten = true
	detach := req.Steering.Attach(t.sendNow)
	defer detach()

	err := t.await()
	reply := t.reply()
	if t.overtaken && !t.taken && req.Cancel.Err() == nil && !t.creditCapExhausted {
		t.promptWritten = false
		return "", errUnsent
	}
	s.prefix = ""
	switch {
	case req.Cancel.Err() != nil:
		return reply, nil
	case t.creditCapExhausted:
		return reply, errors.New(t.sessionError)
	case errors.Is(err, errDisconnected):
		return reply, fmt.Errorf("the Copilot CLI process ended during the request (%s); the next request starts a new process", s.conn.exitReasonAfterExit())
	case err != nil:
		return reply, err
	case t.closing.err != nil:
		return reply, fmt.Errorf("the Copilot CLI failed the prompt: %w", t.closing.err)
	case t.sessionError != "":
		return reply, fmt.Errorf("the Copilot CLI reported an error: %s", t.sessionError)
	case t.cutOff():
		return reply, fmt.Errorf("the Copilot CLI ended the turn after Better Orchestrator refused %s: %s", t.cut.operation, t.cut.reason)
	}

	switch t.closing.StopReason {
	case "end_turn":
		return reply, nil
	case "refusal":
		return reply, errors.New("the Copilot CLI refused the request")
	case "max_tokens", "max_turn_requests":
		return reply, errors.New("the Copilot CLI reached its turn limit; send a follow-up to continue")
	default:
		return reply, fmt.Errorf("the Copilot CLI ended the request with stop reason %q", t.closing.StopReason)
	}
}

// cutOff reports whether a refusal of the service ended a writer's turn, so
// its work is not finished. A read-only worker's reply stands without the
// step.
func (t *turn) cutOff() bool {
	return t.cut != nil && t.session.role == worker.Writing
}

// promptParams are the params of a session/prompt with text.
func (t *turn) promptParams(text string) object {
	return object{"sessionId": t.session.sessionID, "prompt": []object{{"type": "text", "text": text}}}
}

// await maps what Copilot sends until it answered every prompt of the
// request. A cancel sends session/cancel and waits up to cancelAnswerLimit
// for the answers; then it ends the process.
func (t *turn) await() error {
	conn := t.session.conn
	canceled := t.req.Cancel.Done()
	var limit <-chan time.Time
	for {
		select {
		case <-canceled:
			canceled = nil
			if t.cancel() {
				return nil
			}
			timer := time.NewTimer(cancelAnswerLimit)
			defer timer.Stop()
			limit = timer.C
		case <-limit:
			log.Printf("Copilot CLI session %s: no answer to session/cancel within %s; ending its process", t.session.sessionID, cancelAnswerLimit)
			// What it still sent belongs to the request; then the output ends.
			conn.endProcessGroup()
		case event, ok := <-conn.messages:
			if !ok {
				return errDisconnected
			}
			if !t.takeAnswer(event) {
				t.handle(event)
			} else if t.answered() {
				return nil
			}
		}
	}
}

// cancel sends session/cancel and reports whether no prompt is left open.
// No prompt goes out afterwards: a message sent now whose prompt is not
// written yet is dropped (writeSentNow), and the open ones end once Copilot
// answered them. A write that fails ends the process, whose closed output
// then ends the wait.
func (t *turn) cancel() bool {
	t.mu.Lock()
	t.canceled, t.ended = true, true
	t.sentNow = slices.DeleteFunc(t.sentNow, func(message *sentNow) bool {
		if !message.written {
			delete(t.open, message.id)
		}
		return !message.written
	})
	answered := len(t.open) == 0
	t.mu.Unlock()
	t.setModelCall(false)

	// No Git call may slip in behind the cancel. The running one may finish
	// within a bound (gitTool.begin), and run waits for its end.
	t.session.gitTool.refuseFurther(t.gitCalls)
	params, _ := json.Marshal(object{"sessionId": t.session.sessionID})
	if err := t.session.conn.send(message{Method: "session/cancel", Params: params}); err != nil {
		log.Printf("Copilot CLI session %s: could not send session/cancel: %v", t.session.sessionID, err)
	}
	return answered
}

// isCanceled reports whether session/cancel went out.
func (t *turn) isCanceled() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.canceled
}

// answered reports whether Copilot answered every prompt of the request.
func (t *turn) answered() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.open) == 0
}

// takeAnswer takes Copilot's answer to a prompt of the request and reports
// whether event was one. Once the last open prompt is answered, no further
// prompt goes out.
//
// The usage of an answer counts once. A prompt that answers cancelled while
// another prompt of the request is still open reports none: either it was
// folded into a later prompt's turn, whose answer carries the same usage
// (measured for a message sent now), or the request was canceled and its
// last answer reports it. Every other answer ends a turn of its own and
// reports its usage, final only for the last one of a completed request.
// That a prompt's usage covers its own turn only is assumed.
//
// A last answer cancelled that the service did not ask for, after another
// prompt answered end_turn, was folded into that turn: the request
// completed, and the end_turn answer counted the usage already. That
// Copilot may answer the folded prompt after the turn's end_turn is
// assumed; ticket 09 measures the order.
func (t *turn) takeAnswer(event message) bool {
	if event.Method != "" || len(event.ID) == 0 {
		return false
	}
	t.mu.Lock()
	id := string(event.ID)
	if !t.open[id] {
		t.mu.Unlock()
		return false
	}
	delete(t.open, id)
	last := len(t.open) == 0
	if last {
		t.ended = true
	}
	canceled := t.canceled
	t.mu.Unlock()

	var answer promptAnswer
	switch {
	case event.Error != nil:
		answer.err = event.Error
	case !decode(event.Result, &answer):
		answer.err = errors.New("an unreadable answer")
	}
	t.answeredPrompt(id, answer)

	if answer.err == nil && answer.StopReason == "end_turn" {
		notice := strings.TrimSpace(t.text.String()[t.promptReplyStart:])
		if !t.creditCapExhausted && !t.modelStartedInPrompt && strings.HasPrefix(notice, "Info: Session limit reached.") {
			t.markCreditsExhausted(notice)
		}
		t.promptReplyStart = t.text.Len()
		t.modelStartedInPrompt = false
		t.turnEnded = true
		if t.unanswered != nil {
			t.cut, t.unanswered = t.unanswered, nil
		}
	}
	if !last {
		if answer.StopReason == "end_turn" {
			t.separate = true
			t.reportUsage(answer.Usage, false)
		}
		return true
	}
	t.closing = answer
	if answer.err == nil && answer.StopReason == "cancelled" && !canceled && t.turnEnded {
		t.closing.StopReason = "end_turn"
		if t.sessionError == "" {
			t.reportFinal()
		}
		return true
	}
	completed := answer.err == nil && !canceled && answer.StopReason == "end_turn" && t.sessionError == "" && !t.cutOff()
	t.reportUsage(answer.Usage, completed)
	return true
}
