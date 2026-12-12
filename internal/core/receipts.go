package core

import (
	"context"
	"crypto/rand"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type submission struct {
	ID     string `json:"id"`
	Target string `json:"target"`
	// A worker start targets an absolute checkout path. A follow-up targets a worker ID.
	Role         string            `json:"role,omitempty"`
	Profile      string            `json:"profile,omitempty"`
	Runtime      Runtime           `json:"runtime,omitempty"`
	AskApprovals bool              `json:"ask_approvals,omitempty"`
	NoQuestions  *bool             `json:"no_questions,omitempty"`
	Base         string            `json:"base,omitempty"`
	DiffBase     string            `json:"diff_base,omitempty"`
	Commit       worker.CommitMode `json:"commit,omitempty"`
	// Delivery is the follow-up's delivery mode when it is not the default.
	Delivery   DeliveryMode `json:"delivery,omitempty"`
	GitHubRead []string     `json:"github_read,omitzero"`
	ReadPaths  []string     `json:"read_paths,omitempty"`
	// CheckCommands are the start's check commands, when it set any.
	CheckCommands []string `json:"check_commands,omitempty"`
	// EnvFile and AllowLocalhost are the start's, as given: the path, never
	// the file's values.
	EnvFile        *string `json:"env_file,omitempty"`
	AllowLocalhost []int   `json:"allow_localhost,omitempty"`
	SimulatorTests *bool   `json:"simulator_tests,omitempty"`
	// StallAfterSeconds is the start's stall limit, when it set one.
	StallAfterSeconds *int `json:"stall_after_seconds,omitempty"`
	WorkerIdentity
	codex.ModelSettings

	Reviewer         ReviewerOptions  `json:"reviewer,omitzero"`
	NoReview         bool             `json:"no_review,omitempty"`
	ResolvedReviewer *ReviewerOptions `json:"resolved_reviewer,omitempty"`
}

type historyRecord struct {
	// WorkerRevision orders saves of the worker across all its request files.
	WorkerRevision uint64 `json:"worker_revision,omitempty"`
	// WorkerRequests is the highest request sequence the worker had at this
	// save. A build without these fields can add requests after a downgrade,
	// and then this save is out of date.
	WorkerRequests int `json:"worker_requests,omitempty"`

	FinishedSince time.Time   `json:"finished_since,omitzero"`
	Worker        Worker      `json:"worker"`
	Request       Request     `json:"request"`
	Submission    *submission `json:"submission,omitempty"`
	Delivered     *bool       `json:"delivered,omitempty"`

	Thinking []ThinkingBlock `json:"thinking,omitempty"`

	recordedWorkerOwner
}

// Keep the top-level field names used in request history.
type recordedWorkerOwner struct {
	OwnerID    string `json:"worker_owner,omitempty"`
	OwnerLabel string `json:"worker_owner_label,omitempty"`
	// Records from before explicit labels leave it false: their labels are directory names.
	OwnerLabelSet bool  `json:"worker_owner_label_set,omitempty"`
	OwnerLabelRev int64 `json:"worker_owner_label_rev,omitempty"`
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
	if receipt.Runtime == "" {
		// Receipts recorded before the runtime field carry it after a replay.
		receipt.Runtime = s.receiptRuntimeLocked(receipt.WorkerID)
	}

	return receipt, true, nil
}

// Match the submitted path first so a retry works even after the checkout moves.
func (original submission) matches(input submission) bool {
	original.ResolvedReviewer = nil
	if reflect.DeepEqual(original, input) {
		return true
	}
	if !filepath.IsAbs(original.Target) || !filepath.IsAbs(input.Target) {
		return false
	}

	target := input.Target
	input.Target = original.Target
	if !reflect.DeepEqual(original, input) {
		return false
	}

	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		return false
	}
	if resolved == original.Target {
		return true
	}

	previous, err := filepath.EvalSymlinks(original.Target)
	return err == nil && resolved == previous
}

func (s *Service) newRequest(worker Worker, task string, sender Sender, submission submission, reviewer ReviewerOptions) *requestRun {
	reviewer = reviewer.snapshot()
	receipt := Receipt{WorkerID: worker.ID, RequestID: "request_" + rand.Text(), Runtime: worker.Runtime.orDefault()}
	if receipt.Runtime == RuntimeCodex {
		receipt.Model = worker.Model
	}
	var cancelContext context.Context
	var cancel context.CancelFunc
	if worker.ReviewOf != "" {
		cancelContext, cancel = context.WithTimeout(context.Background(), s.reviewTimeout)
	} else {
		cancelContext, cancel = context.WithCancel(context.Background())
	}
	request := &requestRun{
		request: Request{Receipt: receipt, Reviewer: reviewer, Task: task, Sender: sender, Sequence: len(worker.RequestIDs) + 1, Status: queued},
		done:    make(chan struct{}), cancelContext: cancelContext, cancel: cancel, steering: newSteering(),
	}
	if reviewer.CorrectionRounds > 0 {
		request.enableCorrection(worker, reviewer)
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

func (s *Service) indexRequestLocked(run *requestRun) {
	request := run.request
	s.requests[request.RequestID] = run
	if request.submission != nil {
		s.submissions[request.submission.ID] = run
	}
	for _, message := range request.SentNow {
		if message.SubmissionID != "" {
			s.submissions[message.SubmissionID] = run
		}
	}
}
