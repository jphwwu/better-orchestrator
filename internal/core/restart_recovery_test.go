package core

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Record the two sides at the crash boundary: the old turn has ended and
// activateStart has committed the successor, but finishRestartLocked has
// not yet checkpointed the link or closed the old worker.
type restartGap struct {
	*Service
	old, next               Worker
	canceledTurn, successor Request
}

func activatedRestart(t *testing.T, role string) *restartGap {
	t.Helper()
	s := newService(t.Context(), t.TempDir(), "", "")
	old := Worker{ID: "worker_old", Role: role, Repository: initStartupTestRepository(t),
		WorkerOwner: WorkerOwner{OwnerID: restartOwner}, RequestIDs: []string{"request_old"}, LatestRequestID: "request_old"}
	next := old
	next.ID = "worker_next"
	next.LatestRequestID = "request_next"
	next.RequestIDs = []string{next.LatestRequestID}
	if role == writing {
		tree, err := s.createWorktree(t.Context(), old.Repository, old.ID, worktreeBase{})
		if err != nil {
			t.Fatal(err)
		}
		old.Worktree = tree
		next.Worktree = tree
		next.AdoptedFrom = old.ID
		if err := adoptWorktree(*tree, next.ID); err != nil {
			t.Fatal(err)
		}
	}
	prior := Request{Receipt: Receipt{WorkerID: old.ID, RequestID: old.LatestRequestID}, Sender: Coordinator, Sequence: 1, Status: canceled,
		StartedAt: time.Now(), FinishedAt: time.Now(), CanceledBy: &CancelSource{Source: CancelFromCoordinator, Action: restartAction}, Reply: "Partial."}
	if err := s.writeRecord(old, prior); err != nil {
		t.Fatal(err)
	}
	first := &requestRun{request: Request{Receipt: Receipt{WorkerID: next.ID, RequestID: next.LatestRequestID}, Sender: Coordinator, Sequence: 1,
		Status: queued, RestartOf: prior.RequestID}}
	run := &workerRun{worker: next}
	if err := s.startRequest(run, next, first); err != nil {
		t.Fatal(err)
	}
	return &restartGap{s, old, run.worker, prior, first.request}
}

func TestRecoverActivatedRestartBeforePublishingCanceledResult(t *testing.T) {
	t.Parallel()
	for _, role := range []string{readOnly, writing} {
		t.Run(role, func(t *testing.T) {
			f := activatedRestart(t, role)
			oldID := f.canceledTurn.RequestID
			original := func() []byte {
				data, err := os.ReadFile(filepath.Join(f.stateDir, oldID+".json"))
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			before := original()
			if issues, err := CheckHistory(f.stateDir); err != nil || len(issues) > 0 || !bytes.Equal(before, original()) {
				t.Fatalf("history check changed records: %v, %v", issues, err)
			}
			var closedAt time.Time
			for range 2 {
				s := newService(t.Context(), f.stateDir, "", "")
				if err := s.restore(); err != nil {
					t.Fatal(err)
				}
				s.restoreBundles()
				if issues := s.HistoryProblems(); len(issues) > 0 {
					t.Fatal(issues)
				}
				old := s.requests[oldID].request
				w := s.requestWorkerLocked(old)
				if old.RestartedAs == nil || old.RestartedAs.WorkerID != f.next.ID || old.RestartedAs.RequestID != f.successor.RequestID || !w.Closed || w.ClosedBy != Coordinator || w.ClosedAt.IsZero() || old.delivered {
					t.Fatalf("after crash: link %+v, closed %v, delivered %v", old.RestartedAs, w.Closed, old.delivered)
				}
				if !closedAt.IsZero() && !closedAt.Equal(w.ClosedAt) {
					t.Fatal("second startup closed the same worker again")
				}
				closedAt = w.ClosedAt
				if role == writing {
					if w.Worktree != nil || w.WorktreeHandedTo != f.next.ID {
						t.Fatalf("predecessor still holds checkout: %+v", w.Worktree)
					}
					if err := verifyWorktree(t.Context(), f.next.Worktree, f.next.ID); err != nil {
						t.Fatal(err)
					}
				}
				if s.requests[f.successor.RequestID].request.Status != interrupted || len(s.requests) != 2 {
					t.Fatal("successor was lost or rerun")
				}
				if _, err := s.RestartOwnedRequest(t.Context(), RestartInput{RequestID: oldID, Model: "provider/other"}, f.old.WorkerOwner); !errors.Is(err, ErrRestartRefused) {
					t.Fatalf("second restart: %v", err)
				}
				if _, err := s.Submit(SubmitInput{WorkerID: w.ID, Task: "More."}, Coordinator); !errors.Is(err, errWorkerClosed) {
					t.Fatalf("old worker accepted follow-up: %v", err)
				}
				got, err := s.WaitRequests(t.Context(), []string{oldID}, restartOwner, false, WaitOptions{})
				if err != nil || got.AckID == "" || got.RestartedAs == nil || got.Reply != "Partial." {
					t.Fatalf("wait after crash: %+v, %v", got, err)
				}
			}
		})
	}
}

func TestRecoverRestartWithOnlyOnePredecessorCheckpoint(t *testing.T) {
	t.Parallel()
	for _, side := range []string{"link", "closure"} {
		t.Run(side, func(t *testing.T) {
			f := activatedRestart(t, writing)
			f.old.Worktree = nil
			f.old.WorktreeHandedTo = f.next.ID
			if side == "link" {
				f.canceledTurn.RestartedAs = &RestartLink{WorkerID: f.next.ID, RequestID: f.successor.RequestID}
			} else {
				f.old.Closed = true
				f.old.ClosedAt = time.Now()
				f.old.ClosedBy = Coordinator
				f.old.CloseReason = "restarted as " + f.next.ID + "/" + f.successor.RequestID
			}
			if err := f.writeRecord(f.old, f.canceledTurn); err != nil {
				t.Fatal(err)
			}
			s := restartService(t, f.stateDir)
			got, err := s.Status(f.canceledTurn.RequestID)
			if err != nil || !got.WorkerClosed || got.RestartedAs == nil || got.RestartedAs.RequestID != f.successor.RequestID || len(s.HistoryProblems()) != 0 {
				t.Fatalf("after %s: closed %v, link %+v, %v", side, got.WorkerClosed, got.RestartedAs, err)
			}
		})
	}
}

func TestRecoverRestartRequiresUnambiguousActivation(t *testing.T) {
	t.Parallel()
	for _, test := range []string{"wrong_cancel", "unstarted", "not_first", "two_successors", "wrong_source", "different_checkout", "wrong_owner"} {
		t.Run(test, func(t *testing.T) {
			f := activatedRestart(t, writing)
			owner := f.next.ID
			switch test {
			case "wrong_cancel":
				f.canceledTurn.CanceledBy.Action = cancelAction
			case "unstarted":
				f.successor.StartedAt = time.Time{}
			case "not_first":
				first := f.successor
				first.RequestID = "request_first"
				first.RestartOf = ""
				first.Status = completed
				f.next.RequestIDs = []string{first.RequestID, f.successor.RequestID}
				f.successor.Sequence = 2
				if err := f.writeRecord(f.next, first); err != nil {
					t.Fatal(err)
				}
			case "two_successors":
				second, turn := f.next, f.successor
				second.ID, turn.WorkerID = "worker_second", "worker_second"
				turn.RequestID = "request_second"
				second.RequestIDs = []string{turn.RequestID}
				second.LatestRequestID = turn.RequestID
				if err := f.writeRecord(second, turn); err != nil {
					t.Fatal(err)
				}
			case "wrong_source":
				f.next.AdoptedFrom = "another"
			case "different_checkout":
				other := *f.old.Worktree
				other.Path += ".different"
				f.old.Worktree = &other
			case "wrong_owner":
				owner = "other"
				if err := adoptWorktree(*f.next.Worktree, owner); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.writeRecord(f.old, f.canceledTurn); err != nil {
				t.Fatal(err)
			}
			if err := f.writeRecord(f.next, f.successor); err != nil {
				t.Fatal(err)
			}
			if issues, err := CheckHistory(f.stateDir); err != nil || len(issues) == 0 {
				t.Fatalf("history check missed %s: %v, %v", test, issues, err)
			}
			s := newService(t.Context(), f.stateDir, "", "")
			if err := s.restore(); err != nil {
				t.Fatal(err)
			}
			if !s.setAside[f.old.ID] || len(s.HistoryProblems()) == 0 || s.requests[f.canceledTurn.RequestID].request.RestartedAs != nil {
				t.Fatal("unproved handover accepted without a diagnostic")
			}
			if err := verifyWorktree(t.Context(), f.next.Worktree, owner); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRecoverFailedRestartDoesNotLinkOrClosePredecessor(t *testing.T) {
	t.Parallel()
	f := activatedRestart(t, readOnly)
	f.next.StartupFailed = true
	f.successor.StartedAt = time.Time{}
	f.successor.Status = failed
	if err := f.writeRecord(f.next, f.successor); err != nil {
		t.Fatal(err)
	}
	s := restartService(t, f.stateDir)
	got, err := s.Status(f.canceledTurn.RequestID)
	if err != nil || got.WorkerClosed || got.RestartedAs != nil || len(s.HistoryProblems()) != 0 {
		t.Fatalf("after failed start: closed %v, link %+v, %v", got.WorkerClosed, got.RestartedAs, err)
	}
}

func TestRecoverCompletedRestartDoesNotRecheckFormerCheckout(t *testing.T) {
	t.Parallel()
	f := activatedRestart(t, writing)
	link := RestartLink{WorkerID: f.next.ID, RequestID: f.successor.RequestID}
	f.canceledTurn.RestartedAs = &link
	f.old.Closed = true
	f.old.CloseReason = link.closeReason()
	f.old.Worktree = nil
	f.old.WorktreeHandedTo = f.next.ID
	if err := f.writeRecord(f.old, f.canceledTurn); err != nil {
		t.Fatal(err)
	}
	// The second restart already moved the checkout further along the chain.
	if err := adoptWorktree(*f.next.Worktree, "worker_third"); err != nil {
		t.Fatal(err)
	}
	if issues, err := CheckHistory(f.stateDir); err != nil || len(issues) != 0 {
		t.Fatalf("history check revalidated completed restart: %v, %v", issues, err)
	}
	s := restartService(t, f.stateDir)
	if issues := s.HistoryProblems(); len(issues) != 0 {
		t.Fatal(issues)
	}
	if err := verifyWorktree(t.Context(), f.next.Worktree, "worker_third"); err != nil {
		t.Fatal(err)
	}
}

func TestRestartCheckpointFailureKeepsOldWorkerClosedUntilRecovery(t *testing.T) {
	t.Parallel()
	f := activatedRestart(t, writing)
	request := &requestRun{request: f.canceledTurn, restart: &requestRestart{pending: true}}
	old := &workerRun{worker: f.old, restarting: request, wake: make(chan struct{}, 1)}
	f.workers = []*workerRun{old}
	f.requests[request.request.RequestID] = request
	dir := f.stateDir
	// Neither the linked request nor the closure can be saved here.
	f.stateDir = filepath.Join(dir, "missing")
	message := f.finishRestartLocked(old, request, f.successor.Receipt, restarter{actor: Coordinator})
	if !strings.Contains(message, "record the restart") || !strings.Contains(message, "close the old worker") ||
		!old.worker.Closed || old.worker.Worktree != nil || old.worker.WorktreeHandedTo != f.next.ID {
		t.Fatalf("unsafe state after failed checkpoint: %s", message)
	}
	s := restartService(t, dir)
	got, err := s.Status(f.canceledTurn.RequestID)
	if err != nil || !got.WorkerClosed || got.RestartedAs == nil || got.RestartedAs.RequestID != f.successor.RequestID {
		t.Fatalf("checkpoint recovery: closed %v, link %+v, %v", got.WorkerClosed, got.RestartedAs, err)
	}
}
