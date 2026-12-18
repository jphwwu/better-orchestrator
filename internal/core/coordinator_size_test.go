package core

import (
	"encoding/json"
	"strings"
	"testing"
)

// largeReviewerStatus is a realistic large request: a reviewer brief with a
// full diff pasted into the task (the briefing measured 150 to 370 KB), a
// short reply, many tool groups with output and review rounds.
func largeReviewerStatus() RequestStatus {
	diff := strings.Repeat("+\tline of a pasted diff with some code in it();\n", 3_000)
	groups := make([]ToolGroup, 60)
	for i := range groups {
		groups[i] = ToolGroup{ItemID: "item", Kind: "exec", FullCommand: "go test ./...", Output: strings.Repeat("ok  \tpackage\n", 200), Status: "completed"}
	}
	history := make([]Review, 3)
	for i := range history {
		history[i] = Review{Status: "findings", Findings: []ReviewFinding{{Message: strings.Repeat("finding ", 100)}}}
	}
	return RequestStatus{Request: Request{
		Task:          "Review ticket 07.\n\n" + diff,
		Reply:         strings.Repeat("Reply sentence. ", 400),
		ToolGroups:    groups,
		ReviewHistory: history,
		Review:        &Review{Status: "clean"},
	}}
}

func jsonSize(v any) int {
	data, _ := json.Marshal(v)
	return len(data)
}

// The measurement of a large reply: the default reply is about 157 KB, 144 KB
// of it the pasted task; with tool groups it is about 346 KB, 187 KB of that
// tool output. Only the task is limited by default; tool groups are opt-in.
func TestTaskDominatesTheDefaultReplyOfALargeRequest(t *testing.T) {
	t.Parallel()
	status := largeReviewerStatus()
	compact := status.CoordinatorResult(false)

	t.Logf("default: total %d, task %d, reply %d, other %d", jsonSize(compact), len(compact.Task), len(compact.Reply), compact.metadataSize())
	t.Logf("tool groups: total %d, tool groups %d", jsonSize(status.CoordinatorResult(true)), jsonSize(status.CoordinatorResult(true).ToolGroups))
	if len(compact.Task) < jsonSize(compact)*8/10 {
		t.Fatalf("task is %d of %d bytes: the measurement no longer shows the task as the dominant part", len(compact.Task), jsonSize(compact))
	}
}

func TestWithTaskLimitKeepsTheFirst500CharactersOfALongTask(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", 700)
	request := CoordinatorRequest{Task: long}

	got := request.WithTaskLimit(false)
	if got.Task != strings.Repeat("é", 500) || !got.TaskTruncated {
		t.Fatalf("task is %d characters, truncated %t", len([]rune(got.Task)), got.TaskTruncated)
	}

	full := request.WithTaskLimit(true)
	if full.Task != long || full.TaskTruncated {
		t.Fatalf("full task is %d characters, truncated %t", len([]rune(full.Task)), full.TaskTruncated)
	}
}

func TestWithTaskLimitReturnsAShortTaskWholeWithoutTheFlag(t *testing.T) {
	t.Parallel()
	for _, task := range []string{"", "short", strings.Repeat("x", 500)} {
		got := CoordinatorRequest{Task: task}.WithTaskLimit(false)
		data, _ := json.Marshal(got)
		if got.Task != task || got.TaskTruncated || strings.Contains(string(data), "task_truncated") {
			t.Fatalf("task of %d characters changed: truncated %t", len(task), got.TaskTruncated)
		}
	}
}

func TestDefaultReplyOfALargeRequestIsBelow20KBOnceTheTaskIsLimited(t *testing.T) {
	t.Parallel()
	result := largeReviewerStatus().CoordinatorResult(false).WithTaskLimit(false)
	if size := jsonSize(result); size >= 20_000 {
		t.Fatalf("default reply is %d bytes", size)
	}
}
