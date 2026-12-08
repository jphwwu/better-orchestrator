package core

import (
	"encoding/json"
	"slices"
	"sort"
	"time"
)

// CoordinatorRequest lists the request fields exposed through status and wait.
// Snapshot continues to carry the complete request for the TUI.
type CoordinatorRequest struct {
	RequestWorkerStatus
	WorkerID             string          `json:"worker_id"`
	RequestID            string          `json:"request_id"`
	IgnoredProfileFields []string        `json:"ignored_profile_fields,omitempty"`
	Task                 string          `json:"task"`
	Sender               Sender          `json:"sender"`
	Sequence             int             `json:"sequence"`
	Status               string          `json:"status"`
	Revision             RequestRevision `json:"revision,omitzero"`
	StartedAt            time.Time       `json:"started_at,omitzero"`
	FinishedAt           time.Time       `json:"finished_at,omitzero"`
	ResultRead           bool            `json:"result_read,omitempty"`
	Reply                string          `json:"reply,omitempty"`
	Error                string          `json:"error,omitempty"`

	StepSummary StepSummary `json:"step_summary"`
	ToolGroups  []ToolGroup `json:"tool_groups,omitempty"`
	Approvals   []Approval  `json:"approvals,omitempty"`
	Questions   []Question  `json:"questions,omitempty"`

	FinishedRevision RequestRevision `json:"finished_revision,omitzero"`
	Reviewer         ReviewerOptions `json:"reviewer,omitzero"`
	Review           *Review         `json:"review,omitempty"`
	// Each entry is a reviewRoundSummary by default or a Review in debug mode.
	ReviewHistory    []any           `json:"review_history,omitempty" jsonschema:"Previous review rounds as summaries by default or complete reviews when include_tool_groups is true"`
	Correction       *CorrectionLoop `json:"correction,omitempty"`
	CorrectionRootID string          `json:"correction_root_id,omitempty"`
	DetailsOmitted   bool            `json:"details_omitted,omitempty"`
}

type StepSummary struct {
	Steps      int         `json:"steps"`
	DurationMS *int64      `json:"duration_ms,omitempty"`
	Failed     int         `json:"failed_steps"`
	LatestTest *TestResult `json:"latest_test,omitempty"`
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
	r := s.Request
	result := CoordinatorRequest{
		RequestWorkerStatus:  s.RequestWorkerStatus,
		WorkerID:             r.WorkerID,
		RequestID:            r.RequestID,
		IgnoredProfileFields: r.IgnoredProfileFields,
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
		StepSummary:          r.stepSummary(),
		Approvals:            r.Approvals,
		Questions:            r.Questions,
		FinishedRevision:     r.FinishedRevision,
		Reviewer:             r.Reviewer,
		Review:               r.Review,
		ReviewHistory:        make([]any, 0, len(r.ReviewHistory)),
		Correction:           r.Correction,
		CorrectionRootID:     r.CorrectionRootID,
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
	} else {
		result.Review = r.Review.withoutReviewerFindings()
		result.limitDetails()
	}

	return result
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

func (r Request) stepSummary() StepSummary {
	summary := StepSummary{Steps: len(r.ToolGroups)}
	for _, group := range r.ToolGroups {
		if group.Status == failed {
			summary.Failed++
		}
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
	r.Approvals, r.Questions = nil, nil
	if r.Correction != nil {
		r.Correction = r.Correction.snapshot()
		for i := range r.Correction.Rounds {
			r.Correction.Rounds[i].TestReport = ""
			r.Correction.Rounds[i].Test = nil
		}
	}

	if r.Error != "" && r.metadataSize() >= metadataBudget {
		r.shortenError(metadataBudget)
	}

	if r.metadataSize() >= metadataBudget {
		history := r.ReviewHistory
		first := sort.Search(len(history), func(i int) bool {
			r.ReviewHistory = history[i:]
			return r.metadataSize() < metadataBudget
		})
		r.ReviewHistory = history[first:]
	}
}

func (r *CoordinatorRequest) shortenError(budget int) {
	message := r.Error
	r.Error = ""
	available := budget - 1 - r.metadataSize() - len(`,"error":`)
	if available <= len(`""`) {
		return
	}

	characters := []rune(message)
	firstTooLong := sort.Search(len(characters)+1, func(length int) bool {
		encoded, _ := json.Marshal(string(characters[:length]))
		return len(encoded) > available
	})
	r.Error = string(characters[:firstTooLong-1])
}

func (r CoordinatorRequest) metadataSize() int {
	r.Task, r.Reply = "", ""
	data, _ := json.Marshal(r)
	return len(data)
}
