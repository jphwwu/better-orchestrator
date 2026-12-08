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

type ThinkingBlock struct {
	TurnID          string    `json:"turn_id"`
	ItemID          string    `json:"item_id"`
	AfterToolGroups int       `json:"after_tool_groups"`
	Text            string    `json:"text,omitempty"`
	CutBytes        int       `json:"cut_bytes,omitempty"`
	StartedAt       time.Time `json:"started_at"`
	FinishedAt      time.Time `json:"finished_at,omitzero"`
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
		if block := r.thinking[i]; block.TurnID == update.TurnID && block.ItemID == update.ItemID {
			index = i
			break
		}
	}

	now := time.Now().UTC()
	if index == len(r.thinking) {
		var afterTools int
		index, afterTools = r.thinkingPosition(update.Before)
		r.thinking = slices.Insert(r.thinking, index, ThinkingBlock{
			TurnID: update.TurnID, ItemID: update.ItemID, AfterToolGroups: afterTools, StartedAt: now,
		})
	}

	block := &r.thinking[index]
	if update.Text != nil {
		block.Text, block.CutBytes = "", 0
		block.appendText(*update.Text)
	}
	block.appendText(update.Delta)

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
