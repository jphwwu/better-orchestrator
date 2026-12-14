package local

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

type ArchivedWorker struct {
	SessionLabel string
	Session      SessionInfo
	core.ArchivedConversation
}

// Archive includes saved conversations from both running and stopped sessions.
// It returns any readable conversations alongside errors from incomplete loads.
func Archive() ([]ArchivedWorker, error) {
	archived, err := readArchives(core.ReadArchive)

	slices.SortStableFunc(archived, func(a, b ArchivedWorker) int {
		if order := cmp.Compare(a.Worker.DisplayName(), b.Worker.DisplayName()); order != 0 {
			return order
		}
		return cmp.Compare(a.SessionLabel, b.SessionLabel)
	})

	return archived, err
}

// ArchivedWorkers is Archive without the conversations, in no order.
func ArchivedWorkers() ([]ArchivedWorker, error) {
	return readArchives(func(stateDir string) ([]core.ArchivedConversation, error) {
		workers, err := core.ReadClosedWorkers(stateDir)
		conversations := make([]core.ArchivedConversation, 0, len(workers))
		for _, worker := range workers {
			conversations = append(conversations, core.ArchivedConversation{Worker: worker})
		}
		return conversations, err
	})
}

func readArchives(read func(stateDir string) ([]core.ArchivedConversation, error)) ([]ArchivedWorker, error) {
	root, err := StateDirectory()
	if err != nil {
		return nil, err
	}
	if err := checkPrivate(root, os.ModeDir, 0700); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}

	shared := SessionInfo{ID: SharedSessionID, Label: SharedSessionID, StateDir: root, Shared: true}
	archived, sharedError := appendArchive(nil, shared, read)

	sessions, err := archivedSessions(filepath.Join(root, sessionsDirectory))
	archiveErrors := []error{sharedError, err}
	for _, session := range sessions {
		archived, err = appendArchive(archived, session, read)
		archiveErrors = append(archiveErrors, err)
	}

	return archived, errors.Join(archiveErrors...)
}

func archivedSessions(parent string) ([]SessionInfo, error) {
	if err := checkPrivate(parent, os.ModeDir, 0700); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}

	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil, err
	}

	var sessions []SessionInfo
	var sessionErrors []error
	for _, entry := range entries {
		id := entry.Name()
		if ValidateSessionID(id) != nil {
			continue
		}

		dir := filepath.Join(parent, id)
		if err := checkPrivate(dir, os.ModeDir, 0700); err != nil {
			sessionErrors = append(sessionErrors, err)
			continue
		}

		label, err := archivedSessionLabel(dir)
		if err != nil {
			sessionErrors = append(sessionErrors, fmt.Errorf("read archive label for %s: %w", id, err))
		}
		if label == "" {
			label = id
		}
		sessions = append(sessions, SessionInfo{ID: id, Label: label, StateDir: dir})
	}

	return sessions, errors.Join(sessionErrors...)
}

func archivedSessionLabel(dir string) (string, error) {
	path := filepath.Join(dir, sessionFile)
	if err := checkPrivate(path, 0, 0600); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}

	var info SessionInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return "", err
	}

	return info.Label, nil
}

func appendArchive(archive []ArchivedWorker, session SessionInfo, read func(stateDir string) ([]core.ArchivedConversation, error)) ([]ArchivedWorker, error) {
	conversations, err := read(session.StateDir)
	for _, conversation := range conversations {
		archive = append(archive, ArchivedWorker{Session: session, SessionLabel: session.Label, ArchivedConversation: conversation})
	}
	if err != nil {
		return archive, fmt.Errorf("read archive for %s: %w", session.ID, err)
	}

	return archive, nil
}
