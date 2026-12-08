package runtime

// ThinkingUpdate starts, streams or finishes a provider reasoning item.
// Text, when present, replaces the accumulated text before Delta is appended.
type ThinkingUpdate struct {
	TurnID string
	ItemID string
	Text   *string
	Delta  string
	Done   bool
}
