package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func (m model) latestTestRun() *core.TestEvidence {
	ids := inspectionHistory(m.data.Workers[m.selected])
	for i := len(ids) - 1; i >= 0; i-- {
		if test := m.data.Requests[ids[i]].LatestTest(); test != nil {
			return test
		}
	}
	return nil
}

func (m *model) jumpToTestSource() {
	if m.changes == nil {
		return
	}
	run := m.latestTestRun()
	if run == nil {
		return
	}

	key := toolGroupKey{workerID: m.changes.workerID, requestID: run.RequestID, turnID: run.TurnID, itemID: run.ItemID}
	m.changes = nil
	if m.compactShown() {
		m.compact = false
	}
	m.focusedGroups[key.workerID] = key
	m.expandedGroups[key] = true
	if run.RequestID != "" {
		// The group sits in a folded summary until its request is expanded.
		m.expandedGroups[summaryKey(key.workerID, run.RequestID)] = true
		section := m.historyKey(key.workerID, run.RequestID, historyTimeline)
		if m.historySections[section] == historyFolded {
			m.historySections[section] = historyFull
		}
	}
	m.focusedResult = ""
	m.followGroup = true
}

func testRunLines(run *core.TestEvidence) []string {
	if run == nil {
		return []string{"Latest test · unavailable"}
	}

	timestamp := "Time unavailable"
	switch {
	case !run.StartedAt.IsZero():
		timestamp = "Started " + run.StartedAt.UTC().Format(time.DateTime) + " UTC"
	case !run.RequestStartedAt.IsZero():
		timestamp = "Request started " + run.RequestStartedAt.UTC().Format(time.DateTime) + " UTC"
	}

	result := run.Result
	if run.ExitCode != nil {
		result = fmt.Sprintf("%s (exit %d)", result, *run.ExitCode)
	}
	return []string{"Latest test · " + timestamp, "Command " + oneLine(run.Command),
		"Result " + result, "Test request " + clean(run.RequestID), evidenceMatchLine(run.Match, "Test")}
}

func evidenceMatchLine(match, kind string) string {
	switch match {
	case "verified":
		return kind + " applies to current checkout"
	case "stale":
		return "Checkout changed since " + strings.ToLower(kind)
	default:
		return kind + " match unverified"
	}
}
