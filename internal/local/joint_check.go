package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/heavyslots"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// A version match covers the read-only evidence and the recovery guidance
// in reports produced by the service for combined review.
const jointCheckVersion = 5
const jointCheckCompatibleBuilds = "Use compatible CLI and shared service builds, then rerun joint-check."

func (c *Client) JointCheck(ctx context.Context, repository string, workerIDs []string, options core.JointReviewOptions) (core.JointCheckReport, error) {
	return c.jointCheck(ctx, repository, workerIDs, nil, options)
}

// GuideJointCheck pins the selection shown at the prompt. A later request
// must not inherit the decision to pay for a review of an earlier one.
func (c *Client) GuideJointCheck(ctx context.Context, plan core.GuidePlan, current []core.CoordinatorRequest, start bool, name string) (core.JointCheckReport, error) {
	if plan.Joint == nil {
		return core.JointCheckReport{}, errors.New("no joint review selected in this plan")
	}
	var workers, requests []string
	for _, name := range plan.Joint.Writers {
		for _, r := range current {
			if r.Name == name {
				workers = append(workers, r.WorkerID)
				requests = append(requests, r.RequestID)
				break
			}
		}
	}
	if len(workers) != len(plan.Joint.Writers) {
		return core.JointCheckReport{}, errors.New("joint selection changed, inspect again")
	}
	options := core.JointReviewOptions{SubmissionID: "guide-joint:" + strings.Join(requests, ":")}
	if name != "" {
		// Scope explicit names to the writers, not their current turns.
		// A repeated name with changed evidence must fail instead of paying again.
		if len(name) > 40 || strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") != "" {
			return core.JointCheckReport{}, errors.New("use a review name of up to 40 letters, digits, underscores or hyphens")
		}
		options.SubmissionID = "guide-joint-named:" + name + ":" + strings.Join(workers, ":")
	}
	if start {
		options.Reviewer = plan.Joint.Reviewer
	}
	return c.jointCheck(ctx, plan.Repository, workers, requests, options)
}

func (c *Client) jointCheck(ctx context.Context, repository string, workerIDs, requestIDs []string, options core.JointReviewOptions) (core.JointCheckReport, error) {
	client, httpClient := *c, *c.http
	httpClient.Timeout = 30 * time.Second
	client.http = &httpClient
	reader := jointCheckReader{client: &client, workerIDs: workerIDs}
	if options == (core.JointReviewOptions{}) {
		input, err := jointRunner(repository)
		if err != nil {
			return core.JointCheckReport{}, err
		}
		input.Inspect = reader.inspect
		return core.RunJointCheck(ctx, input)
	}
	changes, err := reader.inspect(ctx)
	if err != nil {
		return blockedJointInspection(repository, err)
	}
	for i, id := range requestIDs {
		if changes[i].RequestID != id {
			return core.JointCheckReport{}, errors.New("joint selection changed, inspect the latest requests")
		}
	}
	repository, err = filepath.EvalSymlinks(repository)
	if err != nil {
		return core.JointCheckReport{}, err
	}
	req := jointReviewRequest{Version: jointCheckVersion, Instance: reader.service.JointCheckInstance, Repository: repository, Options: options}
	for _, c := range changes {
		req.Selection = append(req.Selection, jointSelection{WorkerID: c.WorkerID, RequestID: c.RequestID, Revision: c.Worktree.Revision})
	}
	data, err := json.Marshal(req)
	if err != nil {
		return core.JointCheckReport{}, err
	}
	// The check commands keep their own time limits. Losing the client
	// cancels the HTTP request and the service's disposable checkout.
	httpClient.Timeout = 0
	report, err := call[core.JointCheckReport](ctx, &client, http.MethodPost, "/v4/joint-review", bytes.NewReader(data))
	if err != nil {
		return core.JointCheckReport{}, fmt.Errorf("joint review: %w. Inspect with the same --submission-id and no reviewer options before requesting another start", err)
	}
	httpClient.Timeout = 30 * time.Second
	if report.Blocker != "" {
		report.ReadyForDecision = false
		return report, errors.New(report.Blocker)
	}
	if err := reader.verifyService(ctx); err != nil {
		return blockedJointInspection(repository, err)
	}
	if !report.MatchesJointReview(repository, changes) {
		return core.JointCheckReport{}, errors.New("incomplete joint review response. Inspect with the same --submission-id")
	}
	return report, nil
}

func blockedJointInspection(repository string, err error) (core.JointCheckReport, error) {
	report := core.JointCheckReport{Repository: repository, NextAction: "Inspect the selected writers and rerun joint-check."}
	report.SetBlocker(err)
	return report, err
}

func jointRunner(repository string) (core.JointCheckInput, error) {
	var slots *heavyslots.Store
	root, err := StateDirectory()
	if err != nil {
		return core.JointCheckInput{}, err
	}
	return core.JointCheckInput{
		Repository: repository, StateDirectories: []string{root}, Timeout: checkTimeout(),
		Run: func(ctx context.Context, command sandbox.HostCommand) (sandbox.CommandRun, error) {
			if slots == nil {
				store, err := heavyslots.Open(filepath.Join(root, "heavy-slots"), heavyCommandLimit)
				if err != nil {
					return sandbox.CommandRun{}, err
				}
				slots = store
			}
			slot, err := slots.Acquire(ctx, nil)
			if err != nil {
				return sandbox.CommandRun{}, err
			}
			defer slot.Release()
			return sandbox.RunCommand(ctx, command)
		},
	}, nil
}

type jointSelection struct {
	WorkerID  string               `json:"worker_id"`
	RequestID string               `json:"request_id"`
	Revision  core.RequestRevision `json:"revision"`
}

type jointReviewRequest struct {
	Version    int                     `json:"version"`
	Instance   string                  `json:"instance"`
	Options    core.JointReviewOptions `json:"options"`
	Repository string                  `json:"repository"`
	Selection  []jointSelection        `json:"selection"`
}

func registerJointReview(mux *http.ServeMux, service *core.Service, identity ServiceIdentity) {
	mux.HandleFunc("POST /v4/joint-review", func(w http.ResponseWriter, r *http.Request) {
		var req jointReviewRequest
		if decoder, err := decodeRequestBody(w, r, &req, true); err != nil || decoder.Decode(new(any)) != io.EOF {
			writeError(w, http.StatusBadRequest, errors.New("invalid joint review request"))
			return
		}
		if req.Version != identity.JointCheckVersion || req.Instance != identity.JointCheckInstance {
			writeError(w, http.StatusConflict, errors.New("incompatible joint-check version or service instance"))
			return
		}
		report, err := req.run(r.Context(), service, requestWorkerOwner(r).OwnerID)
		if err != nil && report.Blocker == "" {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, report)
	})
}

// No patch, tree, command, approval or review evidence crosses the socket
// as input. Resolve the checkout from the owner's actual workers.
func (req jointReviewRequest) run(ctx context.Context, s *core.Service, owner string) (core.JointCheckReport, error) {
	if owner == "" || !filepath.IsAbs(req.Repository) || len(req.Selection) < 2 || strings.TrimSpace(req.Options.SubmissionID) == "" {
		return core.JointCheckReport{}, errors.New("select at least two owned writers and specify a submission ID")
	}
	var ids []string
	for _, pin := range req.Selection {
		ids = append(ids, pin.WorkerID)
	}
	inspect := func(ctx context.Context) ([]core.RequestChanges, error) {
		list := s.ListWorkers(owner, false)
		changes, err := inspectJointSelection(ctx, list, ids, req.Repository, s.InspectRequestChanges)
		if err != nil {
			return nil, err
		}
		for i, c := range changes {
			pin := req.Selection[i]
			if c.RequestID != pin.RequestID || c.Worktree.Revision != pin.Revision {
				return nil, fmt.Errorf("writer %s changed after selection. Inspect the latest request", pin.WorkerID)
			}
		}
		return changes, nil
	}
	if _, err := inspect(ctx); err != nil {
		return blockedJointInspection(req.Repository, err)
	}
	input, err := jointRunner(req.Repository)
	if err != nil {
		return core.JointCheckReport{}, err
	}
	input.Inspect = inspect
	return s.CheckJointReview(ctx, input, owner, req.Options)
}

type jointCheckReader struct {
	client    *Client
	workerIDs []string
	service   ServiceIdentity
}

func (r *jointCheckReader) inspect(ctx context.Context) ([]core.RequestChanges, error) {
	if err := r.verifyService(ctx); err != nil {
		return nil, err
	}
	list, err := r.client.List(ctx, false)
	if err != nil {
		return nil, jointServiceReadError(ctx, err, "Inspect the reported service error before retrying joint-check.")
	}
	changes, err := inspectJointSelection(ctx, list, r.workerIDs, "", func(ctx context.Context, id string, patch bool) (core.RequestChanges, error) {
		change, err := r.client.InspectRequestChanges(ctx, id, patch)
		return change, jointServiceReadError(ctx, err, "")
	})
	if err != nil {
		return nil, err
	}
	if err := r.verifyService(ctx); err != nil {
		return nil, err
	}
	return changes, nil
}

func inspectJointSelection(ctx context.Context, list core.WorkerList, ids []string, repository string, inspect func(context.Context, string, bool) (core.RequestChanges, error)) ([]core.RequestChanges, error) {
	byID := make(map[string]core.Worker, len(list.Workers))
	for _, worker := range list.Workers {
		byID[worker.ID] = worker
	}
	changes := make([]core.RequestChanges, 0, len(ids))
	for _, id := range ids {
		worker, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("writer %s is absent from list; select a visible writer in this conversation", id)
		}
		if worker.Role != "writing" || worker.Closed || worker.Worktree == nil || worker.Worktree.Restored || worker.LatestRequestID == "" {
			return nil, fmt.Errorf("worker %s has no verifiable assigned writing checkout and latest request; inspect list", id)
		}
		if repository != "" && (worker.Repository != repository || worker.ProjectOnly) {
			return nil, fmt.Errorf("writer %s: joint review requires the assigned source checkout and permission for independent review", id)
		}
		if err := jointCheckHostScope(worker); err != nil {
			return nil, err
		}
		change, err := inspect(ctx, worker.LatestRequestID, false)
		if err != nil {
			return nil, fmt.Errorf("writer %s: inspect changes %s: %w", id, worker.LatestRequestID, err)
		}
		if change.WorkerID != id || change.RequestID != worker.LatestRequestID || change.Worktree.Path != worker.Worktree.Path ||
			change.Worktree.Branch != worker.Worktree.Branch || change.Worktree.BaseCommit != worker.Worktree.BaseCommit {
			return nil, fmt.Errorf("writer %s: request %s or its assigned checkout changed; inspect list and retry", id, worker.LatestRequestID)
		}
		changes = append(changes, change)
	}
	return changes, nil
}

func jointCheckHostScope(worker core.Worker) error {
	var grants []string
	if worker.EnvFile != "" {
		grants = append(grants, "--env-file")
	}
	if len(worker.AllowLocalhost) != 0 {
		grants = append(grants, "--allow-localhost")
	}
	if len(worker.ReadPaths) != 0 || worker.DiffBase != nil {
		grants = append(grants, "--read-path")
	}
	if len(grants) == 0 {
		return nil
	}
	// Any command can execute code contributed by both writers.
	return &core.JointCheckBlocker{
		Cause: fmt.Errorf("writer %s, request %s: joint-check cannot reproduce writer-specific host access (%s)",
			worker.ID, worker.LatestRequestID, strings.Join(grants, ", ")),
		NextAction: "Select writers whose checks need no extra host access, then rerun joint-check.",
	}
}

func (r *jointCheckReader) verifyService(ctx context.Context) error {
	identity, err := r.client.ServiceIdentity(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, ErrServiceBuildUnsupported) {
		return &core.JointCheckBlocker{Cause: errors.New("shared service is too old for joint-check"), NextAction: jointCheckCompatibleBuilds}
	}
	if err != nil {
		return jointServiceReadError(ctx, err, "Check the shared service identity response, then rerun joint-check.")
	}
	if identity.JointCheckVersion != jointCheckVersion {
		return &core.JointCheckBlocker{
			Cause: fmt.Errorf("incompatible joint-check version: CLI %d, service %d (%s)",
				jointCheckVersion, identity.JointCheckVersion, identity.Build),
			NextAction: jointCheckCompatibleBuilds,
		}
	}
	if identity.JointCheckInstance == "" {
		return &core.JointCheckBlocker{Cause: errors.New("shared service did not identify this joint-check instance"), NextAction: jointCheckCompatibleBuilds}
	}
	if r.service.JointCheckInstance != "" && identity != r.service {
		return &core.JointCheckBlocker{
			Cause:      errors.New("shared service changed during joint-check"),
			NextAction: "Rerun joint-check with the current shared service.",
		}
	}
	r.service = identity
	return nil
}

func jointServiceReadError(ctx context.Context, err error, fallback string) error {
	if err == nil {
		return nil
	}
	var transport *transportError
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, errOlderService):
		return &core.JointCheckBlocker{Cause: err, NextAction: jointCheckCompatibleBuilds}
	case errors.Is(err, errUnreachable):
		return &core.JointCheckBlocker{Cause: err, NextAction: "Make the shared service reachable, then rerun joint-check."}
	case errors.As(err, &transport):
		return &core.JointCheckBlocker{Cause: err, NextAction: "Check the shared service socket and retry the inspection."}
	case fallback != "":
		return &core.JointCheckBlocker{Cause: err, NextAction: fallback}
	default:
		return err
	}
}
