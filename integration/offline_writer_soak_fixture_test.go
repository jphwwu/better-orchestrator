package integration

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const soakCommitTask = "Append and commit the offline checkpoint after asking a question: "

var soakCommitToken = regexp.MustCompile(`\boffline-soak-writer-[0-9]+-cycle-[0-9]+\b`)

// The fake edits the file itself and asks the service's Git broker to commit
// it. The resulting commit is real, while the tool selection is scripted.
func commitFromSoakAppServer(dec *json.Decoder, enc *json.Encoder, turn, token string) error {
	if soakCommitToken.FindString(token) != token {
		return fmt.Errorf("invalid offline checkpoint token %q", token)
	}
	file, err := os.OpenFile("shared.txt", os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	_, err = fmt.Fprint(file, " "+token)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}

	return commitFixtureFiles(dec, enc, turn, "shared.txt", token)
}

func commitFixtureFiles(dec *json.Decoder, enc *json.Encoder, turn, files, message string) error {
	type packet = map[string]any
	for i, command := range []string{"git add " + files, "git commit -m " + message} {
		if err := enc.Encode(packet{"id": 920 + i, "method": "item/tool/call", "params": packet{
			"threadId": "thread", "turnId": turn, "callId": fmt.Sprintf("soak-%d", i),
			"tool": "worktree_git", "arguments": packet{"command": command},
		}}); err != nil {
			return err
		}
		var reply struct {
			Result struct {
				Success      bool
				ContentItems []struct{ Text string }
			}
		}
		if err := dec.Decode(&reply); err != nil {
			return err
		}
		if !reply.Result.Success {
			return fmt.Errorf("checkpoint Git tool failed: %s: %v", command, reply.Result.ContentItems)
		}
	}
	return nil
}

// The separate reviewer reads the service's captured patch. Its verdict is
// a deterministic fixture response and provides no model review evidence.
func soakReviewVerdict(task string) string {
	token := soakCommitToken.FindString(task)
	if token == "" {
		return `{"verdict":"clean"}` // Default for other session fixtures.
	}
	patch, err := os.ReadFile("committed.patch")
	if err != nil || !slices.Contains(strings.Split(string(patch), "\n"), "+main "+token) {
		return `{"verdict":"findings","findings":[{"file":"shared.txt","line":1,"message":"The captured patch lacks the expected checkpoint."}]}`
	}
	return `{"verdict":"clean"}`
}

func TestOfflineSoakReviewerChecksCapturedPatch(t *testing.T) {
	t.Chdir(t.TempDir())
	const token = "offline-soak-writer-0-cycle-1"
	for _, sample := range []struct {
		patch, want string
	}{
		{"-main\n+main\n", "findings"},
		{"-main\n+main " + token + "-unexpected\n", "findings"},
		{"-main\n+main " + token + "\n", "clean"},
	} {
		if err := os.WriteFile("committed.patch", []byte(sample.patch), 0o600); err != nil {
			t.Fatal(err)
		}
		var got struct{ Verdict string }
		if err := json.Unmarshal([]byte(soakReviewVerdict(soakCommitTask+token)), &got); err != nil || got.Verdict != sample.want {
			t.Fatalf("patch %q: verdict %q, want %q (%v)", sample.patch, got.Verdict, sample.want, err)
		}
	}
}
