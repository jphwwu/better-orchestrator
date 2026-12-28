package core

import (
	"cmp"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func (s *Service) preparePanelLocked(writer Worker, parent *Request, options ReviewerOptions, snapshot *reviewSnapshot) []*workerRun {
	panel := &Review{WriterRequestID: parent.RequestID, BaseCommit: snapshot.Changes.BaseCommit, Revision: snapshot.Changes.Revision, Status: reviewPending, CaptureError: snapshot.Incomplete}
	parent.Review = panel

	task, _ := s.reviewTaskLocked(writer, *parent)
	if _, complete := s.reviewRequestIDsLocked(writer); !complete {
		snapshot.sourceProblem = "Missing prior writer history. Inspect the worktree handover before requesting another review."
	} else if snapshot.instructions != "" && snapshot.instructions != task {
		snapshot.sourceProblem = "Review instructions changed during capture. Request review again."
	}
	if snapshot.sourceProblem != "" {
		panel.CaptureError = snapshot.sourceProblem
	}
	if snapshot.tooLarge || snapshot.sourceProblem != "" {
		panel.Status = reviewIncomplete
		return nil
	}

	panel.BinaryFilesNotRead = snapshot.BinaryFiles
	snapshot.prepareCoverage(panel, task, parent.Check)
	var rootID string
	if root := s.activeCorrectionLocked(*parent); root != nil {
		rootID = root.request.RequestID
	}
	var runs []*workerRun
	for _, spec := range options.panel() {
		spec.Focus = cmp.Or(spec.Focus, "general")
		run := s.prepareReviewerLocked(writer, parent, spec, panel, rootID, task)
		reviewer := run.active.request.Review
		reviewer.sourceText = snapshot.sourceText
		panel.Reviewers = append(panel.Reviewers, reviewer.Reviewers[0])
		runs = append(runs, run)
	}
	first := panel.Reviewers[0]
	if options.verifiesFindings() {
		spec := VerifierSpec{Runtime: first.Runtime}
		if options.Verifier != nil {
			spec = *options.Verifier
		}
		panel.Verification = &FindingVerification{VerifierSpec: spec, Status: "waiting for panel"}
	}
	panel.ReviewerRequestID, panel.ReviewerWorkerID = first.RequestID, first.WorkerID
	if rootID == parent.RequestID {
		parent.Correction = parent.Correction.snapshot()
		parent.Correction.current().ReviewerRequestID = first.RequestID
	}
	return runs
}

func (s *Service) newReviewWorker(writer Worker, writerRequestID string, options ReviewerSpec, kind, name string) *workerRun {
	id := "worker_" + rand.Text()
	access := worker.StartAccess{ReadPaths: slices.Clone(writer.ReadPaths)}
	// A Codex reviewer or verifier inherits the writer's MCP server
	// selection, an empty one included; a writer without a selection leaves
	// it to the Codex configuration, and another runtime keeps its own. The
	// clone keeps the writer's slice to itself.
	if options.Runtime == RuntimeCodex && writer.Runtime.orDefault() == RuntimeCodex {
		access.MCPServers = slices.Clone(writer.MCPServers)
	}
	return &workerRun{
		worker: Worker{ID: id, Repository: s.reviewDirectory(id), ReviewOf: writerRequestID,
			Runtime: options.Runtime, ModelSettings: codex.ModelSettings{Model: options.Model, Effort: options.Effort},
			WorkerIdentity: WorkerIdentity{Name: workerName(name + writer.DisplayName()), Kind: kind, RunLabel: writer.RunLabel},
			Role:           readOnly, Status: queued, StartupPending: true, LatestActivity: "Starting independent review",
			WorkerOwner: writer.WorkerOwner, StartAccess: access, RunBudget: writer.RunBudget},
		wake: make(chan struct{}, 1), startupDone: make(chan struct{}),
	}
}

// All writers that used this worktree contribute instructions and review
// obligations. The successor repeats the active task, but not earlier turns.
func (s *Service) reviewRequestIDsLocked(w Worker) ([]string, bool) {
	ids := w.RequestIDs
	seen := map[string]bool{}
	for w.AdoptedFrom != "" {
		if seen[w.ID] || len(w.RequestIDs) == 0 {
			return nil, false
		}
		seen[w.ID] = true
		first := s.requests[w.RequestIDs[0]]
		if first == nil {
			return nil, false
		}
		prior := s.requests[first.request.RestartOf]
		if prior == nil || prior.request.WorkerID != w.AdoptedFrom || s.setAside[w.AdoptedFrom] {
			return nil, false
		}
		w = s.requestWorkerLocked(prior.request)
		if !slices.Contains(w.RequestIDs, prior.request.RequestID) {
			return nil, false
		}
		ids = slices.Concat(w.RequestIDs, ids)
	}
	return ids, true
}

// reviewTaskLocked is the task a review of parent checks: the first task,
// then every later follow-up and answered question up to parent, each marked
// as overriding, in the order the requests ran. A message with delivery
// interrupt runs ahead of requests queued before it and changes the worktree
// before them. later reports whether there is any such later instruction.
func (s *Service) reviewTaskLocked(writer Worker, parent Request) (task string, later bool) {
	const laterInstruction = "\n\nLater instruction (overrides earlier instructions):\n"
	var requests []Request
	ids, _ := s.reviewRequestIDsLocked(writer)
	for _, id := range ids {
		run := s.requests[id]
		if run == nil {
			continue
		}

		request := run.request
		if id != parent.RequestID && !request.ranForReview() {
			continue
		}
		requests = append(requests, request)
	}
	slices.SortStableFunc(requests, func(a, b Request) int { return ranAt(a).Compare(ranAt(b)) })

	var text strings.Builder
	for _, request := range requests {
		id := request.RequestID

		if request.CorrectionRootID == "" && request.RestartOf == "" && !s.repeatsDeliveredTaskLocked(request) {
			if text.Len() > 0 {
				text.WriteString(laterInstruction)
				later = true
			}
			text.WriteString(request.Task)
		}

		// Answers and messages sent into the running turn reached the worker
		// during the request, in the order of their time.
		type instruction struct {
			at   time.Time
			text string
		}
		var instructions []instruction
		for _, question := range request.Questions {
			// Automatic answers under no-questions are the worker's own assumptions.
			if question.State != "answered" || question.hasSecretPrompt() || question.AnsweredBy == questionAnsweredAutomatically {
				continue
			}
			var answer strings.Builder
			for _, prompt := range question.Prompts {
				fmt.Fprintf(&answer, "Question: %s\nAnswer from %s: %s\n", cmp.Or(prompt.Question, prompt.Header, prompt.ID), question.Answerer(), strings.Join(question.Answers[prompt.ID], ", "))
			}
			instructions = append(instructions, instruction{question.AnsweredAt, answer.String()})
		}
		for _, message := range request.SentNow {
			instructions = append(instructions, instruction{message.SentAt, fmt.Sprintf("Message from the %s during the work: %s\n", message.Sender, message.Text)})
		}
		slices.SortStableFunc(instructions, func(a, b instruction) int { return a.at.Compare(b.at) })
		for _, entry := range instructions {
			text.WriteString(laterInstruction)
			later = true
			text.WriteString(entry.text)
		}

		// Later follow-ups belong to a later review.
		if id == parent.RequestID {
			break
		}
	}

	if text.Len() == 0 {
		return parent.Task, false
	}
	return text.String(), later
}

// repeatsDeliveredTaskLocked reports whether an earlier run already delivered
// the task of this retry. A retry that could not start passes the question on
// to the request it repeats. A retry always follows the request it repeats,
// so a damaged record cannot turn the chain into a circle.
func (s *Service) repeatsDeliveredTaskLocked(request Request) bool {
	for {
		original := s.requests[request.RetryOf]
		if original == nil || original.request.WorkerID != request.WorkerID || original.request.Sequence >= request.Sequence {
			return false
		}
		request = original.request
		if request.ranForReview() {
			return true
		}
	}
}

// A finish time alone can belong to a canceled queue entry or a failed
// start. For older records without a start time, keep completed work and
// requests with evidence of a turn, even if it ended early.
func (r Request) ranForReview() bool {
	return !r.StartedAt.IsZero() || r.Status == completed || r.Revision != (RequestRevision{}) ||
		r.Reply != "" || len(r.ToolGroups)+len(r.SentNow)+len(r.Questions)+len(r.Approvals) > 0
}

// Older requests with neither time precede timed requests in sequence order.
func ranAt(request Request) time.Time {
	return cmp.Or(request.StartedAt, request.FinishedAt)
}

func (s *Service) prepareReviewerLocked(writer Worker, parent *Request, options ReviewerSpec, panel *Review, rootID, reviewTask string) *workerRun {
	run := s.newReviewWorker(writer, parent.RequestID, options, "reviewer", "Review of ")
	scope := "Review only this snapshot."
	if len(run.worker.ReadPaths) > 0 {
		scope = "Review the implementation captured in this snapshot."
	}

	task := fmt.Sprintf("Independently review the implementation of the task below. The snapshot in this directory shows the changes from comparison base %s. "+
		snapshotNavigation+
		"Changed binary files are listed by path, size and type. Their contents are unavailable. You may report findings about their use. "+
		"%s Reply with only the JSON object, without Markdown or any other text. "+
		"The object has verdict (clean, findings, or incomplete) and findings "+
		"(an array of actionable corrections with a message and optional file and positive line for each issue). For incomplete, include a reason. "+
		"Coverage snapshot "+panel.Snapshot+". "+coveragePrompt+
		"Start with any path focus in the task. Check the other captured changes before returning a clean verdict.\n\nReviewer focus: %s. %s You may report any actionable finding.%s\n\nOriginal task:\n%s",
		panel.BaseCommit, scope, options.Focus, reviewerFocusPrompt(options.Focus), passedCheckNote(writer, parent.Check, panel.Revision), reviewTask)
	r := s.newRequest(run.worker, reviewReadPathsPrompt(run.worker)+task, Coordinator, submission{}, ReviewerOptions{})
	member := ReviewerResult{Runtime: options.Runtime, Model: options.Model, Effort: options.Effort, Focus: options.Focus, RequestID: r.request.RequestID, WorkerID: run.worker.ID, Status: reviewPending}
	review := *panel
	review.ReviewerRequestID, review.ReviewerWorkerID, review.Reviewers = member.RequestID, member.WorkerID, []ReviewerResult{member}
	r.request.Review = &review
	r.request.CorrectionRootID = rootID
	run.active = r
	return run
}

// passedCheckNote tells a reviewer which check passed on the revision it
// reviews. The reviewer cannot run it: its snapshot is no buildable
// checkout, and it has no database access even when the check had one.
func passedCheckNote(writer Worker, check *CheckRun, revision RequestRevision) string {
	if !check.completePass(writer.CheckCommands, writer.RequiredCases) || check.Revision.exactMatch(revision) != "verified" {
		return ""
	}
	commands := make([]string, 0, len(check.Commands))
	for _, command := range check.Commands {
		commands = append(commands, strconv.Quote(command.Command))
	}
	with := ""
	if writer.EnvFile != "" || len(writer.AllowLocalhost) > 0 {
		with = ", with the writer's test database (env file and localhost ports)"
	}
	var runs []string
	if n := len(writer.CheckCommands); n > 0 {
		runs = append(runs, strings.Join(commands[:n], ", then ")+" in the writer's worktree, where ignored files may be present")
		commands = commands[n:]
	}
	if len(commands) > 0 {
		runs = append(runs, strings.Join(commands, ", then ")+" in a fresh checkout for each required case")
	}
	return fmt.Sprintf("\n\nThe writer's check passed on the reviewed revision: the service ran %s in the host sandbox%s. "+
		"You cannot run it yourself: this snapshot is not a buildable checkout and you have no database access.", strings.Join(runs, ", then "), with)
}

func reviewReadPathsPrompt(w Worker) string {
	if len(w.ReadPaths) == 0 {
		return ""
	}

	prompt := "Use the writer's read-only paths as context for the snapshot when relevant.\n\n- " + strings.Join(w.ReadPaths, "\n- ") + "\n\n"
	// A Codex sandbox reads every file, so the limit would be false for it.
	if w.Runtime.orDefault() != RuntimeCodex {
		prompt += readPathsLimit + "\n\n"
	}

	return prompt
}

func reviewerFocusPrompt(focus string) string {
	switch focus {
	case "tests":
		return "Look first at test coverage and whether the tests exercise the requested behavior."
	case "correctness":
		return "Look first at behavior, edge cases and errors."
	case "security":
		return "Look first at trust boundaries, permissions and sensitive data."
	default:
		return "Look first at how the implementation meets the original task."
	}
}

func (s *Service) reviewDirectory(workerID string) string {
	return filepath.Join(s.stateDir, ".review-"+workerID)
}

func (s *Service) launchPanelLocked(writer Worker, parent *requestRun, runs []*workerRun, snapshot *reviewSnapshot) error {
	root := s.activeCorrectionLocked(parent.request)
	if len(runs) == 0 {
		return s.stopCorrectionLocked(root, "incomplete review")
	}

	if parent.request.Review.Verification != nil {
		parent.verificationSnapshot = snapshot
	}
	var rootError, launchError error
	if root != nil {
		root.reviewedCode = snapshot.codeDigest
		if root != parent {
			root.request.Correction.current().ReviewerRequestID = parent.request.Review.ReviewerRequestID
			rootError = s.checkpoint(&root.request)
		}
	}
	for i, run := range runs {
		request := run.active
		err := rootError
		if err == nil {
			err = s.recordStartLocked(run, request)
		}
		if err != nil {
			request.cancel()
			entry := &parent.request.Review.Reviewers[i]
			entry.Status, entry.Reason = reviewIncomplete, err.Error()
			launchError = errors.Join(launchError, err)
			continue
		}
		go s.startWorker(run, run.worker, request, nil, snapshot)
	}
	if launchError != nil {
		parent.request.Review.summarize()
		if parent.request.Review.Status != reviewPending {
			parent.verificationSnapshot = nil
			parent.request.Review.noteNotVerified(parent.request.Review.Verification != nil)
			parent.request.Review.Verification = nil
		}
		if err := s.checkpoint(&parent.request); err != nil {
			log.Printf("record incomplete review: %v", err)
		}
		s.stopCorrectionLocked(root, "review failed: "+launchError.Error())
	}
	return launchError
}

func (s *Service) finishReviewLocked(request *requestRun, checkout RequestRevision) {
	child := request.request
	// A combined review has no single parent request to update.
	if strings.HasPrefix(child.Review.WriterRequestID, jointScopePrefix) {
		request.cancel()
		return
	}
	parent := s.requests[child.Review.WriterRequestID]
	if err := s.updateReviewedRequestLocked(parent, child); err != nil {
		log.Printf("record independent review on writer: %v", err)
		s.stopCorrectionLocked(s.activeCorrectionLocked(request.request), "could not record verdict: "+err.Error())
	} else if parent.request.Review.Status != reviewPending {
		s.advanceCorrectionLocked(child, checkout)
	}
	request.cancel()
}

// Save the outcome on the writer before releasing waiters for the reviewer.
// A restart also reconciles the two records if interrupted between writes.
func (s *Service) updateReviewedRequestLocked(parent *requestRun, child Request) error {
	if parent == nil || parent.request.Review == nil {
		return errors.New("independent review has no matching writer request")
	}
	writer, err := s.workerLocked(parent.request.WorkerID)
	if err != nil {
		return err
	}

	panel := parent.request.Review
	if panel.verifies(child.RequestID) {
		// Dismissals made while the verifier ran are only on the writer.
		dismissals := panel.Dismissals
		parent.request.Review = child.Review.snapshot()
		parent.request.Review.Dismissals = dismissals
		return s.checkpoint(&parent.request)
	}
	index := panel.index(child.RequestID)
	if index < 0 || len(child.Review.Reviewers) != 1 {
		return errors.New("independent reviewer is missing from its panel")
	}
	if panel.Reviewers[index].Status != reviewPending {
		return nil
	}
	panel.Reviewers[index] = child.Review.Reviewers[0]
	panel.summarize()
	if panel.Status != reviewPending {
		verifies := panel.Verification != nil
		// Findings that are all dismissed have nothing left to verify.
		if verifies && panel.Status == reviewFindings && len(panel.correctableFindings()) > 0 {
			return s.startVerificationLocked(writer.worker, parent, s.correctionRootLocked(child))
		}
		parent.verificationSnapshot = nil
		panel.Verification = nil
		panel.noteNotVerified(verifies)
	}
	return s.checkpoint(&parent.request)
}

func (r *Review) index(requestID string) int {
	return slices.IndexFunc(r.Reviewers, func(member ReviewerResult) bool { return member.RequestID == requestID })
}

func (r *Review) fail(reason string) {
	r.Status, r.Reason = reviewIncomplete, reason
	for i := range r.Reviewers {
		member := &r.Reviewers[i]
		member.Status, member.Reason = reviewIncomplete, reason
	}
}

func (r *Review) summarize() {
	r.Findings, r.Reason = nil, ""
	pending, findings, incomplete := false, false, r.CaptureError != "" || len(r.Reviewers) == 0
	for _, member := range r.Reviewers {
		switch member.Status {
		case reviewPending:
			pending = true
		case reviewFindings:
			findings = true
		case reviewClean:
			// Only an explicit clean verdict can contribute to a clean panel.
		default:
			incomplete = true
			r.Reason = cmp.Or(r.Reason, member.Reason)
		}
		r.Findings = append(r.Findings, member.Findings...)
	}
	switch {
	case pending:
		r.Status = reviewPending
	case findings:
		r.Status = reviewFindings
	case incomplete:
		r.Status = reviewIncomplete
	default:
		r.Status = reviewClean
	}
}

// The writer owns the panel. Each child keeps only its own durable outcome.
func (s *Service) reviewPanelLocked(request Request) *Review {
	review := request.Review
	if review == nil || review.WriterRequestID == request.RequestID {
		return review
	}
	if parent := s.requests[review.WriterRequestID]; parent != nil {
		if current := parent.request.Review; current != nil && (current.index(request.RequestID) >= 0 || current.verifies(request.RequestID)) {
			return current
		}
		for i := range parent.request.ReviewHistory {
			prior := &parent.request.ReviewHistory[i]
			if prior.index(request.RequestID) >= 0 || prior.verifies(request.RequestID) {
				return prior
			}
		}
	}
	return review
}
