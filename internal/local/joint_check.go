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

// The joint check reuses the service's read-only worker and request evidence.
// A version match establishes that both sides support those semantics.
const jointCheckVersion = 4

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
		return core.JointCheckReport{}, err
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
		return core.JointCheckReport{}, err
	}
	if !report.MatchesJointReview(repository, changes) {
		return core.JointCheckReport{}, errors.New("incomplete joint review response. Inspect with the same --submission-id")
	}
	return report, nil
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
		return core.JointCheckReport{}, err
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
		return nil, err
	}
	changes, err := inspectJointSelection(ctx, list, r.workerIDs, "", r.client.InspectRequestChanges)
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
	return fmt.Errorf("writer %s, request %s: joint-check cannot reproduce writer-specific host access (%s); select writers whose checks need no extra host access",
		worker.ID, worker.LatestRequestID, strings.Join(grants, ", "))
}

func (r *jointCheckReader) verifyService(ctx context.Context) error {
	identity, err := r.client.ServiceIdentity(ctx)
	if errors.Is(err, ErrServiceBuildUnsupported) {
		return errors.New("shared service is too old for joint-check; use compatible CLI and service builds")
	}
	if err != nil {
		return err
	}
	if identity.JointCheckVersion != jointCheckVersion {
		return fmt.Errorf("incompatible joint-check version: CLI %d, service %d (%s); use compatible CLI and service builds",
			jointCheckVersion, identity.JointCheckVersion, identity.Build)
	}
	if identity.JointCheckInstance == "" {
		return errors.New("shared service did not identify this joint-check instance; use compatible CLI and service builds")
	}
	if r.service.JointCheckInstance != "" && identity != r.service {
		return errors.New("shared service changed during joint-check; rerun with the current service")
	}
	r.service = identity
	return nil
}
