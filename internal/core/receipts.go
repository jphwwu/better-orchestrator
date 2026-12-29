package core

import (
	"context"
	"crypto/rand"
	"errors"
	"reflect"
	"slices"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type submission struct {
	GuidePlan   string     `json:"guide_plan,omitempty"`
	RunBudget   *RunBudget `json:"run_budget,omitempty"`
	BudgetOwner string     `json:"budget_owner,omitempty"`
	ProjectOnly bool       `json:"project_only,omitempty"`
	ID          string     `json:"id"`
	Target      string     `json:"target"`
	// A worker start targets an absolute checkout path. A follow-up targets a worker ID.
	Role         string            `json:"role,omitempty"`
	Profile      string            `json:"profile,omitempty"`
	Runtime      Runtime           `json:"runtime,omitempty"`
	AskApprovals bool              `json:"ask_approvals,omitempty"`
	NoQuestions  *bool             `json:"no_questions,omitempty"`
	Base         string            `json:"base,omitempty"`
	DiffBase     string            `json:"diff_base,omitempty"`
	DiffPaths    []string          `json:"diff_paths,omitzero"`
	Commit       worker.CommitMode `json:"commit,omitempty"`

	DiffCommitFiles bool `json:"diff_commit_files,omitempty"`
	// Delivery is the follow-up's delivery mode when it is not the default.
	Delivery      DeliveryMode   `json:"delivery,omitempty"`
	GitHubRead    []string       `json:"github_read,omitzero"`
	ReadPaths     []string       `json:"read_paths,omitzero"`
	MCPServers    []string       `json:"mcp_servers,omitzero"`
	Skills        []string       `json:"skills,omitzero"`
	CopilotConfig string         `json:"copilot_config,omitempty"`
	RequiredCases []RequiredCase `json:"required_cases,omitzero"`
	// CheckCommands are the start's check commands, when it set any.
	CheckCommands []string `json:"check_commands,omitzero"`
	// EnvFile and AllowLocalhost are the start's, as given: the path, never
	// the file's values.
	EnvFile        *string `json:"env_file,omitempty"`
	AllowLocalhost []int   `json:"allow_localhost,omitzero"`
	SimulatorTests *bool   `json:"simulator_tests,omitempty"`
	// StallAfterSeconds is the start's stall limit, when it set one.
	StallAfterSeconds *int `json:"stall_after_seconds,omitempty"`
	MaxCredits        *int `json:"max_credits,omitempty"`
	MaxSteps          *int `json:"max_steps,omitempty"`
	KeepRunOpen       bool `json:"keep_run_open,omitempty"`
	WorkerIdentity
	codex.ModelSettings

	Reviewer         ReviewerOptions  `json:"reviewer,omitzero"`
	NoReview         bool             `json:"no_review,omitempty"`
	ResolvedReviewer *ReviewerOptions `json:"resolved_reviewer,omitempty"`
	// The report belongs to start and its retries, never the request or waits.
	ResolvedAccess *WorkerAccessReport `json:"resolved_access,omitempty"`
}

// replayLocked and acceptance share the same critical section.
func (s *Service) replayLocked(input submission, task string, sender Sender) (Receipt, bool, error) {
	run := s.submissions[input.ID]
	if run == nil {
		if unknown, ok := s.unknownNow[input.ID]; ok {
			return unknown.replay(input, task, sender)
		}
		if s.sendingNow[input.ID] {
			return Receipt{}, true, errors.New("a message with this submission ID is being sent; retry to get its receipt")
		}
		return Receipt{}, false, nil
	}

	if run.request.submission == nil || run.request.submission.ID != input.ID {
		return replaySentNowLocked(run, input, task, sender)
	}

	original := run.request
	if original.Task != task || original.Sender != sender || !original.submission.matches(input) {
		return Receipt{}, true, errors.New("submission ID is already associated with a different submission")
	}

	reviewer := original.submission.Reviewer
	if original.submission.ResolvedReviewer != nil {
		reviewer = *original.submission.ResolvedReviewer
	}
	receipt := original.Receipt.withReview(reviewer)
	receipt.AccessReport = clonePtr(original.submission.ResolvedAccess)
	if receipt.Runtime == "" {
		// Receipts recorded before the runtime field carry it after a replay.
		receipt.Runtime = s.receiptRuntimeLocked(receipt.WorkerID)
	}

	return receipt, true, nil
}

func (s *Service) newRequest(worker Worker, task string, sender Sender, submission submission, reviewer ReviewerOptions) *requestRun {
	reviewer = reviewer.snapshot()
	receipt := worker.startSettings().receipt(worker.ID, "request_"+rand.Text())
	var cancelContext context.Context
	var cancel context.CancelFunc
	if worker.ReviewOf != "" {
		cancelContext, cancel = context.WithTimeout(context.Background(), s.reviewTimeout)
	} else {
		cancelContext, cancel = context.WithCancel(context.Background())
	}
	request := &requestRun{
		request: Request{Receipt: receipt, Reviewer: reviewer, Task: task, Sender: sender,
			Sequence: len(worker.RequestIDs) + 1, Status: queued, SubmittedAt: time.Now().UTC()},
		done: make(chan struct{}), cancelContext: cancelContext, cancel: cancel, steering: newSteering(),
	}
	if worker.RunBudget == nil {
		request.request.costOwner = &worker.WorkerOwner
	}
	if reviewer.CorrectionRounds > 0 {
		request.request.enableCorrection(reviewer)
		request.correctionOwner = worker.OwnerID
	}
	if submission.ID != "" {
		submission.Reviewer = submission.Reviewer.snapshot()
		if submission.Profile != "" || !reflect.DeepEqual(submission.Reviewer, reviewer) {
			submission.ResolvedReviewer = &reviewer
		}
		request.request.submission = &submission
	}

	return request
}

func (receipt Receipt) withReview(reviewer ReviewerOptions) Receipt {
	receipt.IgnoredProfileFields = slices.Clone(receipt.IgnoredProfileFields)
	if reviewer.requested() {
		reviewer = reviewer.snapshot()
		receipt.Reviewer = &reviewer
	}
	if reviewer.CorrectionRounds > 0 {
		receipt.Correction = &ReceiptCorrection{Limit: reviewer.CorrectionRounds}
	}

	return receipt
}

// receiptRuntimeLocked reports the runtime a worker runs on, defaulting to
// Codex for records that predate runtime selection.
func (s *Service) receiptRuntimeLocked(workerID string) Runtime {
	for _, run := range s.workers {
		if run.worker.ID == workerID {
			return run.worker.Runtime.orDefault()
		}
	}

	if dropped, ok := s.failedStarts[workerID]; ok {
		return dropped.Runtime.orDefault()
	}

	return RuntimeCodex
}

// StartReceipt records admission, including on a submission retry. Keep the
// worktree state off follow-ups, request history and other receipt schemas.
type StartReceipt struct {
	Receipt
	WorktreeState string `json:"worktree_state,omitempty"`
}

func (s *Service) StartForCoordinator(input StartInput) (StartReceipt, error) {
	receipt, err := s.Start(input)
	if err != nil {
		return StartReceipt{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	result := StartReceipt{Receipt: receipt}
	// The recorded worker also covers profiles, retries and failed starts.
	if s.recoveryWorkerLocked(receipt.WorkerID).Role == writing {
		result.WorktreeState = "pending"
	}
	return result, nil
}
