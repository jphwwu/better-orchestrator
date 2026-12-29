package tui

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

var mainKeyOrder = []string{"close-worker", "worker-layout", "attention", "inbox", "fold-section", "help"}

func secondRowOf(m model) []string {
	var actions []string
	for _, b := range m.footerRows()[1] {
		actions = append(actions, b.action)
	}

	return actions
}

func TestSecondFooterRowHoldsTheMainKeysInOrder(t *testing.T) {
	for _, width := range []int{50, 80, 150} {
		m := testModel(width, 24)
		if got := strings.Join(secondRowOf(m), ","); got != strings.Join(mainKeyOrder, ",")+",toggle-compact" {
			t.Errorf("%d columns: second row actions = %s", width, got)
		}
		if rows := len(m.footerRows()); rows != 2 || m.footerHeight() != 2 {
			t.Errorf("%d columns: %d rows, height %d", width, rows, m.footerHeight())
		}

		lines := screen(m)
		if len(lines) != m.height {
			t.Errorf("%d columns: the view has %d lines, want %d", width, len(lines), m.height)
		}
		second := strings.TrimSpace(lines[m.height-1])
		last := -1
		for _, key := range []string{"F1", "F2", "F3", "Ctrl+L", "Ctrl+G", "?", "Alt+V"} {
			at := strings.Index(second, key)
			if at <= last {
				t.Errorf("%d columns: %q is out of order in %q", width, key, second)
			}
			last = at
		}
	}
}

func TestSecondFooterRowKeepsTheLayoutLabelAt50Columns(t *testing.T) {
	labels := []string{"F1 close", "F2 view", "F3 attention", "Ctrl+L Inbox", "Ctrl+G fold", "? all keys", "Alt+V compact"}
	for _, width := range []int{80, 150} {
		row := strings.TrimSpace(screen(testModel(width, 24))[23])
		for _, want := range labels {
			if !strings.Contains(row, want) {
				t.Errorf("%d columns: second row %q lacks %q", width, row, want)
			}
		}
	}

	m := testModel(50, 24)
	row := screen(m)[23]
	for _, label := range []string{"close", "view", "attention", "Inbox", "fold", "all keys"} {
		if strings.Contains(row, label) {
			t.Errorf("50 columns: second row %q still shows %q", row, label)
		}
	}
	if got, want := len(secondRowOf(m)), len(mainKeyOrder)+1; got != want {
		t.Errorf("50 columns: second row shows %d keys, want %d", got, want)
	}
	if !strings.Contains(row, "Alt+V compact") {
		t.Errorf("50 columns: second row %q lacks the compact switch", row)
	}
}

func TestSecondFooterRowNeverWraps(t *testing.T) {
	for _, width := range []int{20, 30, 40, 50, 64, 65, 80, 150} {
		m := testModel(width, 24)
		for _, b := range m.footerRows()[1] {
			if b.x+b.w > width {
				t.Errorf("%d columns: %q ends at %d", width, b.action, b.x+b.w)
			}
		}
		if lines := strings.Split(m.View(), "\n"); len(lines) != 24 {
			t.Errorf("%d columns: the view has %d lines", width, len(lines))
		}
	}
}

func TestSecondFooterRowFollowsTheNotationOfTheSystem(t *testing.T) {
	mac := platformModel(120, 24, "darwin")
	if row := screen(mac)[23]; !strings.Contains(row, "⌃L Inbox") || !strings.Contains(row, "⌃G fold") || !strings.Contains(row, "⌥V compact") {
		t.Errorf("Mac second row %q", row)
	}
	linux := platformModel(120, 24, "linux")
	if row := screen(linux)[23]; !strings.Contains(row, "Ctrl+L Inbox") || !strings.Contains(row, "Ctrl+G fold") {
		t.Errorf("Linux second row %q", row)
	}
}

func TestFirstFooterRowLeavesOutTheKeysOfTheSecondRow(t *testing.T) {
	noWorker := testModel(150, 24)
	noWorker.data.Workers = nil
	states := map[string]model{
		"working":   testModel(150, 24),
		"approval":  pendingApproval(testModel(150, 24)),
		"failed":    failedWorker(testModel(150, 24)),
		"no worker": noWorker,
	}
	for name, m := range states {
		for _, b := range m.footerRows()[0] {
			for _, action := range mainKeyOrder {
				if b.action == action {
					t.Errorf("%s: the first row repeats %q", name, action)
				}
			}
		}
	}

	// A failed worker still shows retry and restart, and closes with the F1 of the second row.
	text := footerText(failedWorker(testModel(150, 24)))
	if !strings.Contains(text, "Ctrl+R retry") || strings.Count(text, "F1") != 1 {
		t.Errorf("failed footer: %s", text)
	}
}

func TestEveryKeyOfTheSecondRowIsAButton(t *testing.T) {
	m := failedWorker(testModel(120, 24))
	x, y := footerButtonPosition(t, m, "help")
	if click(m, x, y).help == nil {
		t.Error("the help button did not open the key help")
	}

	x, y = footerButtonPosition(t, m, "inbox")
	if !click(m, x, y).inboxShown() {
		t.Error("the Inbox button did not open the Inbox")
	}

	x, y = footerButtonPosition(t, m, "close-worker")
	if click(m, x, y).closeConfirmation == nil {
		t.Error("the close button did not ask to close the worker")
	}

	for _, width := range []int{50, 80} {
		narrow := testModel(width, 24)
		x, y = footerButtonPosition(t, narrow, "help")
		if click(narrow, x, y).help == nil {
			t.Errorf("%d columns: the help button did not open the key help", width)
		}
	}
}

func TestInboxFooterHasTheSameSecondRow(t *testing.T) {
	withoutSettings(t)
	m, clock := approvalModel(120, 30, map[string][]core.Approval{"r2": {shortApproval("approval_1", 1)}})
	m = openInbox(t, m, clock)
	if got := strings.Join(secondRowOf(m), ","); got != strings.Join(mainKeyOrder, ",") {
		t.Errorf("Inbox second row actions = %s", got)
	}
	if m.footerHeight() != 2 {
		t.Errorf("Inbox footer height = %d", m.footerHeight())
	}
}

func TestDialogFootersStayOneRow(t *testing.T) {
	m := pendingApproval(testModel(80, 24))
	next, _ := m.trigger("review")
	review := next.(model)
	if review.review == nil || review.footerHeight() != 1 || len(review.footerRows()) != 1 {
		t.Errorf("review dialog footer has %d rows", len(review.footerRows()))
	}
}

func TestMessageInputStaysVisibleInSmallTerminals(t *testing.T) {
	for _, size := range [][2]int{{50, 12}, {50, 13}, {80, 24}} {
		m := testModel(size[0], size[1])
		if text := strings.Join(screen(m), "\n"); !strings.Contains(text, "Message this worker") {
			t.Errorf("%dx%d: the message input is gone:\n%s", size[0], size[1], text)
		}
	}
}

func TestAttentionButtonOfTheSecondRowWorksAt50Columns(t *testing.T) {
	m := testModel(50, 24)
	next, _ := m.trigger("attention")
	want := next.(model)
	x, y := footerButtonPosition(t, m, "attention")
	got := click(m, x, y)
	if got.current != want.current || got.selected != want.selected || got.attentionNotice != want.attentionNotice || (got.review == nil) != (want.review == nil) {
		t.Error("clicking F3 at 50 columns did not run the attention action")
	}
}

func TestInboxButtonReadsMainInTheInbox(t *testing.T) {
	withoutSettings(t)
	m, clock := approvalModel(120, 30, map[string][]core.Approval{"r2": {shortApproval("approval_1", 1)}})
	if text := footerText(m); !strings.Contains(text, "Ctrl+L Inbox") {
		t.Errorf("main footer: %s", text)
	}
	m = openInbox(t, m, clock)
	if text := footerText(m); !strings.Contains(text, "Ctrl+L main") || strings.Contains(text, "Ctrl+L Inbox") {
		t.Errorf("Inbox footer: %s", text)
	}
}
