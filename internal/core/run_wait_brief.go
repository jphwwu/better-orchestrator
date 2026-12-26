package core

import (
	"cmp"
	"fmt"
	"strings"
	"unicode/utf8"
)

// BriefLines renders one line per entry in the order the bundle presents them.
func (bundle RunBundle) BriefLines() []string {
	lines := make([]string, 0, len(bundle.Entries))
	for _, entry := range bundle.Entries {
		lines = append(lines, entry.briefLine())
	}
	return lines
}

func (entry RunEntry) briefLine() string {
	name := cmp.Or(shortRunLine(entry.WorkerName), entry.WorkerID)
	fields := []string{fmt.Sprintf("%s %s %s", name, entry.RequestID, entry.Status)}
	if steps := entry.StepSummary; steps != nil {
		fields = append(fields, fmt.Sprintf("steps: %d (%d failed, %d denied)", steps.Steps, steps.Failed, steps.Denied))
	} else {
		fields = append(fields, "steps: unavailable")
	}
	fields = append(fields, "cost: "+cmp.Or(firstRunLine(entry.Cost), "not reported"))
	if entry.Commits != nil {
		fields = append(fields, fmt.Sprintf("commits: %d", *entry.Commits))
	} else if entry.WorktreeOutcome == "unknown" {
		fields = append(fields, "commits: unknown")
	}
	if entry.Uncommitted != nil {
		fields = append(fields, fmt.Sprintf("uncommitted: %t", *entry.Uncommitted))
	} else if entry.WorktreeOutcome == "unknown" {
		fields = append(fields, "uncommitted: unknown")
	}
	if entry.WIPCommit != "" {
		fields = append(fields, "WIP commit "+shortCommit(entry.WIPCommit))
	}
	if entry.WIPMessage != "" {
		fields = append(fields, entry.WIPMessage)
	}
	if entry.UpdateOf != "" {
		fields = append(fields, entry.Kind+" of "+entry.UpdateOf)
	}
	if entry.AwaitingAnswer {
		fields = append(fields, "question pending")
	}
	if entry.Stalled != nil {
		fields = append(fields, fmt.Sprintf("stalled (%ds silent)", entry.Stalled.Seconds))
	}
	if check := entry.ProgressCheck; check != nil {
		label := "Check progress"
		if check.Resolved {
			label = "Progress check resolved"
		}
		fields = append(fields, fmt.Sprintf("%s (episode %d)", label, check.Episode))
	}
	if entry.Check != "" {
		fields = append(fields, "check: "+entry.Check)
	}
	if entry.Review != nil {
		fields = append(fields, "review: "+entry.Review.Status)
	}
	if entry.ReviewOutcome != "" && !quietReviewOutcome(entry.ReviewOutcome) {
		fields = append(fields, firstRunLine(entry.ReviewOutcome))
	}
	if entry.Incomplete {
		fields = append(fields, "incomplete")
	}
	if entry.Error != "" {
		fields = append(fields, "error: "+shortRunLine(entry.Error))
	}
	if reply := shortRunLine(entry.Reply); reply != "" {
		fields = append(fields, reply)
	}
	return strings.Join(fields, " | ")
}

func shortRunLine(text string) string {
	line := firstRunLine(text)
	const limit = 200
	if utf8.RuneCountInString(line) > limit {
		excerpt, _ := replyExcerpt(line, limit-1)
		return excerpt + "…"
	}
	return line
}

func firstRunLine(text string) string {
	if end := strings.IndexAny(text, "\r\n\u0085\u2028\u2029"); end >= 0 {
		text = text[:end]
	}
	return strings.TrimSpace(text)
}

// quietReviewOutcome reports an outcome that says no review ran or was
// asked for, which the brief line leaves out. "no review" is what older
// services sent for every request without a review.
func quietReviewOutcome(outcome string) bool {
	return outcome == "not requested" || outcome == "no review"
}
