package claudecode

import (
	"strconv"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

type thinkingStream struct {
	turnID  string
	observe func(runtime.ThinkingUpdate)
	count   int

	messageID string
	streamed  map[thinkingReplay][]streamedThinkingBlock
	active    map[int]string
}

type thinkingReplay struct {
	messageID string
	blockType string
}

type streamedThinkingBlock struct {
	itemID string
	index  int
}

func (block contentBlock) isThinking() bool {
	return block.Type == "thinking" || block.Type == "redacted_thinking"
}

func (block contentBlock) thinkingText() string {
	if block.Type == "redacted_thinking" {
		return ""
	}
	return block.Thinking
}

func (s *thinkingStream) startMessage(id string) {
	s.finishMessage()
	s.messageID = id
}

func (s *thinkingStream) finishMessage() {
	for index := range s.active {
		s.finishBlock(index)
	}
}

func (s *thinkingStream) startBlock(index int, block contentBlock) {
	if s.observe == nil {
		return
	}
	if s.active == nil {
		s.active = make(map[int]string)
		s.streamed = make(map[thinkingReplay][]streamedThinkingBlock)
	}

	itemID := s.nextItemID()
	redacted := block.Type == "redacted_thinking"
	if !redacted {
		s.active[index] = itemID
	}

	replay := thinkingReplay{s.messageID, block.Type}
	s.streamed[replay] = append(s.streamed[replay], streamedThinkingBlock{itemID: itemID, index: index})
	s.observe(runtime.ThinkingUpdate{TurnID: s.turnID, ItemID: itemID, Delta: block.thinkingText(), Done: redacted})
}

func (s *thinkingStream) appendBlock(index int, text string) {
	if itemID := s.active[index]; itemID != "" {
		s.observe(runtime.ThinkingUpdate{TurnID: s.turnID, ItemID: itemID, Delta: text})
	}
}

func (s *thinkingStream) finishBlock(index int) {
	if itemID := s.active[index]; itemID != "" {
		s.observe(runtime.ThinkingUpdate{TurnID: s.turnID, ItemID: itemID, Done: true})
		delete(s.active, index)
	}
}

func (s *thinkingStream) completeBlock(messageID string, block contentBlock) {
	if s.observe == nil {
		return
	}

	// With partial messages enabled, Claude may also emit an assistant
	// message containing the thinking blocks that already streamed. Match
	// each block by type because an assistant message can also carry a
	// redacted block that was absent from the partial stream.
	replay := thinkingReplay{messageID, block.Type}
	text := block.thinkingText()
	pending := s.streamed[replay]
	if len(pending) == 0 {
		s.observe(runtime.ThinkingUpdate{TurnID: s.turnID, ItemID: s.nextItemID(), Delta: text, Done: true})
		return
	}

	streamed := pending[0]
	if len(pending) == 1 {
		delete(s.streamed, replay)
	} else {
		s.streamed[replay] = pending[1:]
	}
	if text == "" {
		return
	}

	if s.active[streamed.index] == streamed.itemID {
		delete(s.active, streamed.index)
	}
	s.observe(runtime.ThinkingUpdate{TurnID: s.turnID, ItemID: streamed.itemID, Text: &text, Done: true})
}

func (s *thinkingStream) nextItemID() string {
	s.count++
	return strconv.Itoa(s.count)
}
