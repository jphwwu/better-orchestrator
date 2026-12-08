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
	mux.HandleFunc("GET /workers/{id}/cleanup", func(w http.ResponseWriter, r *http.Request) {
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
	})

	mux.HandleFunc("POST /workers/{id}/cleanup/{token}", func(w http.ResponseWriter, r *http.Request) {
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
	})
}

func (c *Client) PreviewCleanup(ctx context.Context, workerID string) (core.CleanupPreview, error) {
	return call[core.CleanupPreview](ctx, c, http.MethodGet, "/workers/"+url.PathEscape(workerID)+"/cleanup", nil)
}

func (c *Client) RemoveWorktree(ctx context.Context, workerID, token string) (core.CleanupResult, error) {
	path := "/workers/" + url.PathEscape(workerID) + "/cleanup/" + url.PathEscape(token)
	return call[core.CleanupResult](ctx, c, http.MethodPost, path, nil)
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
	root, err := stateDirectory()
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
