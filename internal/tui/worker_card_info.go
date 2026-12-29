package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// The second row of a card: "⎇ worker_X3UH  +2 ~1 · Codex · sol 6.2 · Running".
const (
	branchGlyph   = "⎇ "
	countsGap     = "  "
	partSeparator = " · "

	// maxCardBranchCells caps the branch name on a card. A worker's own branch
	// is named after its ID, 33 cells that would fill the row with one name.
	maxCardBranchCells = 12
	// minCardBranchCells is the least room a branch name is shown in on a
	// card; below it the name is left out, not cut to a stub.
	minCardBranchCells = 7
	// minCutCells is the least room joinFitting cuts a part short in.
	minCutCells = 8
	// minRestCells is the least room worth starting the parts after the branch.
	minRestCells = 4
)

// cardInfo is what every worker card shows beyond the name: the state with its
// glyph and color, how long it has lasted, and for a writing worker its branch
// and the files it changed. The four grouping views draw it the same way.
type cardInfo struct {
	state                 workerState
	word                  string
	elapsed               string
	branch                string
	counts                changeCount
	warning               string
	requestNote           string
	outcome               string
	completedAfterFailure bool
	olderUnreadFailures   int
}

func (m model) cardInfo(worker core.Worker) cardInfo {
	state := m.workerState(worker)
	info := workerCardState(m.data, worker, state, m.readResults)
	if elapsed, ok := m.stateDuration(worker, state); ok {
		info.elapsed = formatElapsed(elapsed)
	}
	if hasCountableWorktree(worker) {
		info.branch = oneLine(worker.Worktree.Branch)
		info.counts = m.changeCounts[worker.ID]
	}

	return info
}

func workerCardState(data core.Snapshot, worker core.Worker, state workerState, readResults map[string]bool) cardInfo {
	info := cardInfo{state: state, word: stateWord(data, worker, state), requestNote: requestNote(data, worker)}
	latest := data.Requests[worker.LatestRequestID]
	if worker.Status == "ready" && !worker.Closed {
		info.warning = checkWarning(latest)
	}
	hasEarlierFailure := false
	for _, id := range worker.RequestIDs {
		request := data.Requests[id]
		if id == worker.LatestRequestID || request.Status != "failed" {
			continue
		}
		hasEarlierFailure = true
		if !request.ResultRead && !readResults[id] {
			info.olderUnreadFailures++
		}
	}
	if worker.Status == "ready" && !worker.Closed {
		if recordedWIP(worker, latest) {
			if info.requestNote != "" {
				info.requestNote = partSeparator + info.requestNote
			}
			info.requestNote = "WIP saved" + info.requestNote
		}
		switch state {
		case stateFailed:
			info.outcome = "failed"
		case stateReady, stateReplyUnread:
			// Keep the successful outcome visible after the earlier failure is read.
			info.completedAfterFailure = hasEarlierFailure && latest.Status == "completed"
			if info.completedAfterFailure || latest.Status == "canceled" {
				info.outcome = latest.Status
				info.word = readyStateWord(data, worker, info.outcome)
			}
		}
	}

	return info
}

// Recovery makes the worker available again. Its request status is the
// evidence of interruption, even without a reply, read marker or finish time.
func requestNote(data core.Snapshot, worker core.Worker) string {
	latest := data.Requests[worker.LatestRequestID]
	if worker.Status == "ready" {
		if latest.Status == "interrupted" {
			return "interrupted"
		}
		if (worker.LatestRequestID != "" || len(worker.RequestIDs) > 0) && !core.RequestFinished(latest.Status) {
			return "outcome unknown"
		}
	}
	for _, id := range worker.RequestIDs {
		if id != worker.LatestRequestID && data.Requests[id].Status == "interrupted" {
			return "prior interruption"
		}
	}
	return ""
}

// stateWord is the state in words. A worker that waits keeps the status word
// the service reported.
func stateWord(data core.Snapshot, worker core.Worker, state workerState) string {
	switch state {
	case stateNeedsYou:
		if worker.Status == "awaiting approval" || worker.Status == "awaiting answer" {
			return worker.Status
		}
	case stateWorking:
		if worker.Stalled != nil {
			return "stalled"
		}
		if status := oneLine(worker.Status); status != "" {
			return status
		}
	case stateUnknown:
		if status := oneLine(worker.Status); status != "" {
			return state.label() + partSeparator + status
		}
	}

	return readyStateWord(data, worker, state.label())
}

func readyStateWord(data core.Snapshot, worker core.Worker, word string) string {
	if worker.Status != "ready" || worker.Closed {
		return word
	}
	latest := data.Requests[worker.LatestRequestID]
	if word == stateReady.label() && !latest.HasResult() && (worker.LatestRequestID != "" || len(worker.RequestIDs) > 0) {
		word = "ready"
	}
	if worker.Role == writingRole && !worker.Commit.NoCommit() && core.RequestFinished(latest.Status) && !recordedWIP(worker, latest) {
		switch {
		case latest.Commits != nil && *latest.Commits == 0:
			note := "no commit"
			if latest.Status != "completed" {
				// An older overview can report zero worker commits and omit a service WIP.
				note = "no worker commit"
			}
			word = note + partSeparator + word
		case latest.Commits == nil && latest.WorktreeOutcome == "unknown":
			word = "commit unknown" + partSeparator + word
		}
	}
	if warning := checkWarning(latest); warning != "" {
		return warning + partSeparator + word
	}
	return word
}

// recordedWIP describes the request's saved outcome. The worktree may have moved on.
func recordedWIP(worker core.Worker, request core.Request) bool {
	if worker.Role != writingRole || worker.Commit.NoCommit() || request.WIPCommit == "" {
		return false
	}
	switch request.Status {
	case "failed", "canceled", "interrupted":
		return true
	default:
		return false
	}
}

// A worker can be ready after its check failed. Keep the warning first
// so it survives truncation without turning the request into a failed one.
func checkWarning(r core.Request) string {
	if r.Status != "completed" {
		return ""
	}
	return r.Check.Warning()
}

func (info cardInfo) color(s *theme) lipgloss.TerminalColor {
	if info.warning != "" {
		return s.palette.warning
	}
	return info.state.color(s)
}

// conversationStatus is the state at the head of a conversation, with the
// glyph and color of the worker's card. A status the five states do not tell
// apart, such as "interrupted" or "closed", keeps its own word, because the
// card's word would read "ready".
func (m model) conversationStatus(worker core.Worker) string {
	s := m.theme()

	info := m.cardInfo(worker)
	word := info.word
	if settled := info.state != stateNeedsYou && info.state != stateWorking && info.state != stateUnknown; settled && worker.Status != "ready" {
		if info.state == stateReady {
			return s.styledStatus(worker.Status)
		}

		word = oneLine(worker.Status)
		if worker.Closed && info.state == stateFailed {
			word = info.word + partSeparator + word
		}
	}

	if older := info.olderFailuresText(); older != "" {
		word += partSeparator + older
	}
	return info.state.styled(s) + " " + lipgloss.NewStyle().Foreground(info.color(s)).Render(word)
}

func (info cardInfo) olderFailuresText() string {
	switch info.olderUnreadFailures {
	case 0:
		return ""
	case 1:
		return "1 older failure"
	default:
		return fmt.Sprintf("%d older failures", info.olderUnreadFailures)
	}
}

func (info cardInfo) resultDetail() string {
	failures := info.olderFailuresText()
	if info.requestNote == "" || failures == "" {
		return info.requestNote + failures
	}
	return info.requestNote + partSeparator + failures
}

func (info cardInfo) compactOutcome() string {
	if info.outcome != "" && info.warning != "" {
		return info.warning + partSeparator + info.outcome
	}
	return info.outcome
}

// compactResult moves the retry's worktree note onto the detail row so the
// title has room for the name and the completed result.
func (info cardInfo) compactResult() (cardInfo, string) {
	detail := info.resultDetail()
	if info.completedAfterFailure {
		prefix := ""
		if info.warning != "" {
			prefix = info.warning + partSeparator
		}
		if note, ok := strings.CutSuffix(strings.TrimPrefix(info.word, prefix), partSeparator+"completed"); ok {
			info.word = info.compactOutcome()
			if detail == "" {
				detail = note
			} else {
				detail += "  " + note
			}
		}
	}
	return info, detail
}

// text is "awaiting approval · 2:05", or the word alone.
func (info cardInfo) text() string {
	if info.elapsed == "" {
		return info.word
	}

	return info.word + " · " + info.elapsed
}

// styledText is the state text in the state's color.
func (info cardInfo) styledText(s *theme, base lipgloss.Style) string {
	return base.Foreground(info.color(s)).Render(info.text())
}

// changesText is "+2 ~1" (untracked files, changed files), "clean", or "" while
// the files are not counted.
func (info cardInfo) changesText() string {
	switch {
	case !info.counts.known:
		return ""
	case info.counts.changed == 0 && info.counts.untracked == 0:
		return "clean"
	default:
		return fmt.Sprintf("+%d ~%d", info.counts.untracked, info.counts.changed)
	}
}

// branchRow is "⎇ worker_X3UH  +2 ~1" within width cells. The branch gives way
// before the counts: it is shortened from the front to at most
// maxCardBranchCells cells, because the end of a branch name tells branches
// apart, and left out below minCardBranchCells cells. Without a name and
// counts there is no row. base carries the row's background.
func (s *theme) branchRow(info cardInfo, width int, base lipgloss.Style) string {
	if info.branch == "" {
		return ""
	}

	counts := info.changesText()
	room := width - lipgloss.Width(branchGlyph)
	if counts != "" {
		room -= lipgloss.Width(counts + countsGap)
	}

	room = min(room, maxCardBranchCells)
	named := room >= minCardBranchCells
	if !named && counts == "" {
		return ""
	}

	row := base.Foreground(s.palette.muted).Render(branchGlyph)
	if named {
		row += base.Foreground(s.palette.text).Render(shortBranch(info.branch, room))
	}
	if counts == "" {
		return row
	}
	if named {
		row += base.Render(countsGap)
	}

	return row + s.styledChanges(info.counts, base)
}

// styledChanges is the text of changesText, colored from the counts: "clean"
// muted, the untracked files in the success color and the changed ones in the
// accent. base carries the background.
func (s *theme) styledChanges(counts changeCount, base lipgloss.Style) string {
	info := cardInfo{counts: counts}
	if counts.changed == 0 && counts.untracked == 0 {
		return base.Foreground(s.palette.muted).Render(info.changesText())
	}

	return base.Foreground(s.palette.success).Render("+"+strconv.Itoa(counts.untracked)) + base.Render(" ") +
		base.Foreground(s.palette.accent).Render("~"+strconv.Itoa(counts.changed))
}

// shortBranch drops the directory part of a branch name ("better-orchestrator/"
// in front of "worker_X3UH") and cuts what is still too long from the front,
// because the end of a branch name tells branches apart.
func shortBranch(branch string, width int) string {
	if slash := strings.LastIndex(branch, "/"); slash >= 0 && slash < len(branch)-1 {
		branch = branch[slash+1:]
	}
	if lipgloss.Width(branch) <= width {
		return branch
	}

	return ansi.TruncateLeft(branch, lipgloss.Width(branch)-max(0, width-1), "…")
}

// branchThen is the row that holds the branch and, after it, the parts that
// name the worker's kind and model and its latest activity. When the row is
// too short for everything, they give way in a fixed order: first the
// activity, then the branch name, then the parts from their end. The change
// counts stay, because they are what the row is for.
func (s *theme) branchThen(info cardInfo, width int, parts []rowPart, activity string, base, restStyle lipgloss.Style) string {
	whole := append(slices.Clone(parts), rowPart{text: activity})
	plain := restStyle.Render(joinFitting(whole, width))
	if info.branch == "" {
		return plain
	}

	// Without a name the row starts "⎇ +2 ~1"; the name gets what the parts
	// leave of the row, and is set off from the counts.
	start, gap := lipgloss.Width(branchGlyph), 0
	if counts := info.changesText(); counts != "" {
		start += lipgloss.Width(counts)
		gap = lipgloss.Width(countsGap)
	}

	room := width - start - lipgloss.Width(partSeparator)
	name := room - lipgloss.Width(joinFitting(parts, room)) - gap
	if name >= minCardBranchCells {
		start += gap + name
	}

	branch := s.branchRow(info, start, base)
	if branch == "" {
		return plain
	}

	room = width - lipgloss.Width(branch) - lipgloss.Width(partSeparator)
	rest := joinFitting(whole, room)
	if room < minRestCells || rest == "" {
		return branch
	}

	return branch + restStyle.Render(partSeparator+rest)
}

type rowPart struct {
	text           string
	withoutVersion string
}

func textParts(texts ...string) []rowPart {
	parts := make([]rowPart, len(texts))
	for i, text := range texts {
		parts[i].text = text
	}
	return parts
}

func (p rowPart) textWithin(width int) string {
	if p.withoutVersion != "" && lipgloss.Width(p.text) > width {
		return p.withoutVersion
	}
	return p.text
}

// joinFitting joins the leading parts that fit the width. The first part that
// does not fit is cut short when at least minCutCells cells are left for it,
// and left out with everything after it otherwise, so that a row does not end
// in the stub of a word. The first part always shows.
func joinFitting(parts []rowPart, width int) string {
	line := ""
	for _, part := range parts {
		if part.text == "" {
			continue
		}

		sep := partSeparator
		if line == "" {
			sep = ""
		}

		room := width - lipgloss.Width(line+sep)
		text := part.textWithin(room)
		if lipgloss.Width(text) <= room {
			line += sep + text
			continue
		}
		if room > 0 && (line == "" || room >= minCutCells) {
			line += sep + ansi.Truncate(text, room, "…")
		}

		break
	}

	return line
}
