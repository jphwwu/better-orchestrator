package main

import "testing"

func TestStartPassesTheConversationLabel(t *testing.T) {
	starter := &profileTestStarter{}
	args := []string{"--repo", t.TempDir(), "--task", "Read", "--conversation-label", "Release audit"}

	if err := runStart(t.Context(), starter, args); err != nil || starter.start.ConversationLabel != "Release audit" {
		t.Fatalf("start conversation label = %q, %v", starter.start.ConversationLabel, err)
	}

	starter = &profileTestStarter{}
	if err := runStart(t.Context(), starter, args[:4]); err != nil || starter.start.ConversationLabel != "" {
		t.Fatalf("start without the option sent the label %q, %v", starter.start.ConversationLabel, err)
	}
}
