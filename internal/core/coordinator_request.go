package core

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"time"
)

// CoordinatorRequest lists the request fields exposed through status and wait.
// Snapshot continues to carry the complete request for the TUI.
type CoordinatorRequest struct {
	RequestWorkerStatus
	WorkerID             string   `json:"worker_id"`
	RequestID            string   `json:"request_id"`
	SubmoduleWarning     string   `json:"submodule_warning,omitempty"`
	IgnoredProfileFields []string `json:"ignored_profile_fields,omitempty"`
	Task                 string   `json:"task"`
	// CredentialSources says which credential values filtering could not
	// know. Status carries it; waits do not.
	CredentialSources *CredentialSources `json:"credential_sources,omitempty"`
	// TaskTruncated is true when Task holds only its first TaskExcerptLength
	// characters; the whole text comes with --full or include_task.
	TaskTruncated bool            `json:"task_truncated,omitempty"`
	Sender        Sender          `json:"sender"`
	Sequence      int             `json:"sequence"`
	Status        string          `json:"status"`
	Revision      RequestRevision `json:"revision,omitzero"`
	StartedAt     time.Time       `json:"started_at,omitzero"`
	FinishedAt    time.Time       `json:"finished_at,omitzero"`
	ResultRead    bool            `json:"result_read,omitempty"`
	Reply         string          `json:"reply,omitempty"`
	Error         string          `json:"error,omitempty"`
	ModelRefused  bool            `json:"model_refused,omitempty"`
	// Incomplete is set for a canceled or interrupted request: its reply is
	// the partial text the worker wrote before it stopped.
	Incomplete bool `json:"incomplete,omitempty"`
	// CanceledBy names who canceled the request, unknown for a request
	// recorded before the service kept it. The owner ID stays out.
	CanceledBy *CancelSource `json:"canceled_by,omitempty"`
	// WIPCommit names the commit that saved a canceled writer's partial
	// changes. WIPMessage says why they were not committed when they were not.
	WIPCommit  string `json:"wip_commit,omitempty"`
	WIPMessage string `json:"wip_message,omitempty"`
	// RestartedAs and RestartOf link a restarted request and its successor.
	RestartedAs *RestartLink `json:"restarted_as,omitempty"`
	RestartOf   string       `json:"restart_of,omitempty"`
	// InterruptedBy names the request whose message stopped this one;
	// InterruptedRequestID names the request this one stopped.
	InterruptedBy        string `json:"interrupted_by,omitempty"`
	InterruptedRequestID string `json:"interrupted_request_id,omitempty"`
	// ContextLoss says that the interrupt ended the worker's session and
	// which request to resend (ContextLoss).
	ContextLoss *ContextLoss `json:"context_loss,omitempty"`
	// SentNow are the messages that went into the request's running turn
	// (delivery now).
	SentNow []SentNowMessage `json:"sent_now,omitempty"`
	// StepLimit says that the request reached its worker's step limit and
	// whether the worker was asked for its result (StepLimit).
	StepLimit *StepLimit `json:"step_limit,omitempty"`

	// Cost is what this request alone cost as its runtime reported it:
	// tokens, and for Claude Code the dollar figure labeled API-price
	// equivalent next to the billing. State is measured, partial or
	// not_reported; a request whose runtime reported nothing never shows 0.
	// CostTotal adds the request's reviews, verifiers and correction rounds,
	// each unit apart, and says incomplete when a part reported nothing.
	Cost      *CostRecord `json:"cost,omitempty"`
	CostTotal *CostSum    `json:"cost_total,omitempty"`

	StepSummary StepSummary `json:"step_summary"`
	ToolGroups  []ToolGroup `json:"tool_groups,omitempty"`
	// Messages are the worker's messages between its steps, which are not
	// the reply (the last message). Only include_tool_groups lists them;
	// each says how many steps came before it.
	Messages       []WorkerMessage `json:"messages,omitempty"`
	Approvals      []Approval      `json:"approvals,omitempty"`
	Questions      []Question      `json:"questions,omitempty"`
	AwaitingAnswer bool            `json:"awaiting_answer,omitempty"`

	FinishedRevision RequestRevision `json:"finished_revision,omitzero"`
	RequestWorktreeOutcome
	WorktreeRecovery *WorktreeRecovery `json:"worktree_recovery,omitempty"`
	Reviewer         ReviewerOptions   `json:"reviewer,omitzero"`
	// Check is the outcome of the worker's check commands, which run before
	// any review.
	Check         *CheckRun `json:"check,omitempty"`
	Review        *Review   `json:"review,omitempty"`
	ReviewOutcome string    `json:"review_outcome,omitempty" jsonschema:"Outcome on the root request after its review and any corrections finish."`
	// Each entry is a reviewRoundSummary by default or a Review in debug mode.
	ReviewHistory    []any           `json:"review_history,omitempty" jsonschema:"Previous review rounds as summaries by default or complete reviews when include_tool_groups is true"`
	Correction       *CorrectionLoop `json:"correction,omitempty"`
	CorrectionRootID string          `json:"correction_root_id,omitempty"`
	DetailsOmitted   bool            `json:"details_omitted,omitempty"`
	// WaitTimedOut is true when a wait with a timeout ended before the request
	// did; the rest of the result is the request's status at that moment.
	WaitTimedOut bool `json:"wait_timed_out,omitempty"`
	// AlsoStalled lists the other requests of a wait on several IDs that are
	// stalled when the wait returns, each stall episode once. The main result
	// stays the first event.
	AlsoStalled        []StalledRequest       `json:"also_stalled,omitempty"`
	AlsoProgressChecks []RequestProgressCheck `json:"also_progress_checks,omitempty"`
	// AckID identifies the result, questions and stalls to confirm together.
	AckID string `json:"ack_id,omitempty"`
}

// TaskExcerptLength is how many characters of the task status and wait
// return unless the caller asks for the whole text.
const TaskExcerptLength = 500

// WithTaskLimit returns the request with its task cut to TaskExcerptLength
// characters and TaskTruncated set, unless includeTask asks for the whole
// text or the task is that short already.
func (r CoordinatorRequest) WithTaskLimit(includeTask bool) CoordinatorRequest {
	if includeTask {
		return r
	}
	if characters := []rune(r.Task); len(characters) > TaskExcerptLength {
		r.Task = string(characters[:TaskExcerptLength])
		r.TaskTruncated = true
	}
	return r
}

type StepSummary struct {
	Steps      int    `json:"steps"`
	DurationMS *int64 `json:"duration_ms,omitempty"`
	// Failed is the legacy exec failure count, including sandbox failures.
	Failed int `json:"failed_steps"`
	// Denied counts the steps that did not run because policy refused them
	// or the user denied them.
	Denied     int         `json:"denied"`
	LatestTest *TestResult `json:"latest_test,omitempty"`

	OrdinaryFailures int `json:"ordinary_failed_steps,omitempty"`
	// SandboxFailures preserves the legacy count, including reported and
	// suspected restrictions. Explicit refusals still count under Denied.
	SandboxFailures int           `json:"sandbox_failures,omitempty"`
	Failures        []StepFailure `json:"failures,omitempty"`
	FailuresOmitted int           `json:"failures_omitted,omitempty"`

	// MCPServers counts the request's MCP tool calls per server: every
	// selected server (0 when never called, or not attributable where the
	// runtime's steps do not name the server; see MCPUsage) and each other
	// server a step named.
	MCPServers []MCPServerUse `json:"mcp_servers,omitempty"`
}

type TestResult struct {
	Result   string          `json:"result"`
	Revision RequestRevision `json:"revision,omitzero"`
}

type reviewRoundSummary struct {
	Round        int    `json:"round"`
	Verdict      string `json:"verdict"`
	FindingCount int    `json:"finding_count"`
}

func (s RequestStatus) CoordinatorResult(includeToolGroups bool) CoordinatorRequest {
	return s.coordinatorResult(includeToolGroups, false)
}

// CoordinatorBundleResult limits failure details per request in a wait bundle.
func (s RequestStatus) CoordinatorBundleResult(includeToolGroups bool) CoordinatorRequest {
	return s.coordinatorResult(includeToolGroups, true)
}

func (s RequestStatus) coordinatorResult(includeToolGroups, bundled bool) CoordinatorRequest {
	r := s.Request
	result := CoordinatorRequest{
		RequestWorkerStatus:  s.RequestWorkerStatus,
		WorkerID:             r.WorkerID,
		RequestID:            r.RequestID,
		SubmoduleWarning:     r.Revision.submoduleWarning(s.Role),
		IgnoredProfileFields: r.IgnoredProfileFields,
		CredentialSources:    s.CredentialSources,
		Task:                 r.Task,
		Sender:               r.Sender,
		Sequence:             r.Sequence,
		Status:               r.Status,
		Revision:             r.Revision,
		StartedAt:            r.StartedAt,
		FinishedAt:           r.FinishedAt,
		ResultRead:           r.ResultRead,
		Reply:                r.Reply,
		Error:                r.Error,
		ModelRefused:         r.ModelRefused,
		Incomplete:           r.Incomplete(),
		CanceledBy:           r.cancelSource(),
		WIPCommit:            r.WIPCommit,
		WIPMessage:           r.WIPMessage,
		RestartedAs:          r.RestartedAs,
		RestartOf:            r.RestartOf,
		InterruptedBy:        r.InterruptedBy,
		InterruptedRequestID: r.InterruptedRequestID,
		ContextLoss:          r.ContextLoss,
		SentNow:              slices.Clone(r.SentNow),
		StepLimit:            r.StepLimit,
		Cost:                 r.Cost,
		CostTotal:            r.CostTotal,
		StepSummary:          r.stepSummary(bundled, s.StartAccess.MCPServers, s.RequestWorkerStatus.Runtime),
		Approvals:            r.Approvals,
		Questions:            slices.Clone(r.Questions),
		AwaitingAnswer:       s.AwaitingAnswer,
		FinishedRevision:     r.FinishedRevision,
		WorktreeRecovery:     s.WorktreeRecovery,
		Reviewer:             r.Reviewer,
		Check:                r.Check,
		Review:               r.Review,
		ReviewOutcome:        r.reviewOutcome(s.Role == readOnly),
		ReviewHistory:        make([]any, 0, len(r.ReviewHistory)),
		Correction:           r.Correction,
		CorrectionRootID:     r.CorrectionRootID,
		AlsoStalled:          slices.Clone(s.AlsoStalled),
		AlsoProgressChecks:   slices.Clone(s.AlsoProgressChecks),
		AckID:                s.AckID,
	}
	result.RequestWorktreeOutcome = r.RequestWorktreeOutcome.snapshot()
	for i, question := range result.Questions {
		result.Questions[i] = question.coordinatorView()
	}
	if result.CanceledBy != nil {
		result.CanceledBy.OwnerID = ""
	}
	for round, review := range r.ReviewHistory {
		if includeToolGroups {
			result.ReviewHistory = append(result.ReviewHistory, review)
		} else {
			result.ReviewHistory = append(result.ReviewHistory, reviewRoundSummary{round, review.Status, len(review.Findings)})
		}
	}

	if includeToolGroups {
		result.ToolGroups = r.ToolGroups
		result.Messages = slices.Clone(r.messages)
	} else {
		result.Review = r.Review.withoutReviewerFindings()
		result.limitDetails()
	}

	return result
}

// reviewOutcome summarizes the review of a root request. A read-only worker
// has no review to summarize, so the outcome is absent for it; a writer
// without a requested reviewer reads "not requested".
func (r Request) reviewOutcome(readOnlyWorker bool) string {
	if !r.finished() && r.Reviewer.requested() {
		return ""
	}

	if r.CorrectionRootID != "" || (r.Review != nil && r.Review.WriterRequestID != "" && r.Review.WriterRequestID != r.RequestID) {
		return ""
	}

	if loop := r.Correction; loop != nil {
		end := r.loopEnd()
		reviewed := slices.ContainsFunc(loop.Rounds, func(round CorrectionRound) bool { return round.ReviewerRequestID != "" })
		switch {
		case loop.StopReason == "":
			return ""
		case loop.StopReason == "incomplete review" && end.Review.incompleteWithFindings():
			return end.Review.incompleteWithFindingsOutcome()
		case isCheckStopReason(loop.StopReason):
			return checkStopOutcome(loop.StopReason, reviewed)
		case end.Check.blocksReview():
			// Any other stop that follows a failed check says so too.
			return checkStopOutcome(loop.StopReason+"; "+end.Check.stoppedNote(), reviewed)
		case loop.StopReason != reviewClean && loop.StopReason != correctionNoConfirmedFindings:
			return "stopped: " + loop.StopReason
		case loop.Round == 0:
			return "clean"
		case loop.Round == 1:
			return "corrected in 1 round"
		default:
			return fmt.Sprintf("corrected in %d rounds", loop.Round)
		}
	}

	if r.Review == nil {
		if r.Reviewer.requested() && r.Check.blocksReview() {
			return checkStopOutcome(r.Check.stopReason(), false)
		}
		switch {
		case readOnlyWorker:
			return ""
		case r.Reviewer.requested():
			// The reviewer was requested but the request ended before it ran.
			return "no review"
		default:
			return "not requested"
		}
	}

	switch {
	case r.Review.Status == reviewClean, r.Review.Status == cleanAfterVerification:
		return "clean"
	case r.Review.incompleteWithFindings():
		return r.Review.incompleteWithFindingsOutcome()
	case r.Review.Status == reviewIncomplete, r.Review.Status == reviewFindings && r.Review.allFindingsRefuted():
		return "stopped: incomplete review"
	case r.Review.Status == reviewFindings:
		return "findings, no correction requested"
	default:
		return ""
	}
}

// loopEnd is the check and the review that ended the loop: the root's own
// after the first round, those of the round's correction request after a
// later one.
func (r Request) loopEnd() LoopEnd {
	if r.Correction != nil && r.Correction.Round > 0 {
		if r.LoopEnd == nil {
			return LoopEnd{}
		}
		return *r.LoopEnd
	}
	return LoopEnd{Check: r.Check, Review: r.Review}
}

// checkStopOutcome is the outcome of a request whose check did not pass, so
// the review of its latest change did not run. reviewed says that an earlier
// round of the loop was reviewed.
func checkStopOutcome(reason string, reviewed bool) string {
	if reviewed {
		return "stopped: " + reason + ", the review of the latest change did not run"
	}
	return "stopped: " + reason + ", the review did not run"
}

func (r *Review) incompleteWithFindings() bool {
	return r != nil && r.Status == reviewIncomplete && len(r.Findings) > 0
}

func (r *Review) incompleteWithFindingsOutcome() string {
	return "incomplete with findings: not verified, not corrected (" + cmp.Or(r.Reason, r.CaptureError) + ")"
}

func (r *Review) withoutReviewerFindings() *Review {
	if r == nil || len(r.Reviewers) == 0 {
		return r
	}

	review := *r
	review.Reviewers = slices.Clone(r.Reviewers)
	for i := range review.Reviewers {
		review.Reviewers[i].Findings = nil
	}

	return &review
}

func (r Request) stepSummary(bundled bool, selectedMCPServers []string, runtime Runtime) StepSummary {
	summary := StepSummary{Steps: len(r.ToolGroups), MCPServers: r.MCPUsage(selectedMCPServers, runtime)}
	groups, failedSteps, denied := r.outcomes()
	summary.Failed, summary.Denied = failedSteps, denied
	for _, group := range groups {
		diagnostic, counted := r.StepDiagnostic(group)
		if diagnostic.SandboxEvidence == "" {
			continue
		}
		switch {
		case diagnostic.LikelySandbox:
			summary.SandboxFailures++
		case counted:
			summary.OrdinaryFailures++
		}
		if bundled && len(summary.Failures) == bundleStepFailureLimit {
			summary.FailuresOmitted++
			continue
		}
		summary.Failures = append(summary.Failures, diagnostic)
	}

	if !r.StartedAt.IsZero() && !r.FinishedAt.IsZero() && !r.FinishedAt.Before(r.StartedAt) {
		duration := r.FinishedAt.Sub(r.StartedAt).Milliseconds()
		summary.DurationMS = &duration
	}
	if test := r.LatestTest(); test != nil {
		summary.LatestTest = &TestResult{Result: test.Result, Revision: test.Revision}
	}

	return summary
}

func (r *CoordinatorRequest) limitDetails() {
	const metadataBudget = 20_000
	if r.metadataSize() < metadataBudget {
		return
	}

	r.DetailsOmitted = true
	// Full per-item evidence remains available in request_changes.
	if r.Review != nil && len(r.Review.Sources) > 0 {
		r.Review = r.Review.snapshot()
		r.Review.Sources = nil
		for i := range r.Review.Reviewers {
			r.Review.Reviewers[i].Coverage = nil
		}
	}
	r.Check = r.Check.withoutPassedOutput()
	r.Approvals = nil
	r.Questions = slices.DeleteFunc(slices.Clone(r.Questions), func(question Question) bool {
		return question.State != "pending"
	})
	if r.Correction != nil {
		r.Correction = r.Correction.snapshot()
		for i := range r.Correction.Rounds {
			r.Correction.Rounds[i].TestReport = ""
			r.Correction.Rounds[i].Test = nil
		}
	}

	if r.metadataSize() >= metadataBudget {
		r.Check = r.Check.withShortOutput(1024)
	}

	if r.metadataSize() >= metadataBudget {
		r.shortenDiagnostics(metadataBudget)
	}

	if r.metadataSize() >= metadataBudget {
		history := r.ReviewHistory
		first := sort.Search(len(history), func(i int) bool {
			r.ReviewHistory = history[i:]
			return r.metadataSize() < metadataBudget
		})
		r.ReviewHistory = history[first:]
	}

	if r.metadataSize() >= metadataBudget {
		r.limitQuestionText(metadataBudget)
	}
}

// Pending prompts take priority over other details. Limit unusually large
// question text while keeping the IDs and choices needed to answer.
func (r *CoordinatorRequest) limitQuestionText(budget int) {
	onlyQuestions := CoordinatorRequest{Questions: r.Questions}
	if onlyQuestions.metadataSize() < budget {
		return
	}

	for i := range r.Questions {
		r.Questions[i].Prompts = slices.Clone(r.Questions[i].Prompts)
	}

	var fields []*string
	var originals []string
	for i := range r.Questions {
		for j := range r.Questions[i].Prompts {
			prompt := &r.Questions[i].Prompts[j]
			fields = append(fields, &prompt.Question)
			originals = append(originals, prompt.Question)
		}
	}

	apply := func(limit int) {
		for i, field := range fields {
			*field = originals[i]
			if excerpt, _ := diagnosticExcerpt(originals[i], limit); excerpt != "" {
				*field = excerpt
			} else if originals[i] != "" {
				*field = "[question text omitted]"
			}
		}
	}
	limit := sort.Search(budget, func(limit int) bool {
		apply(limit)
		return r.metadataSize() >= budget
	})
	apply(max(0, limit-1))
}

func (r *CoordinatorRequest) shortenDiagnostics(budget int) {
	type diagnostic struct {
		name  string
		value *string
	}
	var fields, replies []diagnostic
	if r.Review != nil {
		r.Review = r.Review.snapshot()
		fields = append(fields, diagnostic{"capture_error", &r.Review.CaptureError}, diagnostic{"reason", &r.Review.Reason})
		if r.Review.Verification != nil {
			fields = append(fields, diagnostic{"reason", &r.Review.Verification.Reason})
			for i := range r.Review.Verification.MalformedReplies {
				replies = append(replies, diagnostic{"malformed_replies", &r.Review.Verification.MalformedReplies[i]})
			}
		}
		for i := range r.Review.Reviewers {
			fields = append(fields, diagnostic{"reason", &r.Review.Reviewers[i].Reason})
			for j := range r.Review.Reviewers[i].MalformedReplies {
				replies = append(replies, diagnostic{"malformed_replies", &r.Review.Reviewers[i].MalformedReplies[j]})
			}
		}
	}

	// The replies come last, so the reasons keep their place in the budget.
	fields = append(fields, replies...)

	messages := make([]string, len(fields))
	for i, field := range fields {
		messages[i] = *field.value
		*field.value = ""
	}

	requestError := r.Error
	r.Error = ""
	remaining := budget - 1 - r.metadataSize()
	const errorOverhead = len(`,"error":`)
	errorText, size := diagnosticExcerpt(requestError, remaining-errorOverhead)
	if errorText != "" {
		r.Error = errorText
		remaining -= size + errorOverhead
	}

	for i, field := range fields {
		overhead := len(field.name) + len(`,"":`)
		message, size := diagnosticPrefix(messages[i], remaining-overhead)
		if message != "" {
			*field.value = message
			remaining -= size + overhead
		}
	}
}

func diagnosticExcerpt(message string, available int) (string, int) {
	if message == "" || available <= len(`""`) {
		return "", 0
	}

	encoded, _ := json.Marshal(message)
	if len(encoded) <= available {
		return message, len(encoded)
	}

	characters := []rune(message)
	excerpt := func(kept int) string {
		start := (kept + 1) / 2
		end := len(characters) - kept/2
		marker := fmt.Sprintf("\n[... %d characters omitted ...]\n", len(characters)-kept)
		return string(characters[:start]) + marker + string(characters[end:])
	}
	firstTooLong := sort.Search(len(characters), func(kept int) bool {
		encoded, _ := json.Marshal(excerpt(kept))
		return len(encoded) > available
	})
	if firstTooLong <= 2 {
		return "", 0
	}

	result := excerpt(firstTooLong - 1)
	encoded, _ = json.Marshal(result)
	return result, len(encoded)
}

func diagnosticPrefix(message string, available int) (string, int) {
	if message == "" || available <= len(`""`) {
		return "", 0
	}

	encoded, _ := json.Marshal(message)
	if len(encoded) <= available {
		return message, len(encoded)
	}

	characters := []rune(message)
	firstTooLong := sort.Search(len(characters)+1, func(length int) bool {
		encoded, _ := json.Marshal(string(characters[:length]))
		return len(encoded) > available
	})
	prefix := string(characters[:firstTooLong-1])
	encoded, _ = json.Marshal(prefix)
	return prefix, len(encoded)
}

func (r CoordinatorRequest) metadataSize() int {
	r.Task, r.Reply = "", ""
	// Failure details have their own limits: one line each, and at most
	// bundleStepFailureLimit per request in a bundle. Counting them here
	// would let many failures push the request's error out of the result.
	r.StepSummary.Failures = nil
	data, _ := json.Marshal(r)
	return len(data)
}
