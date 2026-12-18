package core

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestReadArchiveRecoversPendingOutcomesWithoutWriting(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	worker := Worker{ID: "worker_example", Role: readOnly}
	active := Request{
		Receipt: Receipt{WorkerID: worker.ID, RequestID: "request_z"}, Sender: Coordinator, Sequence: 1,
		Status: "awaiting approval", Reply: "Partial reply",
		Approvals:  []Approval{{ID: "approval_1", State: "pending"}},
		Questions:  []Question{{ID: "question_1", State: "pending"}},
		ToolGroups: []ToolGroup{{Status: "running", Output: "Partial output"}},
	}
	waiting := Request{
		Receipt: Receipt{WorkerID: worker.ID, RequestID: "request_a"}, Sender: User, Sequence: 2, Status: queued,
	}
	activePath := filepath.Join(stateDir, active.RequestID+".json")
	waitingPath := filepath.Join(stateDir, waiting.RequestID+".json")
	activeBytes := writeArchiveFixture(t, activePath, historyRecord{Worker: worker, Request: active})
	worker.Closed = true
	waitingBytes := writeArchiveFixture(t, waitingPath, historyRecord{Worker: worker, Request: waiting})

	conversation := onlyArchivedConversation(t, stateDir)
	if !slices.Equal(conversation.Worker.RequestIDs, []string{active.RequestID, waiting.RequestID}) || conversation.Worker.Status != "closed" {
		t.Fatalf("archived worker: %+v", conversation.Worker)
	}
	recovered := conversation.Requests[active.RequestID]
	if recovered.Status != interrupted || recovered.Reply != active.Reply || recovered.Error == "" {
		t.Fatalf("recovered active request: %+v", recovered)
	}
	if recovered.Approvals[0].State != "expired" || recovered.Questions[0].State != "expired" ||
		recovered.ToolGroups[0].Status != interrupted || recovered.ToolGroups[0].Output != active.ToolGroups[0].Output {
		t.Fatalf("recovered activity: %+v", recovered)
	}
	if request := conversation.Requests[waiting.RequestID]; request.Status != interrupted || request.Error == "" {
		t.Fatalf("recovered queued request: %+v", request)
	}

	for path, original := range map[string][]byte{activePath: activeBytes, waitingPath: waitingBytes} {
		saved, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(saved, original) {
			t.Fatalf("archive read changed %s: %v", path, err)
		}
	}

	active.Status, active.ToolGroups[0].Status, active.Approvals[0].State, active.Questions[0].State = canceled, canceled, canceled, "expired"
	waiting.Status = canceled
	writeArchiveFixture(t, activePath, historyRecord{Worker: worker, Request: active})
	writeArchiveFixture(t, waitingPath, historyRecord{Worker: worker, Request: waiting})

	conversation = onlyArchivedConversation(t, stateDir)
	if conversation.Requests[active.RequestID].Status != canceled || conversation.Requests[waiting.RequestID].Status != canceled {
		t.Fatalf("archive reload lost the recorded cancellations: %+v", conversation.Requests)
	}
}

func TestArchiveKeepsRecordedCloserAcrossRequestSnapshots(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	worker := Worker{ID: "worker", Role: readOnly, Closed: true, ClosedBy: User}
	first := Request{Receipt: Receipt{WorkerID: worker.ID, RequestID: "request_first"}, Status: canceled, Sender: User, Sequence: 1}
	writeArchiveFixture(t, filepath.Join(dir, first.RequestID+".json"), historyRecord{Worker: worker, Request: first})

	// An archive read can see an earlier snapshot of the latest request.
	worker.Closed, worker.ClosedBy = false, ""
	last := Request{Receipt: Receipt{WorkerID: worker.ID, RequestID: "request_last"}, Status: queued, Sender: User, Sequence: 2}
	writeArchiveFixture(t, filepath.Join(dir, last.RequestID+".json"), historyRecord{Worker: worker, Request: last})
	if got := onlyArchivedConversation(t, dir).Worker.ClosedBy; got != User {
		t.Fatalf("archived closer = %q, want user", got)
	}
}

func TestReadArchiveKeepsExistingClosedWorkersAndWorktreeRemovals(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	tree := &Worktree{Path: filepath.Join(stateDir, "checkout"), GitDir: filepath.Join(stateDir, "registration")}
	worker := Worker{ID: "worker_example", Role: writing, Worktree: tree, Closed: true}
	request := Request{
		Receipt: Receipt{WorkerID: worker.ID, RequestID: "request_legacy"}, Status: completed, Reply: "Original reply",
	}
	writeArchiveFixture(t, filepath.Join(stateDir, request.RequestID+".json"), historyRecord{Worker: worker, Request: request})

	conversation := onlyArchivedConversation(t, stateDir)
	restored := conversation.Requests[request.RequestID]
	if conversation.Worker.WorktreeRemoved || restored.Status != completed || restored.Reply != request.Reply || restored.Sequence != 1 {
		t.Fatalf("existing archive: %+v", conversation)
	}

	removalPath := filepath.Join(stateDir, worktreeRemovalFilename(worker.ID))
	if err := os.Mkdir(tree.Path, 0700); err != nil {
		t.Fatal(err)
	}
	writeArchiveFixture(t, removalPath, worktreeRemoval{Worktree: *tree, Removed: true})
	if !onlyArchivedConversation(t, stateDir).Worker.WorktreeRemoved {
		t.Fatal("archive lost recorded worktree removal")
	}

	writeArchiveFixture(t, removalPath, worktreeRemoval{Worktree: *tree})
	if onlyArchivedConversation(t, stateDir).Worker.WorktreeRemoved {
		t.Fatal("archive marked retained checkout as removed")
	}
	if err := os.Remove(tree.Path); err != nil {
		t.Fatal(err)
	}
	if !onlyArchivedConversation(t, stateDir).Worker.WorktreeRemoved {
		t.Fatal("archive lost removal that finished before its completion was recorded")
	}
}

func TestArchiveReadsLegacyReviewHistoryAsSingleReviewerPanels(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writer := Worker{ID: "writer", Role: writing, Worktree: &Worktree{Path: t.TempDir()}, Closed: true}
	original := Request{Receipt: Receipt{WorkerID: writer.ID, RequestID: "request_w"}, Status: completed}
	for _, id := range []string{"request_first", "request_next"} {
		reviewer := Worker{ID: "worker_" + id, Role: readOnly, ReviewOf: original.RequestID, Runtime: RuntimeOpenCode}
		reviewer.Model = "test/" + id
		link := Review{WriterRequestID: original.RequestID, ReviewerWorkerID: reviewer.ID, ReviewerRequestID: id, Status: "findings", Findings: []ReviewFinding{{Message: "Issue"}}}
		child := Request{Receipt: Receipt{WorkerID: reviewer.ID, RequestID: id}, Status: completed, Review: &link}
		writeArchiveFixture(t, filepath.Join(dir, id+".json"), historyRecord{Worker: reviewer, Request: child})
		if original.Review != nil {
			original.ReviewHistory = append(original.ReviewHistory, *original.Review)
		}
		original.Review = &link
	}
	writeArchiveFixture(t, filepath.Join(dir, original.RequestID+".json"), historyRecord{Worker: writer, Request: original})
	restored := onlyArchivedConversation(t, dir).Requests[original.RequestID]
	for _, review := range append(restored.ReviewHistory, *restored.Review) {
		if len(review.Reviewers) != 1 || review.Reviewers[0].Runtime != RuntimeOpenCode || review.Reviewers[0].Model != "test/"+review.ReviewerRequestID ||
			review.Reviewers[0].Focus != "general" || review.Findings[0].ReviewerRequestID != review.ReviewerRequestID {
			t.Fatalf("archived review: %+v", review)
		}
	}
}

// The TUI counts closed workers every half minute. The conversations can hold
// hundreds of megabytes, so the count must not read them.
func TestClosedWorkersAreReadWithoutTheirConversations(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for id, closed := range map[string]bool{"worker_a": true, "worker_b": false} {
		w := Worker{ID: id, Repository: "/repo/" + id, Closed: closed, RequestIDs: []string{"request_" + id}, LatestRequestID: "request_" + id}
		writeArchiveFixture(t, filepath.Join(dir, workerFilename(id)), recordWorker(w))
		// Reading this record fails.
		if err := os.WriteFile(filepath.Join(dir, "request_"+id+".json"), []byte("not read"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	workers, err := ReadClosedWorkers(dir)

	if err != nil || len(workers) != 1 || workers[0].ID != "worker_a" || workers[0].Repository != "/repo/worker_a" {
		t.Fatalf("closed workers = %+v, %v", workers, err)
	}
}

func onlyArchivedConversation(t *testing.T, stateDir string) ArchivedConversation {
	t.Helper()
	archive, err := ReadArchive(stateDir)
	if err != nil || len(archive) != 1 {
		t.Fatalf("archive = %+v, error = %v", archive, err)
	}
	if closed, err := ReadClosedWorkers(stateDir); err != nil || len(closed) != 1 || closed[0].ID != archive[0].Worker.ID {
		t.Fatalf("closed workers = %+v, error = %v, want %s", closed, err, archive[0].Worker.ID)
	}
	return archive[0]
}

func writeArchiveFixture(t *testing.T, path string, record any) []byte {
	t.Helper()
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return data
}
