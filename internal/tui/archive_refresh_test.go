package tui

import (
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestArchiveDiscardsEarlierLoadAfterWorkerCloses(t *testing.T) {
	m := testModel(50, 22)
	m.openArchive()
	earlier := m.archive.load

	next, refresh := m.Update(workerClosedMessage{sessionID: m.current, workerID: "w1"})
	m = next.(model)
	if refresh == nil || m.archive.load == earlier {
		t.Fatal("closing the worker did not refresh the open archive")
	}

	previous := []local.ArchivedWorker{{SessionLabel: "old"}}
	next, _ = m.Update(archiveLoaded{view: m.archive, load: earlier, workers: previous})
	m = next.(model)
	if len(m.archive.workers) != 0 {
		t.Fatal("an earlier archive read replaced the current state")
	}
}
