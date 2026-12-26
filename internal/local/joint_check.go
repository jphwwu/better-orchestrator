package local

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/heavyslots"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// The joint check reuses the service's read-only worker and request evidence.
// A version match establishes that both sides support those semantics.
const jointCheckVersion = 2

func (c *Client) JointCheck(ctx context.Context, repository string, workerIDs []string) (core.JointCheckReport, error) {
	client, httpClient := *c, *c.http
	httpClient.Timeout = 30 * time.Second
	client.http = &httpClient
	reader := jointCheckReader{client: &client, workerIDs: workerIDs}
	var slots *heavyslots.Store
	root, err := StateDirectory()
	if err != nil {
		return core.JointCheckReport{}, err
	}
	return core.RunJointCheck(ctx, core.JointCheckInput{
		Repository: repository, Inspect: reader.inspect, StateDirectories: []string{root}, Timeout: checkTimeout(),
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
	})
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
	byID := make(map[string]core.Worker, len(list.Workers))
	for _, worker := range list.Workers {
		byID[worker.ID] = worker
	}
	changes := make([]core.RequestChanges, 0, len(r.workerIDs))
	for _, id := range r.workerIDs {
		worker, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("writer %s is absent from list; select a visible writer in this conversation", id)
		}
		if worker.Role != "writing" || worker.Closed || worker.Worktree == nil || worker.Worktree.Restored || worker.LatestRequestID == "" {
			return nil, fmt.Errorf("worker %s has no verifiable assigned writing checkout and latest request; inspect list", id)
		}
		if err := jointCheckHostScope(worker); err != nil {
			return nil, err
		}
		change, err := r.client.InspectRequestChanges(ctx, worker.LatestRequestID, false)
		if err != nil {
			return nil, fmt.Errorf("writer %s: inspect changes %s: %w", id, worker.LatestRequestID, err)
		}
		if change.WorkerID != id || change.RequestID != worker.LatestRequestID || change.Worktree.Path != worker.Worktree.Path ||
			change.Worktree.Branch != worker.Worktree.Branch || change.Worktree.BaseCommit != worker.Worktree.BaseCommit {
			return nil, fmt.Errorf("writer %s: request %s or its assigned checkout changed; inspect list and retry", id, worker.LatestRequestID)
		}
		changes = append(changes, change)
	}
	if err := r.verifyService(ctx); err != nil {
		return nil, err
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
