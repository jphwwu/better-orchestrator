package core

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// GuidePlan describes independent writers on one checkout. Keep its input
// explicit: a local profile must never supply an unmentioned permission.
type GuidePlan struct {
	Joint      *GuideJoint `json:"joint,omitempty"`
	Run        string      `json:"run"`
	Repository string      `json:"repository"`
	Budget     *RunBudget  `json:"run_budget,omitempty"`
	Tasks      []GuideTask `json:"tasks"`
}

type GuideJoint struct {
	Writers  []string     `json:"writers"`
	Reviewer ReviewerSpec `json:"reviewer"`
}

type GuideTask struct {
	MaxCredits    *int              `json:"max_credits,omitempty"`
	Name          string            `json:"name"`
	Task          string            `json:"task"`
	Runtime       Runtime           `json:"runtime"`
	Model         string            `json:"model,omitempty"`
	Effort        *string           `json:"effort,omitempty"`
	Commit        worker.CommitMode `json:"commit,omitempty"`
	ProjectOnly   bool              `json:"project_only,omitempty"`
	AskApprovals  bool              `json:"ask_approvals,omitempty"`
	CheckCommands []string          `json:"check_commands,omitzero"`
	RequiredCases []RequiredCase    `json:"required_cases,omitzero"`
	Reviewer      *ReviewerSpec     `json:"reviewer,omitempty"`
}

type GuideFollow struct {
	RequestID string `json:"request_id"`
	Task      string `json:"task"`
}

type GuideInput struct {
	ReviewID string       `json:"review_id,omitempty"`
	Follow   *GuideFollow `json:"follow,omitempty"`
	Confirm  string       `json:"confirm,omitempty"`
	Plan     GuidePlan    `json:"plan"`
}

type GuideReport struct {
	JointAccess *WorkerAccessReport  `json:"joint_access,omitempty"`
	Confirm     string               `json:"confirm,omitempty"`
	Current     []CoordinatorRequest `json:"current,omitempty"`
	Costs       *RunCostReport       `json:"costs,omitempty"`
	Preview     []WorkerStartPreview `json:"preview,omitempty"`
}

func (p GuidePlan) starts(owner WorkerOwner) ([]StartInput, error) {
	if owner.OwnerID == "" {
		return nil, ErrNoConversation
	}
	if p.Run == "" || p.Run != workerLabel(p.Run) || !filepath.IsAbs(p.Repository) || len(p.Tasks) < 2 {
		return nil, errors.New("guide requires a run, an absolute repository path and at least two tasks")
	}
	seen := map[string]bool{}
	digest := jsonDigest(p)
	var starts []StartInput
	for _, task := range p.Tasks {
		if task.Name == "" || task.Name != workerName(task.Name) || strings.Contains(task.Name, " ") || seen[task.Name] || strings.TrimSpace(task.Task) == "" {
			return nil, fmt.Errorf("each task needs text and a unique one-word name of at most 40 characters: %q", task.Name)
		}
		seen[task.Name] = true
		input := StartInput{
			Repository: p.Repository, RunLabel: p.Run, WorkerOwner: owner, KeepRunOpen: true, Role: writing, Base: "HEAD",
			RunBudget: p.Budget, MaxCredits: task.MaxCredits,
			Name: task.Name, Task: task.Task, Runtime: task.Runtime, Model: task.Model, Effort: task.Effort, Commit: task.Commit,
			ProjectOnly: task.ProjectOnly, AskApprovals: task.AskApprovals, CheckCommands: task.CheckCommands, RequiredCases: task.RequiredCases,
		}
		if task.Reviewer != nil {
			input.Reviewer.Reviewers = []ReviewerSpec{*task.Reviewer}
		}
		input.SubmissionID = "guide:" + jsonDigest([]any{owner.OwnerID, p.Run, len(starts)})
		input.guidePlan = digest
		if err := input.validateRunBudget(); err != nil {
			return nil, err
		}
		starts = append(starts, input)
	}
	return starts, nil
}

func (s *Service) Guide(ctx context.Context, owner WorkerOwner, input GuideInput) (GuideReport, error) {
	starts, err := input.Plan.starts(owner)
	if err != nil {
		return GuideReport{}, err
	}
	report, err := s.guideStatus(starts)
	if err != nil {
		return GuideReport{}, err
	}
	if input.ReviewID != "" {
		if input.Follow != nil || input.Confirm != "" || len(report.Current) != len(starts) {
			return GuideReport{}, errors.New("inspect a started plan before requesting a review")
		}
		for i, current := range report.Current {
			if current.RequestID != input.ReviewID {
				continue
			}
			if !starts[i].Reviewer.requested() || current.Review != nil {
				return GuideReport{}, errors.New("review needs a configured reviewer and a request without a review")
			}
			_, err := s.StartIndependentReview(ctx, ReviewRequestInput{guideRun: input.Plan.Run, WorkerOwner: owner, RequestID: current.RequestID, SubmissionID: "guide-review:" + current.RequestID, Reviewer: starts[i].Reviewer})
			if err != nil {
				return GuideReport{}, err
			}
			return s.guideStatus(starts)
		}
		return GuideReport{}, errors.New("request changed, inspect again")
	}
	if input.Follow != nil {
		if input.Confirm != "" || len(report.Current) != len(starts) {
			return GuideReport{}, errors.New("inspect a started plan before following up")
		}
		for i, current := range report.Current {
			if current.RequestID != input.Follow.RequestID {
				continue
			}
			if !RequestFinished(current.Status) {
				return GuideReport{}, errors.New("finish the current request before following up in the guide")
			}
			start := starts[i]
			if err := guideReviewAccess(start, input.Follow.Task); err != nil {
				return GuideReport{}, err
			}
			target := runSubmitTarget{scope: runScope{owner: owner.OwnerID, label: start.RunLabel}, expectedRequest: current.RequestID}
			next := SubmitInput{WorkerOwner: owner, WorkerID: current.WorkerID, Reviewer: start.Reviewer, Task: input.Follow.Task,
				SubmissionID: "guide-follow:" + jsonDigest([]string{start.SubmissionID, current.RequestID})}
			if _, err := s.submitScoped(ctx, next, Coordinator, nil, nil, &target); err != nil {
				return GuideReport{}, err
			}
			return s.guideStatus(starts)
		}
		return GuideReport{}, errors.New("request changed, inspect the latest result before submitting")
	}
	if len(report.Current) == len(starts) {
		return report, nil
	}

	for _, start := range starts {
		preview, err := s.previewGuideTask(ctx, start)
		if err != nil {
			return GuideReport{}, fmt.Errorf("plan blocked at %s: %w", start.Name, err)
		}
		if len(report.Preview) > 0 && preview.BaseCommit != report.Preview[0].BaseCommit {
			return GuideReport{}, errors.New("source changed during preview, inspect the plan again")
		}
		report.Preview = append(report.Preview, preview)
	}
	if joint := input.Plan.Joint; joint != nil {
		if err := s.previewGuideJoint(ctx, *joint, starts); err != nil {
			return GuideReport{}, fmt.Errorf("joint plan blocked: %w", err)
		}
		access, err := s.guideReviewer(joint.Reviewer)
		if err != nil {
			return GuideReport{}, fmt.Errorf("joint reviewer unavailable: %w", err)
		}
		report.JointAccess = access
	}
	report.Confirm = jsonDigest([]any{owner.OwnerID, starts[0].guidePlan, report.Preview, report.JointAccess})
	if input.Confirm == "" {
		return report, nil
	}
	if input.Confirm != report.Confirm {
		return GuideReport{}, errors.New("preview changed, inspect the plan again")
	}

	// Start persists a submission before opening its runtime asynchronously.
	// Repeating admission after a disconnect replays each recorded receipt.
	for i, start := range starts {
		if err := ctx.Err(); err != nil {
			return GuideReport{}, err
		}
		start.Base = report.Preview[i].BaseCommit
		if _, err := s.Start(start); err != nil {
			return GuideReport{}, fmt.Errorf("stopped at %s after %d admissions, reopen the same plan to inspect: %w", start.Name, i, err)
		}
	}
	return s.guideStatus(starts)
}

// Recover by the original owner-scoped submissions, never by display name.
// A changed plan cannot acquire the existing writers, even after a restart.
func (s *Service) guideStatus(starts []StartInput) (GuideReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var report GuideReport
	var writers []Worker
	scope := runScope{owner: starts[0].WorkerOwner.OwnerID, label: starts[0].RunLabel}
	known := map[string]bool{}
	for _, start := range starts {
		recorded := s.submissions[start.SubmissionID]
		if recorded == nil {
			continue
		}
		key := recorded.request.submission
		if key == nil || key.GuidePlan != start.guidePlan {
			return GuideReport{}, errors.New("this run has a different plan, reopen the original file or choose a fresh run")
		}
		w := s.requestWorkerLocked(recorded.request)
		if !scope.includesSubmitWorker(w) || w.Name != start.Name || s.setAside[w.ID] {
			return GuideReport{}, fmt.Errorf("%s: worker ownership, name, or run changed, inspect list", start.Name)
		}
		status, err := s.statusLocked(w.LatestRequestID)
		if err != nil {
			return GuideReport{}, err
		}
		report.Current = append(report.Current, status.CoordinatorResult(false))
		writers = append(writers, w)
		known[w.ID] = true
	}
	for _, w := range s.failedStarts {
		if scope.includesSubmitWorker(w) && !known[w.ID] {
			return GuideReport{}, errors.New("run has earlier failed starts, choose a fresh run")
		}
	}
	for _, run := range s.workers {
		w := run.worker
		if scope.includesSubmitWorker(w) && !known[w.ID] {
			return GuideReport{}, errors.New("run already has other workers in this conversation, choose a fresh run")
		}
	}
	if len(writers) > 0 {
		if costs, ok := s.runCostReportsLocked(writers, scope.owner, false)[writers[0].costGroup()]; ok {
			report.Costs = &costs
		}
	}
	return report, nil
}

func guideReviewAccess(start StartInput, task string) error {
	if start.ProjectOnly && len(reviewDocuments(task)) > 0 {
		return errors.New("a named review source requires an independent review, unavailable with project_only. Reconsider the plan before starting")
	}
	return nil
}

func (s *Service) previewGuideTask(ctx context.Context, start StartInput) (WorkerStartPreview, error) {
	if err := guideReviewAccess(start, start.Task); err != nil {
		return WorkerStartPreview{}, err
	}
	if err := guideRuntime(start.Runtime, start.Model); err != nil {
		return WorkerStartPreview{}, err
	}
	for _, reviewer := range start.Reviewer.Reviewers {
		if err := guideRuntime(reviewer.Runtime, reviewer.Model); err != nil {
			return WorkerStartPreview{}, err
		}
	}
	preview, err := s.PreviewWorkerStart(start.Options())
	if err != nil {
		return WorkerStartPreview{}, err
	}
	for _, reviewer := range preview.Reviewer.Reviewers {
		if _, err := s.guideReviewer(reviewer); err != nil {
			return WorkerStartPreview{}, fmt.Errorf("reviewer unavailable: %w", err)
		}
	}
	return preview, s.validateReviewModel(ctx, preview.Reviewer)
}

func guideRuntime(rt Runtime, model string) error {
	if rt != RuntimeCodex && rt != RuntimeCopilot {
		return errors.New("choose codex or copilot explicitly for each writer and reviewer")
	}
	if needsCodexFamily(rt, model) {
		return errors.New("pin an exact Codex model or omit it to use the runtime default")
	}
	return nil
}

func (s *Service) previewGuideJoint(ctx context.Context, joint GuideJoint, starts []StartInput) error {
	byName := make(map[string]StartInput)
	for _, start := range starts {
		byName[start.Name] = start
	}
	reviewed := false
	for _, name := range joint.Writers {
		start, ok := byName[name]
		if !ok {
			return fmt.Errorf("unknown or repeated writer %q", name)
		}
		delete(byName, name)
		if start.ProjectOnly || len(start.CheckCommands)+len(start.RequiredCases) == 0 {
			return fmt.Errorf("%s requires checks and permission for a joint review", name)
		}
		reviewed = reviewed || start.Reviewer.requested()
	}
	if len(joint.Writers) < 2 || !reviewed {
		return errors.New("select at least two writers and request an independent review for at least one of them")
	}
	spec := joint.Reviewer
	if spec.Focus != "" {
		return errors.New("joint review covers all selected changes, omit focus")
	}
	if err := guideRuntime(spec.Runtime, spec.Model); err != nil {
		return err
	}
	if err := s.validateReviewer(spec, writing); err != nil {
		return err
	}
	return s.validateReviewerModel(ctx, spec)
}

func (s *Service) guideReviewer(r ReviewerSpec) (*WorkerAccessReport, error) {
	options := WorkerStartOptions{Role: readOnly, Runtime: r.Runtime, Model: r.Model}
	if r.Effort != "" {
		options.Effort = &r.Effort
	}
	preview, err := s.PreviewWorkerStart(options)
	return preview.AccessReport, err
}
