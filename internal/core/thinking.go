package core

import (
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

const thinkingTextLimit = 64 << 10

// ThinkingBlock is an item of the request's history between its steps: the
// provider's reasoning, or, with Message, a message the worker wrote before
// a later message or tool call. Both share one order (AfterToolGroups and
// their place in the list). Records written before messages were kept have
// reasoning blocks only.
type ThinkingBlock struct {
	TurnID          string    `json:"turn_id"`
	ItemID          string    `json:"item_id"`
	Message         bool      `json:"message,omitempty"`
	Summary         bool      `json:"summary,omitempty"`
	Withheld        bool      `json:"withheld,omitempty"`
	AfterToolGroups int       `json:"after_tool_groups"`
	Text            string    `json:"text,omitempty"`
	CutBytes        int       `json:"cut_bytes,omitempty"`
	StartedAt       time.Time `json:"started_at"`
	FinishedAt      time.Time `json:"finished_at,omitzero"`
}

// WorkerMessage is a message the worker wrote between its steps and that is
// not the reply, as request_status and wait_for_reply list it with
// include_tool_groups. AfterToolGroups is the number of steps before it.
type WorkerMessage struct {
	AfterToolGroups int    `json:"after_tool_groups"`
	Text            string `json:"text"`
	CutBytes        int    `json:"cut_bytes,omitempty"`
}

// workerMessages are the messages of the request's history, in order.
func (r Request) workerMessages() []WorkerMessage {
	var messages []WorkerMessage
	for _, block := range r.thinking {
		if block.Message && strings.TrimSpace(block.Text) != "" {
			messages = append(messages, WorkerMessage{AfterToolGroups: block.AfterToolGroups, Text: block.Text, CutBytes: block.CutBytes})
		}
	}
	return messages
}

func (s *Service) recordThinking(run *workerRun, request *requestRun, update runtime.ThinkingUpdate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run.active != request || update.ItemID == "" {
		return
	}

	r := &request.request
	index := len(r.thinking)
	for i := len(r.thinking) - 1; i >= 0; i-- {
		if block := r.thinking[i]; block.TurnID == update.TurnID && block.ItemID == update.ItemID && block.Message == update.Message {
			index = i
			break
		}
	}
	if update.Remove {
		if index < len(r.thinking) && update.Message {
			r.thinking = slices.Delete(slices.Clone(r.thinking), index, index+1)
			s.scheduleProgressSave(run, request)
		}
		return
	}

	now := time.Now().UTC()
	if index == len(r.thinking) {
		var afterTools int
		index, afterTools = r.thinkingPosition(update.Before)
		r.thinking = slices.Insert(r.thinking, index, ThinkingBlock{
			TurnID: update.TurnID, ItemID: update.ItemID, Message: update.Message, AfterToolGroups: afterTools, StartedAt: now,
		})
	}

	block := &r.thinking[index]
	if update.Text != nil {
		block.CutBytes = 0
	}
	block.Summary = block.Summary || update.Summary
	block.Withheld = block.Withheld || update.Withheld
	// A runtime can close an unfinished block while handling cancellation.
	done := update.Done && r.Status != canceling
	text := request.output.append(outputItem{turn: update.TurnID, item: update.ItemID, thinking: true, message: update.Message}, block.Text, update.Text, update.Delta, done)
	block.Text = ""
	block.appendText(text)

	if update.Done && block.FinishedAt.IsZero() {
		block.FinishedAt = now
	}
	s.scheduleProgressSave(run, request)
}

func (r Request) thinkingPosition(before *runtime.ThinkingAnchor) (index, afterTools int) {
	if before == nil {
		return len(r.thinking), len(r.ToolGroups)
	}

	if before.Tool {
		for i, tool := range r.ToolGroups {
			if tool.TurnID == before.TurnID && tool.ItemID == before.ItemID {
				index := sort.Search(len(r.thinking), func(index int) bool {
					return r.thinking[index].AfterToolGroups > i
				})
				return index, i
			}
		}
	} else {
		for i, block := range r.thinking {
			if block.TurnID == before.TurnID && block.ItemID == before.ItemID {
				return i, block.AfterToolGroups
			}
		}
	}

	return len(r.thinking), len(r.ToolGroups)
}

func (b *ThinkingBlock) appendText(delta string) {
	if delta == "" {
		return
	}

	b.Text += delta
	if cut := len(b.Text) - thinkingTextLimit; cut > 0 {
		for cut < len(b.Text) && !utf8.RuneStart(b.Text[cut]) {
			cut++
		}
		b.Text = strings.Clone(b.Text[cut:])
		b.CutBytes += cut
	}
}

func (r *Request) finishThinking(at time.Time) {
	for i := range r.thinking {
		if block := &r.thinking[i]; block.FinishedAt.IsZero() {
			block.FinishedAt = at
		}
	}
}
