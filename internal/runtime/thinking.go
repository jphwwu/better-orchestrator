package runtime

// ThinkingUpdate starts, streams or finishes a provider reasoning item, or
// records one of the worker's messages in the same history. Text, when
// present, replaces the accumulated text before Delta is appended.
type ThinkingUpdate struct {
	TurnID string
	ItemID string
	Text   *string
	Delta  string
	Done   bool

	// Summary identifies text the provider explicitly supplied as a summary.
	Summary bool
	// Withheld identifies a redacted item reported without text.
	Withheld bool

	// Message marks the item as a message of the worker, not reasoning: one
	// the worker wrote before a later message or tool call, and which is not
	// the request's reply. A runtime sends it complete (Text and Done) once
	// the next message, reasoning or tool call starts, never as it streams.
	Message bool
	// Remove drops the Message item the update names: it turned out to be
	// the request's reply, which is not repeated in the history.
	Remove bool

	// Before places a new block that arrived after a later history item.
	Before *ThinkingAnchor
}

type ThinkingAnchor struct {
	TurnID string
	ItemID string
	Tool   bool
}
