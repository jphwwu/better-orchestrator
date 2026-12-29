package integration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestCoordinatorFollowUpRemembersOriginalConversation(t *testing.T) {
	const firstTask = "Remember orchid as the value."
	const followUp = "What value did I ask you to remember?"
	model := func(w http.ResponseWriter, r *http.Request) {
		messages, err := modelUserMessages(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		switch {
		case len(messages) >= 2 && messages[len(messages)-2] == firstTask && messages[len(messages)-1] == followUp:
			conversationReply(w, "remembered", "You asked me to remember orchid.")
		case len(messages) != 0 && messages[len(messages)-1] == firstTask:
			conversationReply(w, "initial", "I will remember orchid.")
		default:
			conversationReply(w, "missing", "I have no earlier message with that value.")
		}
	}

	h := newHarness(t, http.HandlerFunc(model))
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", firstTask)
	original := cliJSON[testRequest](h, "wait", first.RequestID)
	if original.Reply != "I will remember orchid." {
		t.Fatalf("initial request result = %+v", original)
	}

	second := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", followUp)
	if second.WorkerID != first.WorkerID || second.RequestID == "" || second.RequestID == first.RequestID {
		t.Fatalf("initial receipt = %+v, follow-up receipt = %+v", first, second)
	}

	session := connectMCP(h)
	result := mcpJSON[testRequest](h, session, "wait_for_reply", map[string]any{"request_id": second.RequestID})
	if result.testReceipt != second || result.Status != "completed" || result.Reply != "You asked me to remember orchid." {
		t.Fatalf("follow-up result = %+v", result)
	}
}

func TestWorkersShareQueuedMessagesAndKeepRepliesWithTheirRequests(t *testing.T) {
	const firstTask = "First worker original task."
	const userDraft = "Question for the first worker"
	const userTask = userDraft + " from the user."
	const coordinatorTask = "Follow-up from the coordinating agent."
	const secondTask = "Second worker original task."
	const secondFollowUp = "Question for the second worker."
	const userReply = "First worker reply to the user."
	const coordinatorReply = "First worker reply to the coordinator."
	const secondReply = "Second worker reply to the user."

	releaseFirst := make(chan struct{})
	releaseSecond := make(chan struct{})
	model := func(w http.ResponseWriter, r *http.Request) {
		messages, err := modelUserMessages(r)
		if err != nil || len(messages) == 0 {
			http.Error(w, "expected a user message", http.StatusBadRequest)
			return
		}

		switch messages[len(messages)-1] {
		case firstTask:
			select {
			case <-releaseFirst:
				conversationReply(w, "first", "First worker original reply.")
			case <-r.Context().Done():
			}
		case userTask:
			if len(messages) >= 2 && messages[len(messages)-2] == firstTask {
				conversationReply(w, "user", userReply)
				return
			}
			conversationReply(w, "wrong-order", "User message arrived out of order.")
		case coordinatorTask:
			if len(messages) >= 3 && messages[len(messages)-2] == userTask && messages[len(messages)-3] == firstTask {
				conversationReply(w, "coordinator", coordinatorReply)
				return
			}
			conversationReply(w, "wrong-order", "Coordinating agent message arrived out of order.")
		case secondTask:
			select {
			case <-releaseSecond:
				conversationReply(w, "second", "Second worker original reply.")
			case <-r.Context().Done():
			}
		case secondFollowUp:
			if len(messages) >= 2 && messages[len(messages)-2] == secondTask {
				conversationReply(w, "second-follow-up", secondReply)
				return
			}
			conversationReply(w, "wrong-worker", "Second worker message reached the wrong conversation.")
		default:
			conversationReply(w, "unexpected", "Unexpected conversation input.")
		}
	}

	h := newHarness(t, http.HandlerFunc(model))
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", firstTask)
	_ = cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", secondTask)
	useFlatWorkerList(h)
	terminal := openTerminal(h)

	terminal.expect(h.context, t, firstTask)
	terminal.typeKeys(t, userDraft)
	terminal.expect(h.context, t, userDraft)
	terminal.typeKeys(t, "\x1b[B")
	terminal.expect(h.context, t, secondTask)
	terminal.expectScreen(t, 30, 120, "the second worker still running", screenHas(secondTask, "Enter queues"))
	terminal.typeKeys(t, secondFollowUp)
	terminal.expect(h.context, t, secondFollowUp)

	beforeSelection := len(terminal.contents())
	terminal.typeKeys(t, "\x1b[A")
	terminal.expectAfter(h.context, t, beforeSelection, userDraft)
	terminal.typeKeys(t, " from the user.\r")
	terminal.expect(h.context, t, "User · queued")
	terminal.expect(h.context, t, userTask)

	session := connectMCP(h)
	receipt := mcpJSON[testReceipt](h, session, "submit_request", map[string]any{
		"worker_id": first.WorkerID,
		"task":      coordinatorTask,
	})
	queued := cliJSON[testRequest](h, "status", receipt.RequestID)
	if queued.testReceipt != receipt || receipt.WorkerID != first.WorkerID || queued.Status != "queued" ||
		queued.Sender != "coordinating agent" {
		t.Fatalf("queued request = %+v, receipt = %+v", queued, receipt)
	}
	terminal.expect(h.context, t, "Coordinating agent · queued")
	terminal.expect(h.context, t, coordinatorTask)

	beforeSelection = len(terminal.contents())
	terminal.typeKeys(t, "\x1b[B")
	terminal.expectAfter(h.context, t, beforeSelection, secondFollowUp)
	// The draft was for the queue. Finish the same request now so the
	// first Enter must warn before the draft can start a follow-up.
	close(releaseSecond)
	terminal.expectScreen(t, 30, 120, "the second worker ready for a follow-up",
		screenHas("Second worker original reply.", secondFollowUp, "Enter to send a follow-up"))
	terminal.typeKeys(t, "\r")
	terminal.expectScreen(t, 30, 120, "the changed delivery and the preserved draft",
		screenHas("Target changed", "Draft kept", secondFollowUp, "Enter to send a follow-up"))
	terminal.typeKeys(t, "\r")
	terminal.expect(h.context, t, secondReply)

	close(releaseFirst)
	result := mcpJSON[testRequest](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
	if result.testReceipt != receipt || result.Status != "completed" || result.Reply != coordinatorReply {
		t.Fatalf("coordinating agent request result = %+v", result)
	}

	conversation := openTerminal(h)
	conversation.expect(h.context, t, coordinatorReply)
	display := conversation.contents()
	last := -1
	for _, entry := range []string{firstTask, "User · completed", userTask, userReply, coordinatorTask, coordinatorReply} {
		index := strings.Index(display, entry)
		if index <= last {
			t.Fatalf("expected %q after the preceding conversation entry:\n%s", entry, display)
		}
		last = index
	}
}

func modelUserMessages(r *http.Request) ([]string, error) {
	messages, err := rawModelUserMessages(r)
	for index, message := range messages {
		messages[index] = taskWithoutRevision(message)
	}

	return messages, err
}

// taskWithoutRevision lets scripted providers match their existing task text.
func taskWithoutRevision(text string) string {
	prefix, revision, found := strings.Cut(text, "Request revision: ")
	if !found || (prefix != "" && !strings.HasSuffix(prefix, "\n")) {
		return text
	}

	_, task, found := strings.Cut(revision, "\n\n")
	if !found {
		return text
	}

	return prefix + task
}

func rawModelUserMessages(r *http.Request) ([]string, error) {
	var payload struct {
		Input []struct {
			Type    string `json:"type"`
			Role    string `json:"role"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"input"`
	}

	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		return nil, err
	}

	var messages []string
	for _, item := range payload.Input {
		if item.Type != "message" || item.Role != "user" {
			continue
		}

		var text strings.Builder
		for _, part := range item.Content {
			text.WriteString(part.Text)
		}

		messages = append(messages, text.String())
	}

	return messages, nil
}

func conversationReply(w http.ResponseWriter, id, text string) {
	message := map[string]any{
		"id": "message-" + id, "type": "message", "role": "assistant", "status": "completed",
		"content": []map[string]any{{"type": "output_text", "text": text, "annotations": []any{}}},
	}
	writeResponse(w, "response-"+id, message)
}
