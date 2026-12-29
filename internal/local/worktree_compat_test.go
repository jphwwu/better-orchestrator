package local

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestOwnedCloseDoesNotFallBackToTheLegacyRoute(t *testing.T) {
	client := clientForDirectory(t.TempDir(), coordinator)
	var paths []string
	client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path == "/workers/worker/close" {
			writeJSON(w, http.StatusOK, map[string]string{"worker_id": "worker"})
			return
		}
		http.NotFound(w, r)
	})}

	result, err := client.CloseOwnedWorker(t.Context(), "worker")
	if !errors.Is(err, errOlderService) || result.WorkerID != "" || len(paths) != 1 || paths[0] != "/v2/workers/worker/close" {
		t.Fatalf("owned close on older service: result %+v, error %v, routes %v", result, err, paths)
	}
}

func TestOwnedCloseDoesNotRetryWhenTheResponseIsLost(t *testing.T) {
	client, sent := lostServiceClient(t, io.EOF)
	result, err := client.CloseOwnedWorker(t.Context(), "worker")
	if err == nil || !strings.Contains(err.Error(), "check list_workers") || result.WorkerID != "" || sent.Load() != 1 {
		t.Fatalf("owned close without a reply: result %+v, error %v, requests %d", result, err, sent.Load())
	}
}

func TestWorktreeActionsNameThePrivateSessionOnAnOlderMCPService(t *testing.T) {
	client := UserClientFor(SessionInfo{ID: "private", StateDir: t.TempDir()})
	client.http.Transport = handlerTransport{http.NotFoundHandler()}
	_, closeErr := client.CloseWorkerResult(t.Context(), "worker")
	_, idleErr := client.CloseIdleWorkerResult(t.Context(), "worker")
	_, previewErr := client.PreviewCleanup(t.Context(), "worker")
	_, removeErr := client.RemoveWorktree(t.Context(), "worker", "token")
	for _, err := range []error{closeErr, idleErr, previewErr, removeErr} {
		if err == nil || !strings.Contains(err.Error(), "MCP") || strings.Contains(err.Error(), "shared service") || !strings.Contains(err.Error(), "update") {
			t.Fatalf("private session update hint = %v", err)
		}
	}
}

func TestWorktreeActionsRequireConfirmationFromTheService(t *testing.T) {
	client := clientForDirectory(t.TempDir(), user)
	calls := 0
	client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		writeJSON(w, http.StatusOK, struct{}{})
	})}
	_, closeErr := client.CloseWorkerResult(t.Context(), "worker")
	_, idleErr := client.CloseIdleWorkerResult(t.Context(), "worker")
	_, removeErr := client.RemoveWorktree(t.Context(), "worker", "token")
	if calls != 3 || closeErr == nil || idleErr == nil || removeErr == nil {
		t.Fatalf("empty response confirmed an action or triggered a retry: %d calls, %v, %v, %v", calls, closeErr, idleErr, removeErr)
	}
}
