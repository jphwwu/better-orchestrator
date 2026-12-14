package local

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// transcriptFixture writes a Claude Code transcript from raw JSON lines.
func transcriptFixture(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "conversation.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	return path
}

func titleLine(title string) string {
	data, _ := json.Marshal(map[string]string{"type": "custom-title", "customTitle": title, "sessionId": "fixture"})
	return string(data)
}

func promptLine(text string) string {
	data, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}})
	return string(data)
}

func filler(size int) string {
	data, _ := json.Marshal(map[string]string{"type": "assistant", "text": strings.Repeat("x", size)})
	return string(data)
}

// sessionWithTranscript returns the session the TUI would show for a hook log
// that points at transcript.
func sessionWithTranscript(t *testing.T, transcript string) ClaudeSubagentSession {
	t.Helper()
	now := expiryNow
	start := agentEvent(subagentStart, "agent", now.Add(-time.Minute))
	start.ConversationPath = transcript
	claudeLogFixture(t, "titled-session", now, start)

	sessions, err := ClaudeSubagentSessionsAt(now, time.Hour)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions = %+v, %v", sessions, err)
	}

	return sessions[0]
}

func TestTabTitleIsTheLastCustomTitleOfTheTranscript(t *testing.T) {
	// The newest title sits beyond the first read window from the end.
	path := transcriptFixture(t,
		titleLine("Old name"), filler(10), titleLine("App-Weiterentwicklung überdenken"), filler(600<<10),
	)

	if got := sessionWithTranscript(t, path).Title; got != "App-Weiterentwicklung überdenken" {
		t.Fatalf("title = %q", got)
	}
}

func TestTabTitleTakesTheNewestOfSeveralCustomTitles(t *testing.T) {
	path := transcriptFixture(t, titleLine("First"), filler(10), titleLine("Second"), filler(10), titleLine("Third"), filler(10))

	if got := sessionWithTranscript(t, path).Title; got != "Third" {
		t.Fatalf("title = %q", got)
	}
}

func TestTabTitleFallsBackToTheShortenedFirstPrompt(t *testing.T) {
	path := transcriptFixture(t,
		`{"type":"permission-mode","permissionMode":"default"}`,
		promptLine("<system-reminder>Codebase instructions</system-reminder>"),
		promptLine("Bitte prüfe, warum die Tabs im Orchestrator nicht mehr verschwinden und behebe es"),
		promptLine("Second prompt"),
		filler(10),
	)

	if got := sessionWithTranscript(t, path).Title; got != "Bitte prüfe, warum die Tabs im…" {
		t.Fatalf("title = %q", got)
	}
}

func TestTabTitleIsEmptyWithoutTitleOrPrompt(t *testing.T) {
	path := transcriptFixture(t, filler(10))
	if got := sessionWithTranscript(t, path).Title; got != "" {
		t.Fatalf("title = %q", got)
	}

	if got := sessionWithTranscript(t, filepath.Join(t.TempDir(), "missing.jsonl")).Title; got != "" {
		t.Fatalf("title of a missing transcript = %q", got)
	}
}

func TestTabTitleHasNoControlOrFormatCharacters(t *testing.T) {
	path := transcriptFixture(t, titleLine("Fix\x1b[31m red‮ evil\nnext​ line"))

	if got := sessionWithTranscript(t, path).Title; got != "Fix [31m red evil next line" {
		t.Fatalf("title = %q", got)
	}
}

func TestTabTitleFollowsTheTranscriptButIsCachedWhileItIsUnchanged(t *testing.T) {
	path := transcriptFixture(t, titleLine("Alpha"))
	if got := sessionWithTranscript(t, path).Title; got != "Alpha" {
		t.Fatalf("title = %q", got)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	// Same size and modification time: the cached title answers without a read.
	if err := os.WriteFile(path, []byte(titleLine("Omega")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if got := sessionWithTranscript(t, path).Title; got != "Alpha" {
		t.Fatalf("an unchanged transcript is not read again: title = %q", got)
	}

	later := info.ModTime().Add(time.Second)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if got := sessionWithTranscript(t, path).Title; got != "Omega" {
		t.Fatalf("a changed transcript is read again: title = %q", got)
	}
}

func TestHookRecordsTheConversationTranscript(t *testing.T) {
	t.Setenv(stateDirectoryEnv, filepath.Join(t.TempDir(), "state"))
	transcript := transcriptFixture(t, titleLine("Recorded"))

	input := `{"session_id":"hook-session","agent_id":"agent","hook_event_name":"SubagentStart","cwd":"/path/to/checkout","transcript_path":` +
		`"` + transcript + `","agent_transcript_path":"/elsewhere/subagents/agent-agent.jsonl"}`
	if err := RecordClaudeHook(strings.NewReader(input)); err != nil {
		t.Fatal(err)
	}

	sessions, err := ClaudeSubagentSessionsAt(time.Now(), 0)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions = %+v, %v", sessions, err)
	}
	if sessions[0].Title != "Recorded" || sessions[0].TranscriptPath != transcript {
		t.Fatalf("session = %+v", sessions[0])
	}
}

func TestTitleIsFoundFromTheSubagentTranscriptOfAnOlderLog(t *testing.T) {
	// Logs written before the hook recorded transcript_path only know the
	// subagent's transcript, which lives below the conversation's transcript.
	project := t.TempDir()
	conversation := filepath.Join(project, "c861ce79.jsonl")
	if err := os.WriteFile(conversation, []byte(titleLine("From the parent")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	now := expiryNow
	start := agentEvent(subagentStart, "agent", now.Add(-time.Minute))
	start.TranscriptPath = filepath.Join(project, "c861ce79", "subagents", "agent-agent.jsonl")
	claudeLogFixture(t, "older-log", now, start)

	sessions, err := ClaudeSubagentSessionsAt(now, time.Hour)
	if err != nil || len(sessions) != 1 || sessions[0].Title != "From the parent" {
		t.Fatalf("sessions = %+v, %v", sessions, err)
	}
}

// A running conversation grows by the second: only the added part is searched,
// so a title further back than the first search looks stays.
func TestTabTitleOfAGrowingTranscriptNeedsOnlyTheAddedPart(t *testing.T) {
	path := transcriptFixture(t, titleLine("Alpha"))
	add := func(text string) string {
		t.Helper()
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.WriteString(text); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		return sessionWithTranscript(t, path).Title
	}

	if got := sessionWithTranscript(t, path).Title; got != "Alpha" {
		t.Fatalf("title = %q", got)
	}
	for range 3 {
		if got := add(filler(titleTailLimit/2) + "\n"); got != "Alpha" {
			t.Fatalf("title after more of the conversation = %q", got)
		}
	}

	// A read can end in the middle of a line.
	line := titleLine("Omega") + "\n"
	if got := add(line[:20]); got != "Alpha" {
		t.Fatalf("title with half a line = %q", got)
	}
	if got := add(line[20:]); got != "Omega" {
		t.Fatalf("title with the whole line = %q", got)
	}

	// Another file at the same path is read from its start.
	replacement := path + ".new"
	if err := os.WriteFile(replacement, []byte(titleLine("Sigma")+"\n"+strings.Repeat(filler(titleTailLimit/4)+"\n", 7)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if got := sessionWithTranscript(t, path).Title; got == "Omega" {
		t.Fatal("the title of the replaced transcript stayed")
	}
}
