package copilot

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Backend runs workers on Copilot CLI.
type Backend struct {
	// UserConfiguration is the source directory for explicit imports. Its
	// default is .copilot in the owner's home.
	UserConfiguration string
	// Scratch holds the home and checkout of the throwaway sessions of the
	// model list and the model check, each removed after use. The service
	// puts it below its state directory and empties it when it starts, so
	// nothing a crash left stays.
	Scratch string
	// StateDirectories are the service's, which the sandbox of Models keeps
	// closed. A worker's descriptor and ValidateModel's caller name their own.
	StateDirectories []string
	// measuringProjectRelease lets the package's opt-in measurement open a
	// project-only worker on a release that is not supported yet. Only tests
	// set it.
	measuringProjectRelease string
}

// ValidateModelName accepts a Copilot model ID such as gpt-6.2-sol or auto:
// a bare ID, no provider prefix. Whether the catalog has it is checked when
// the session opens.
func ValidateModelName(model string) error {
	switch {
	case strings.TrimSpace(model) != model || strings.ContainsAny(model, " \t\r\n"):
		return errors.New("enter the Copilot model ID without whitespace, for example gpt-6.2-sol")
	case strings.Contains(model, "/"):
		return fmt.Errorf("Copilot CLI takes a bare model ID such as gpt-6.2-sol, not %q; a provider/model belongs to OpenCode", model)
	}
	return nil
}

// Describe says what a Copilot CLI worker offers.
func (Backend) Describe(_ string, role worker.Role, _ worker.Host) worker.Capabilities {
	unanswered := ""
	if role == worker.Writing {
		unanswered = "; after a cancel it does not answer in time, the next request opens a new session with excerpts of the earlier ones"
	}
	keeps := worker.Yes("Copilot CLI answers session/cancel and keeps the session; " +
		"the service ends the process, and the next request loads the session in a new one" + unanswered)
	return worker.Capabilities{
		SendNow:            worker.Yes("Copilot CLI stops a running tool call when it takes the message (abort reason user_abort). The model decides whether to run the command again. Queue the message during a long build or test."),
		InterruptAndSend:   keeps,
		CancelKeepsSession: keeps,
		Questions:          worker.Yes("Copilot CLI asks through ACP form elicitation"),
		Approvals:          worker.No("Copilot CLI workers cannot ask for approvals because an answer cannot change what the sandbox allows"),
		SimulatorTests:     worker.SimulatorTestsOfCodexWriters(false, role),
		TestDatabase:       worker.TestDatabase(role),
		Network:            worker.No("the sandbox of a Copilot CLI worker gives its commands no network"),
		MCPServers:         worker.Yes("name the owner's MCP servers at start or import the owner's configuration; built-in servers stay disabled"),
		Skills:             worker.Yes("name the owner's skills at start or import the owner's configuration"),
	}
}

// StopEndsSession reports that a stopped turn keeps the worker's Copilot
// session: Copilot answers session/cancel with stopReason cancelled
// (measured), the service ends the process (Session.run), and the next one
// loads the session. Only a cancel it does not answer in time, a blocked input
// or a stalled request give up a writer's session.
func (b Backend) StopEndsSession(d worker.Descriptor) string {
	return b.Describe("", d.Role, worker.Host{}).CancelKeepsSession.Refusal()
}

// SendNowUnavailable reports that a Copilot CLI worker takes a message
// mid-turn.
func (b Backend) SendNowUnavailable(_ worker.Session, d worker.Descriptor) string {
	return b.Describe("", d.Role, worker.Host{}).SendNow.Refusal()
}

// Access says how a Copilot CLI worker is billed: in GitHub AI Credits of
// the account the CLI is signed in with.
func (s *Session) Access() worker.Access { return worker.Access{BillingMode: worker.BillingCopilot} }

// AccessForPrompt is Access: the account cannot change during a session.
func (s *Session) AccessForPrompt(context.Context) worker.Access { return s.Access() }

// ResumesStoredSession is worker.StoredSessionResumer: a new process
// restores the stored session that Descriptor.ResumeSessionID names (Run).
func (Backend) ResumesStoredSession() bool { return true }

// PreparesAtStart reports that the session opens when the worker starts, so
// an unknown model or a refused setting fails the start.
func (Backend) PreparesAtStart() bool { return true }

// Open starts the worker's Copilot process and session.
func (b Backend) Open(ctx, startup context.Context, d worker.Descriptor, checkout, history string) (worker.Session, worker.OpenInfo, error) {
	if d.ProjectOnly {
		if err := checkProjectDescriptor(d, checkout); err != nil {
			return nil, worker.OpenInfo{}, err
		}
	}
	if err := ExhaustedWorkerError(d.CopilotSessionCredits, d.MaxCredits); err != nil {
		return nil, worker.OpenInfo{}, err
	}
	if err := CheckConfigurationOptions(d.StartAccess); err != nil {
		return nil, worker.OpenInfo{}, err
	}
	var source string
	if importsConfiguration(d.StartAccess) {
		var err error
		source, err = b.configurationSource()
		if err != nil {
			return nil, worker.OpenInfo{}, err
		}
	}
	path, err := binary()
	if err != nil {
		return nil, worker.OpenInfo{}, err
	}
	session, err := open(ctx, startup, openOptions{
		binary: path, home: d.RuntimeHome, checkout: checkout, model: d.Model, effort: d.Effort, role: d.Role, record: d.RecordSession,
		resume: d.ResumeSessionID, access: accessOf(d), configurationSource: source, configuration: d.StartAccess, creditsBySession: d.CopilotSessionCredits, maxCredits: d.MaxCredits,
		noQuestions: d.NoQuestions, owner: d.OwnerDirectory, measuringProjectRelease: b.measuringProjectRelease,
	})
	if err != nil {
		return nil, worker.OpenInfo{}, err
	}
	// A restored session has the charter and every earlier request, unless
	// the worker ran requests in later sessions it never saw.
	if !session.resumed || d.ResumeMissesRequests {
		session.prefix = sessionPrefix(d, checkout, history)
	}
	return session, worker.OpenInfo{
		Provider: "github-copilot", Model: session.model, VerifiedModel: session.model, EffectiveEffort: session.effort, SessionID: session.sessionID,
	}, nil
}

// Run runs one request. A spent session is replaced by a new process: it
// restores the worker's stored session when the descriptor names one
// (ResumeSessionID), otherwise it opens a new session whose first prompt
// carries the history excerpts, and the request says so. Run returns the
// session also after its process ended, so the service can keep its record.
func (b Backend) Run(session worker.Session, req worker.Request) (worker.Session, string, error) {
	if req.Descriptor.ProjectOnly {
		if err := checkProjectDescriptor(req.Descriptor, req.Checkout); err != nil {
			return session, "", err
		}
	}
	if err := ExhaustedWorkerError(req.Descriptor.CopilotSessionCredits, req.Descriptor.MaxCredits); err != nil {
		return session, "", err
	}
	if session != nil && session.Reusable() {
		source, ok := session.(*Session)
		if !ok {
			return nil, "", worker.ForeignSessionError("Copilot CLI")
		}
		if source.projectOnly != req.Descriptor.ProjectOnly {
			return source, "", errors.New("project_only does not match the open session; start a new worker")
		}
		reply, err := source.run(req)
		// The process can exit between the reuse check and the write.
		// Replace it only if the write handed no bytes to Copilot.
		if !errors.Is(err, errUnsent) || req.Cancel.Err() != nil || req.Service.Err() != nil {
			return source, reply, worker.MarkInterrupted(req, err)
		}
	}

	source, err := b.replaceSession(session, req)
	if err != nil {
		if source != nil {
			return source, "", err
		}
		return leftBehind(req.Descriptor), "", err
	}
	reply, err := source.run(req)
	return source, reply, worker.MarkInterrupted(req, err)
}

func (b Backend) replaceSession(session worker.Session, req worker.Request) (*Session, error) {
	var notes []string
	if session != nil {
		session.Close()
		if ended, ok := session.(*Session); ok {
			ended.receiveMu.Lock()
			capErr := exhaustedCreditsError(ended.creditMeter.state, ended.maxCredits)
			saveErr := ended.creditMeter.exhaustionWriteErr
			ended.receiveMu.Unlock()
			if capErr != nil {
				return ended, errors.Join(capErr, saveErr)
			}
			// It holds the worktree until its end is confirmed.
			if err := ended.EndWorkerProcesses(); err != nil {
				return ended, err
			}
			// The service read the worker's credits before the session took
			// what Copilot sent last.
			credits := maps.Clone(req.Descriptor.CopilotSessionCredits)
			if credits == nil {
				credits = map[string]worker.SessionCredits{}
			}
			credits[ended.sessionID] = ended.creditMeter.state
			req.Descriptor.CopilotSessionCredits = credits
			notes = append(notes, fmt.Sprintf("The worker's earlier Copilot CLI process ended (%s); this request runs in a new process.", ended.conn.exitReasonAfterExit()))
			if ended.RestoresAfterStop() && req.Descriptor.ResumeSessionID == "" {
				req.Descriptor.ResumeSessionID = ended.sessionID
			}
		}
	}
	opened, info, err := worker.OpenDuringRequest(b, req)
	if err != nil {
		return nil, err
	}
	source := opened.(*Session)
	// Every session lives in the worker's home, which goes as a whole.
	if err := req.ReplaceStoredSession(info.SessionID, source.keptSessionID, nil, nil); err != nil {
		opened.Close()
		return nil, worker.MarkInterrupted(req, err)
	}
	if req.ObserveMCPServers != nil {
		req.ObserveMCPServers(source)
	}
	if !source.resumed && source.maxCredits > 0 && req.RecordCopilotCredits != nil {
		if err := req.RecordCopilotCredits(info.SessionID, source.creditMeter.state, worker.RequestUsage{}); err != nil {
			log.Printf("Copilot CLI session %s: %v", info.SessionID, err)
		}
	}
	switch {
	case source.resumed:
		notes = append(notes, "Restored the worker's Copilot CLI session with session/load.")
	case source.note != "":
		notes = append(notes, source.note)
	case session != nil:
		notes = append(notes, "Continuing in a new Copilot CLI session with excerpts of the earlier requests.")
	}
	if req.ObserveTool != nil && len(notes) != 0 {
		// One update: each activity replaces the one before it.
		req.ObserveTool(runtime.ToolUpdate{Activity: strings.Join(notes, " ")})
	}
	if req.ObserveAccess != nil {
		req.ObserveAccess(info.Provider, info.Model, source.Access())
	} else if req.ObserveProvider != nil {
		req.ObserveProvider(info.Provider, info.Model)
	}
	return source, nil
}

// leftSession stands for a session that did not open although its process, or
// the one before it, left something running that may change the worktree. It
// holds the worktree by the note in the worker's home.
type leftSession struct {
	home string
	// restores says that the request was to restore the stored session.
	restores bool
}

// leftBehind returns a leftSession when a failed open of a writer left
// something that could not be ended, and nil otherwise.
func leftBehind(d worker.Descriptor) worker.Session {
	left := leftSession{home: d.RuntimeHome, restores: d.ResumeSessionID != ""}
	if d.Role != worker.Writing || d.RuntimeHome == "" || left.EndWorkerProcesses() == nil {
		return nil
	}
	return left
}

func (leftSession) Close()                           {}
func (leftSession) Reusable() bool                   { return false }
func (leftSession) WaitForWork(<-chan struct{}) bool { return false }
func (leftSession) StopBackgroundTerminals() error   { return nil }
func (leftSession) HoldsWorktree()                   {}
func (s leftSession) RestoresAfterStop() bool        { return s.restores }
func (s leftSession) EndWorkerProcesses() error {
	return endPreviousProcess(context.Background(), s.home)
}

// DeleteStoredSessions removes a worker's home without a live session: it
// holds every session the worker owns. Starting Copilot is not needed.
func (Backend) DeleteStoredSessions(ctx context.Context, d worker.Descriptor, _ string, ids []string) []string {
	return removeHome(ctx, d.RuntimeHome, ids)
}

// ValidateModel checks settings against the live catalog of a throwaway
// session in a fresh home, without a prompt: initialize, session/new and the
// config options cost nothing.
func (b Backend) ValidateModel(ctx context.Context, checkout string, stateDirectories []string, settings worker.ModelSettings) error {
	session, err := b.throwawaySession(ctx, checkout, stateDirectories, settings)
	if err != nil {
		return err
	}
	session.close()
	return nil
}

// Models lists the live catalog of a throwaway session.
func (b Backend) Models(ctx context.Context) ([]string, error) {
	directory, err := b.scratchDirectory("checkout-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(directory)

	session, err := b.throwawaySession(ctx, directory, b.StateDirectories, worker.ModelSettings{})
	if err != nil {
		return nil, err
	}
	defer session.close()
	return session.session.catalog, nil
}

// scratchDirectory creates a directory below Scratch.
func (b Backend) scratchDirectory(prefix string) (string, error) {
	if b.Scratch == "" {
		return "", errors.New("the Copilot CLI backend has no directory for throwaway sessions")
	}
	if err := os.MkdirAll(b.Scratch, 0o700); err != nil {
		return "", fmt.Errorf("create the directory for throwaway Copilot CLI sessions: %w", err)
	}
	directory, err := os.MkdirTemp(b.Scratch, prefix)
	if err != nil {
		return "", fmt.Errorf("create a throwaway Copilot CLI directory: %w", err)
	}
	return directory, nil
}

// throwaway is a session in a temporary home that close removes.
type throwaway struct {
	session *Session
	home    string
}

func (t throwaway) close() {
	t.session.Close()
	_ = removeCopilotHome(t.home)
}

func (b Backend) throwawaySession(ctx context.Context, checkout string, stateDirectories []string, settings worker.ModelSettings) (throwaway, error) {
	path, err := binary()
	if err != nil {
		return throwaway{}, err
	}
	home, err := b.scratchDirectory("home-")
	if err != nil {
		return throwaway{}, err
	}
	session, err := open(ctx, ctx, openOptions{
		binary: path, home: home, checkout: checkout, model: settings.Model, effort: settings.Effort, role: worker.ReadOnly,
		access: sandboxAccess{stateDirectories: append(slices.Clone(stateDirectories), b.Scratch)},
	})
	if err != nil {
		_ = removeCopilotHome(home)
		return throwaway{}, err
	}
	return throwaway{session: session, home: home}, nil
}
