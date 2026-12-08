package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const (
	hookTestProcess = "BETTER_ORCHESTRATOR_HOOK_TEST_PROCESS"
	hookStart       = `{"session_id":"c861ce79-1234-4abc-8def-abcdef123456","cwd":"/path/to/repo","agent_id":"a9524757e0b061790","agent_type":"Explore","hook_event_name":"SubagentStart","prompt_id":"ignored"}`
)

func TestClaudeHookProcess(t *testing.T) {
	if os.Getenv(hookTestProcess) != "1" {
		return
	}

	os.Args = []string{"better-orchestrator", "hook", "claude"}
	main()
	os.Exit(0)
}

func TestClaudeHookCommandRecordsLifecycleAndPrivateModes(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	lastMessage := strings.Repeat("a", 2047) + "é must be truncated"
	stop := `{"session_id":"c861ce79-1234-4abc-8def-abcdef123456","cwd":"/path/to/repo","agent_id":"a9524757e0b061790","agent_type":"Explore","hook_event_name":"SubagentStop","agent_transcript_path":"/claude/subagents/agent-a952.jsonl","last_assistant_message":"` + lastMessage + `","background_tasks":[{"id":"other","description":"Wrong description"},{"id":"a9524757e0b061790","status":"running","description":"List files"}]}`
	for _, input := range []string{hookStart, stop, hookStart} {
		if diagnostic := runClaudeHook(t, root, input); diagnostic != "" {
			t.Fatalf("unexpected diagnostic: %s", diagnostic)
		}
	}

	path := filepath.Join(root, "native", "claude", "485ea6cd4fae60747adebd.jsonl")
	for _, directory := range []string{root, filepath.Dir(path), filepath.Dir(filepath.Dir(path))} {
		verifyHookMode(t, directory, os.ModeDir|0700)
	}
	verifyHookMode(t, path, 0600)

	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 || entries[0].Name() != "native" {
		t.Fatalf("hook state should contain only native logs: %v, %v", entries, err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("want three compact JSONL records, got %d", len(lines))
	}

	for index, event := range []string{"SubagentStart", "SubagentStop", "SubagentStart"} {
		var record map[string]string
		if err := json.Unmarshal([]byte(lines[index]), &record); err != nil {
			t.Fatal(err)
		}

		if record["event"] != event || record["agent_id"] != "a9524757e0b061790" ||
			record["session_id"] != "c861ce79-1234-4abc-8def-abcdef123456" ||
			record["agent_type"] != "Explore" || record["cwd"] != "/path/to/repo" {
			t.Fatalf("unexpected record: %v", record)
		}
		if _, err := time.Parse(time.RFC3339Nano, record["time"]); err != nil {
			t.Fatalf("invalid record time: %v", err)
		}
		if event == "SubagentStop" && (record["description"] != "List files" ||
			record["agent_transcript_path"] != "/claude/subagents/agent-a952.jsonl" ||
			record["last_message"] != strings.Repeat("a", 2047) || !utf8.ValidString(record["last_message"])) {
			t.Fatalf("unexpected stop details: %v", record)
		}
	}
}

func TestClaudeHookCommandIgnoresInvalidInput(t *testing.T) {
	for name, input := range map[string]string{
		"unknown event":  strings.Replace(hookStart, "SubagentStart", "SessionStart", 1),
		"invalid JSON":   hookStart[:len(hookStart)-1],
		"two objects":    hookStart + "\n" + hookStart,
		"oversized JSON": hookStart + strings.Repeat(" ", (1<<20)-len(hookStart)+1),
	} {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "state")
			runClaudeHook(t, root, input)
			if _, err := os.Stat(root); !os.IsNotExist(err) {
				t.Fatalf("ignored input created state or stat failed: %v", err)
			}
		})
	}
}

func TestClaudeHookCommandReportsWriteFailureWithoutFailing(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}

	if diagnostic := runClaudeHook(t, root, hookStart); !strings.Contains(diagnostic, "permissions 0700") {
		t.Fatalf("write failure diagnostic = %q", diagnostic)
	}
	if _, err := os.Stat(filepath.Join(root, "native")); !os.IsNotExist(err) {
		t.Fatalf("unsafe state directory was written or stat failed: %v", err)
	}
}

func runClaudeHook(t *testing.T, root, input string) string {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	command := exec.Command(executable, "-test.run=^TestClaudeHookProcess$")
	command.Env = append(os.Environ(), hookTestProcess+"=1", "BETTER_ORCHESTRATOR_STATE_DIR="+root)
	command.Stdin = strings.NewReader(input)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	stdout, err := command.Output()
	if err != nil || len(stdout) != 0 {
		t.Fatalf("hook exit = %v, stdout = %q, stderr = %q", err, stdout, stderr.String())
	}

	return stderr.String()
}

func verifyHookMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode() != mode {
		t.Fatalf("%s mode = %v, want %v", path, info.Mode(), mode)
	}
}
