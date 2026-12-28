package local

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"golang.org/x/sys/unix"
)

func registerCleanup(mux *http.ServeMux, service *core.Service, actor role) {
	previewCleanup := func(w http.ResponseWriter, r *http.Request) {
		if actor != user {
			writeError(w, http.StatusForbidden, errors.New("only the TUI can review worktree cleanup"))
			return
		}

		preview, err := service.PreviewCleanup(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusConflict, err)
			return
		}

		writeJSON(w, http.StatusOK, preview)
	}
	mux.HandleFunc("GET /v2/workers/{id}/cleanup", previewCleanup)
	mux.HandleFunc("GET /workers/{id}/cleanup", previewCleanup)

	removeWorktree := func(w http.ResponseWriter, r *http.Request) {
		if actor != user {
			writeError(w, http.StatusForbidden, errors.New("only the TUI can remove a reviewed worktree"))
			return
		}

		result, err := service.RemoveWorktree(r.PathValue("id"), r.PathValue("token"))
		if err != nil {
			writeError(w, http.StatusConflict, err)
			return
		}

		writeJSON(w, http.StatusOK, result)
	}
	mux.HandleFunc("POST /v2/workers/{id}/cleanup/{token}", removeWorktree)
	mux.HandleFunc("POST /workers/{id}/cleanup/{token}", removeWorktree)
}

// Older services can remove a dirty checkout even when Git reports it
// clean. Always require the route with the content check, including after
// a preview: the service can change between calls. Never retry a legacy POST.
func worktreeCall[Result any](ctx context.Context, c *Client, method, workerID, action string) (Result, error) {
	result, err := call[Result](ctx, c, method, "/v2/workers/"+url.PathEscape(workerID)+action, nil)
	if c.privateSession && errors.Is(err, errOlderService) {
		return result, errors.New("This private session runs an older build. Save local work, update Better Orchestrator and reopen the MCP session")
	}
	return result, err
}

func (c *Client) PreviewCleanup(ctx context.Context, workerID string) (core.CleanupPreview, error) {
	return worktreeCall[core.CleanupPreview](ctx, c, http.MethodGet, workerID, "/cleanup")
}

func (c *Client) RemoveWorktree(ctx context.Context, workerID, token string) (core.CleanupResult, error) {
	result, err := worktreeCall[core.CleanupResult](ctx, c, http.MethodPost, workerID, "/cleanup/"+url.PathEscape(token))
	if err == nil && result.Path == "" {
		return core.CleanupResult{}, errors.New("Worktree removal is unconfirmed. Inspect the checkout before reviewing cleanup again")
	}
	return result, err
}

type archiveCleanupClient struct {
	session SessionInfo
	live    *Client
	offline *core.ArchivedCleanup
}

func (worker ArchivedWorker) CleanupClient() *archiveCleanupClient {
	return &archiveCleanupClient{session: worker.Session}
}

func (c *archiveCleanupClient) PreviewCleanup(ctx context.Context, workerID string) (core.CleanupPreview, error) {
	dir, err := archiveSessionDirectory(c.session)
	if err != nil {
		return core.CleanupPreview{}, err
	}

	live := UserClientFor(c.session)
	preview, err := live.PreviewCleanup(ctx, workerID)
	if !errors.Is(err, errUnreachable) {
		c.live = live
		return preview, err
	}

	lock, err := lockArchivedSession(dir)
	if err != nil {
		return core.CleanupPreview{}, err
	}
	defer lock.Close()

	c.offline = core.NewArchivedCleanup(dir, workerID)
	return c.offline.Preview(ctx)
}

func (c *archiveCleanupClient) RemoveWorktree(ctx context.Context, workerID, token string) (core.CleanupResult, error) {
	dir, err := archiveSessionDirectory(c.session)
	if err != nil {
		return core.CleanupResult{}, err
	}

	if c.live != nil {
		return c.live.RemoveWorktree(ctx, workerID, token)
	}
	if c.offline == nil {
		return core.CleanupResult{}, errors.New("review cleanup before removing a worktree")
	}

	lock, err := lockArchivedSession(dir)
	if err != nil {
		return core.CleanupResult{}, err
	}
	defer lock.Close()

	return c.offline.Remove(ctx, token)
}

func archiveSessionDirectory(session SessionInfo) (string, error) {
	root, err := StateDirectory()
	if err != nil {
		return "", err
	}
	if err := checkPrivate(root, os.ModeDir, 0700); err != nil {
		return "", err
	}

	dir := root
	if !(session.Shared && session.ID == SharedSessionID) {
		if err := ValidateSessionID(session.ID); err != nil {
			return "", err
		}

		parent := filepath.Join(root, sessionsDirectory)
		if err := checkPrivate(parent, os.ModeDir, 0700); err != nil {
			return "", err
		}
		dir = filepath.Join(parent, session.ID)
	}

	if dir != session.StateDir {
		return "", errors.New("archive session state directory changed; reopen the archive")
	}
	return dir, checkPrivate(dir, os.ModeDir, 0700)
}

func lockArchivedSession(dir string) (*os.File, error) {
	lock, err := acquireServiceLock(dir, 0)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return nil, errors.New("the archive session has a running owner; review cleanup again")
	}
	if err != nil {
		return nil, fmt.Errorf("lock archive session: %w", err)
	}
	return lock, nil
}
