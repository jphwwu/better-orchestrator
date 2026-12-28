package local

import (
	"net/http"
	"strings"
	"testing"
)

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
