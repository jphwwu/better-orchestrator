package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/redact"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// JointCheckReport is an inspection of selected inputs at a point in time.
// Its result identifies what was tested and carries no authority to take it.
type JointCheckReport struct {
	ReadyForDecision bool               `json:"ready_for_decision"`
	CombinedReview   *Review            `json:"combined_review,omitempty"`
	Repository       string             `json:"repository"`
	BaseRef          string             `json:"base_ref,omitempty"`
	BaseCommit       string             `json:"base_commit,omitempty"`
	Tree             string             `json:"tree,omitempty"`
	Files            []string           `json:"files"`
	Writers          []JointCheckWriter `json:"writers"`
	ReviewCoverage   string             `json:"review_coverage"`
	ChecksPassed     bool               `json:"checks_passed"`
	CheckedAt        time.Time          `json:"checked_at,omitzero"`
	Blocker          string             `json:"blocker,omitempty"`
	NextAction       string             `json:"next_action"`
}

// JointCheckBlocker carries recovery guidance from the step that failed.
type JointCheckBlocker struct {
	Cause      error
	NextAction string
}

func (e *JointCheckBlocker) Error() string { return e.Cause.Error() }
func (e *JointCheckBlocker) Unwrap() error { return e.Cause }

func (r *JointCheckReport) SetBlocker(err error) {
	r.ReadyForDecision = false
	r.Blocker = err.Error()
	var blocker *JointCheckBlocker
	switch {
	case errors.As(err, &blocker):
		r.NextAction = blocker.NextAction
	case errors.Is(err, context.Canceled):
		r.NextAction = "Rerun joint-check when ready to inspect the selection again."
	}
}

type JointCheckWriter struct {
	RequiredCases []RequiredCase       `json:"required_cases,omitempty"`
	WorkerID      string               `json:"worker_id"`
	RequestID     string               `json:"request_id"`
	Branch        string               `json:"branch"`
	Path          string               `json:"path"`
	Revision      RequestRevision      `json:"revision"`
	Files         []string             `json:"files"`
	Review        *Review              `json:"review,omitempty"`
	Commands      []string             `json:"commands"`
	Results       []CheckCommandResult `json:"results,omitempty"`
}

type JointCheckInput struct {
	review     func(context.Context, jointEvidence, func() error) (*Review, error)
	Repository string
	// Inspect returns the current, selected requests in the requested order.
	Inspect func(context.Context) ([]RequestChanges, error)
	// Run executes one command through the host sandbox under a heavy slot.
	Run              func(context.Context, sandbox.HostCommand) (sandbox.CommandRun, error)
	StateDirectories []string
	Timeout          time.Duration
}

func RunJointCheck(ctx context.Context, input JointCheckInput) (JointCheckReport, error) {
	return runJointCheck(ctx, input, func() (sandbox.HostDirs, error) {
		return sandbox.NewHostDirs(checkDirectoriesParent, sandbox.RuntimeDirectoryPrefix+"joint-")
	})
}

func runJointCheck(ctx context.Context, input JointCheckInput, newDirs func() (sandbox.HostDirs, error)) (report JointCheckReport, err error) {
	report = JointCheckReport{Repository: input.Repository, ReviewCoverage: "individual writer revisions only; combined tree unreviewed"}
	defer func() {
		if err != nil {
			report.SetBlocker(err)
		}
	}()
	if input.Inspect == nil || input.Run == nil {
		report.NextAction = "Run joint-check with a compatible shared service and host sandbox."
		return report, errors.New("joint-check requires evidence inspection and a sandboxed check runner")
	}
	report.NextAction = "Use a clean checkout of the intended target branch and rerun joint-check."
	base, err := readJointCheckBase(ctx, input.Repository)
	if err != nil {
		return report, err
	}
	report.Repository, report.BaseRef, report.BaseCommit = base.path, base.ref, base.head

	report.NextAction = "Inspect the selected writers and rerun joint-check."
	writers, err := jointCheckWriters(ctx, input.Inspect, base)
	if err != nil {
		return report, err
	}
	report.Writers = writers

	report.NextAction = "Resolve the temporary checkout setup error, then rerun joint-check."
	dirs, err := newDirs()
	if err != nil {
		return report, err
	}
	defer func() {
		if cleanupErr := os.RemoveAll(dirs.Root); cleanupErr != nil {
			err = &JointCheckBlocker{
				Cause:      errors.Join(fmt.Errorf("remove joint checkout %s: %w", dirs.Root, cleanupErr), err),
				NextAction: "Inspect the named temporary directory and rerun joint-check after cleanup.",
			}
		}
	}()
	dirs.StateDirectories = input.StateDirectories
	checkout := filepath.Join(dirs.Root, "checkout")
	report.NextAction = "Resolve the named conflict or repository error, refresh the writer evidence, and rerun joint-check."
	prepareCtx, cancelPrepare := context.WithTimeout(ctx, worktreeAddTimeout)
	combined, err := buildJointCheckout(prepareCtx, checkout, base, writers)
	cancelPrepare()
	if err != nil {
		return report, err
	}
	report.Tree, err = jointGit(ctx, checkout, "rev-parse", "--verify", combined.Head+"^{tree}")
	if err != nil {
		return report, err
	}
	report.Files, err = jointChangedFiles(ctx, checkout, base.head, combined.Head)
	if err != nil {
		return report, err
	}

	var evidence jointEvidence
	if input.review != nil {
		evidence, err = report.jointEvidence(ctx, checkout, combined)
		if err != nil {
			return report, err
		}
	}
	report.NextAction = "Inspect the joint check output, update the affected writers, and rerun joint-check."
	if err := runJointCommands(ctx, input, dirs, checkout, combined, writers); err != nil {
		return report, err
	}

	report.NextAction = "Refresh the target and writer evidence, then rerun joint-check."
	if err := verifyJointSelection(ctx, input, base, writers); err != nil {
		return report, err
	}
	report.ChecksPassed, report.CheckedAt = true, time.Now().UTC()
	report.NextAction = "Combined review required. To request one paid review, rerun joint-check with --submission-id NAME and --reviewer-runtime RUNTIME before the writer IDs."
	if input.review != nil {
		if err := report.inspectJointReview(ctx, input, evidence, base); err != nil {
			return report, err
		}
		if err := verifyJointSelection(ctx, input, base, writers); err != nil {
			report.ChecksPassed = false
			report.NextAction = "Refresh the target and writer evidence, then rerun joint-check."
			return report, err
		}
		report.ReadyForDecision = report.CombinedReview.Status == reviewClean
	}
	return report, nil
}

func verifyJointSelection(ctx context.Context, input JointCheckInput, base jointCheckBase, writers []JointCheckWriter) error {
	current, err := jointCheckWriters(ctx, input.Inspect, base)
	if err != nil {
		return err
	}
	if len(current) != len(writers) {
		return errors.New("writer selection changed during joint-check")
	}
	for i, writer := range writers {
		writer.Files, writer.Results = nil, nil
		if !reflect.DeepEqual(writer, current[i]) {
			return fmt.Errorf("writer %s changed during joint-check; previous request %s, current request %s", writer.WorkerID, writer.RequestID, current[i].RequestID)
		}
	}
	if current, err := readJointCheckBase(ctx, base.path); err != nil {
		return err
	} else if current != base {
		return fmt.Errorf("target %s changed from %s to %s at %s", base.ref, base.head, current.head, current.ref)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

func jointCheckWriters(ctx context.Context, inspect func(context.Context) ([]RequestChanges, error), base jointCheckBase) ([]JointCheckWriter, error) {
	changes, err := inspect(ctx)
	if err != nil {
		return nil, err
	}
	if len(changes) < 2 {
		return nil, errors.New("joint-check requires at least two selected writers")
	}
	writers := make([]JointCheckWriter, 0, len(changes))
	seen := make(map[string]bool)
	reviewed := false
	for _, change := range changes {
		writer, err := jointCheckWriter(ctx, change, base)
		if err != nil {
			var blocker *JointCheckBlocker
			if !errors.As(err, &blocker) && !errors.Is(err, context.Canceled) {
				err = &JointCheckBlocker{
					Cause: err,
					NextAction: fmt.Sprintf("Inspect changes for writer %s, request %s. Refresh its evidence and rerun joint-check.",
						change.WorkerID, change.RequestID),
				}
			}
			return nil, fmt.Errorf("writer %s, request %s: %w", change.WorkerID, change.RequestID, err)
		}
		if seen[writer.WorkerID] {
			return nil, fmt.Errorf("writer %s was selected more than once", writer.WorkerID)
		}
		seen[writer.WorkerID] = true
		writers = append(writers, writer)
		reviewed = reviewed || writer.Review != nil
	}
	if !reviewed {
		writer := writers[0]
		return nil, &JointCheckBlocker{
			Cause: fmt.Errorf("no selected writer has an exact independent review of its current request; consider writer %s, request %s", writer.WorkerID, writer.RequestID),
			NextAction: jointWriterReviewAction(writer.WorkerID, writer.RequestID) +
				" If review is unavailable for that writer, choose an eligible writer from the selection or change the selection.",
		}
	}
	return writers, nil
}

func jointWriterReviewAction(workerID, requestID string) string {
	return fmt.Sprintf("Request an independent review of writer %s, current request %s, and rerun joint-check after it passes.", workerID, requestID)
}

func jointCheckWriter(ctx context.Context, change RequestChanges, base jointCheckBase) (JointCheckWriter, error) {
	if change.Acceptance.NextAction == "" {
		return JointCheckWriter{}, &JointCheckBlocker{
			Cause:      errors.New("acceptance evidence missing"),
			NextAction: "Use compatible CLI and service builds, then inspect the selected writers again.",
		}
	}
	tree, check := change.Worktree, change.Check
	if !change.Acceptance.Ready {
		if filepath.IsAbs(tree.Path) && tree.Revision.Changes != "" {
			if err := jointCheckGitFilter(ctx, tree.Path); err != nil {
				return JointCheckWriter{}, err
			}
		}
		return JointCheckWriter{}, &JointCheckBlocker{
			Cause:      errors.New(strings.Join(change.Acceptance.Blockers, "; ")),
			NextAction: fmt.Sprintf("For writer %s, request %s: %s Then rerun joint-check.", change.WorkerID, change.RequestID, change.Acceptance.NextAction),
		}
	}
	if change.WorkerID == "" || change.RequestID == "" || change.RequestStatus != completed || tree.Unavailable != "" ||
		tree.Branch == "" || tree.Branch != tree.CurrentBranch || !filepath.IsAbs(tree.Path) || tree.Revision.Changes != "" ||
		len(tree.Staged.Files)+len(tree.Unstaged.Files)+len(tree.Untracked) != 0 ||
		tree.Revision.exactMatch(change.FinishedRevision) != "verified" || change.Acceptance.CheckMatch != "verified" {
		return JointCheckWriter{}, errors.New("current writer revision or acceptance evidence is incomplete")
	}
	if tree.BaseCommit != base.head {
		return JointCheckWriter{}, &JointCheckBlocker{
			Cause:      fmt.Errorf("writer base %s differs from target %s at %s", tree.BaseCommit, base.ref, base.head),
			NextAction: "Use the intended target with writers checked against its current base, then rerun joint-check.",
		}
	}
	common, err := jointCommonDir(ctx, tree.Path)
	if err != nil {
		return JointCheckWriter{}, err
	}
	if common != base.common {
		return JointCheckWriter{}, fmt.Errorf("assigned checkout %s belongs to a different repository", tree.Path)
	}
	if err := jointCheckOperation(ctx, tree.Path); err != nil {
		return JointCheckWriter{}, err
	}
	var commands []string
	if check != nil {
		for _, result := range check.Commands {
			if result.Case == nil {
				commands = append(commands, result.Command)
			}
		}
	}
	cases := change.RequiredCases
	if len(cases) > 0 || change.Acceptance.RequiredCases == "verified" {
		if len(cases) == 0 || change.Acceptance.RequiredCases != "verified" || check.caseStatus(cases, len(commands), tree.Revision) != "verified" {
			return JointCheckWriter{}, errors.New("required cases missing, stale or unverified")
		}
	}
	if !check.completePass(commands, cases) || tree.Revision.exactMatch(check.Revision) != "verified" {
		return JointCheckWriter{}, errors.New("passing check for the exact writer revision is missing")
	}
	if _, err := normalizeCheckCommands(commands); err != nil {
		return JointCheckWriter{}, err
	}
	review := change.Review
	if change.Acceptance.ReviewRequired || review != nil {
		var reason string
		switch {
		case review == nil:
			reason = "independent review is missing"
		case review.WriterRequestID != change.RequestID || review.BaseCommit != base.head || tree.Revision.exactMatch(review.Revision) == "stale":
			reason = "independent review is stale for the current writer request or revision"
		case !change.Acceptance.ReviewVerified || tree.Revision.exactMatch(review.Revision) != "verified" ||
			review.ReviewerWorkerID == "" || review.ReviewerRequestID == "" || len(review.Reviewers) == 0:
			reason = "exact independent review identity is unverified"
		}
		if reason != "" {
			return JointCheckWriter{}, &JointCheckBlocker{
				Cause:      errors.New(reason),
				NextAction: jointWriterReviewAction(change.WorkerID, change.RequestID),
			}
		}
	}
	return JointCheckWriter{WorkerID: change.WorkerID, RequestID: change.RequestID, Branch: tree.Branch,
		Path: tree.Path, Revision: tree.Revision, Review: review, Commands: commands, RequiredCases: slices.Clone(cases)}, nil
}

func runJointCommands(ctx context.Context, input JointCheckInput, dirs sandbox.HostDirs, checkout string, combined RequestRevision, writers []JointCheckWriter) error {
	for i := range writers {
		writer := &writers[i]
		for _, step := range checkInvocations(writer.Commands, writer.RequiredCases) {
			command := step.command
			if err := ctx.Err(); err != nil {
				return err
			}
			host := dirs.Command(command, checkout)
			host.Timeout, host.OutputLimit = input.Timeout, CheckOutputLimit
			started := time.Now()
			var out sandbox.CommandRun
			var err error
			if step.required != nil {
				out, err = runIsolatedCase(ctx, host, combined, input.Run, nil)
			} else {
				out, err = input.Run(ctx, host)
			}
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return &JointCheckBlocker{
					Cause:      fmt.Errorf("writer %s, request %s, check %q: %w", writer.WorkerID, writer.RequestID, command, (redact.Filter{}).Error(err)),
					NextAction: "Resolve the reported check runner error, then rerun joint-check.",
				}
			}
			result := step.result(out, time.Since(started), redact.Filter{})
			writer.Results = append(writer.Results, result)
			if err := ctx.Err(); err != nil {
				return err
			}
			if out.Canceled || result.Failed() {
				return fmt.Errorf("writer %s, request %s, joint check %q did not pass (%s)", writer.WorkerID, writer.RequestID, command, result.Outcome())
			}
			if combined.exactMatch(checkoutRevision(ctx, checkout)) != "verified" {
				return fmt.Errorf("writer %s, request %s, joint check %q changed the tested checkout or made it unverifiable", writer.WorkerID, writer.RequestID, command)
			}
		}
	}
	return nil
}
