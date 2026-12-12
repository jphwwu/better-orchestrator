package codex

import (
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/jphwwu/better-orchestrator/internal/githubread"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// Legacy read-only and workspace-write policies allow reading gh's config.
// Select a named filesystem profile, and require the app server to confirm
// its identity before sending the worker any task.
func (s *Session) configureGitHubRead(options map[string]any, policy WorkerPolicy) error {
	if len(s.githubRead) == 0 {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	stores, err := sandbox.GitHubConfigStores(home)
	if err != nil {
		return err
	}
	files := map[string]string{":root": "read"}
	if policy == WorkspaceWrite {
		for _, root := range []string{s.checkout, s.private} {
			files[root] = "write"
			for _, name := range []string{".git", ".agents", ".codex"} {
				files[filepath.Join(root, name)] = "read"
			}
		}
	}
	for _, store := range stores {
		files[store.Path] = "none"
	}
	profile := "better-orchestrator-" + rand.Text()
	config := options["config"].(map[string]any)
	delete(config, "sandbox_workspace_write")
	config["permissions"] = map[string]any{profile: map[string]any{"filesystem": files, "network": map[string]bool{"enabled": false}}}
	// With a ChatGPT login, Codex fails the first turn with "failed to load
	// workspace requirements" when a thread's configuration defines profiles
	// without naming a default (codex-cli 0.177.1).
	config["default_permissions"] = profile
	delete(options, "sandbox")
	options["permissions"] = profile
	tool := githubread.Tool(s.githubRead)
	tool["type"] = "function"
	tools, _ := options["dynamicTools"].([]map[string]any)
	options["dynamicTools"] = append(tools, tool)
	return nil
}

func (s *Session) handleGitHubRead(raw json.RawMessage, respond func(any) error) error {
	var call struct {
		ThreadID, TurnID, CallID, Tool, Namespace string
		Arguments                                 json.RawMessage
	}
	text, success := "The GitHub read tool is unavailable for this call.", false
	turn := s.turn
	if json.Unmarshal(raw, &call) == nil && len(s.githubRead) > 0 && turn != nil && turn.started &&
		call.ThreadID == turn.threadID && call.TurnID == turn.turnID && call.CallID != "" && call.Namespace == "" && call.Tool == githubread.ToolName {
		result, err := githubread.Read(turn.context, s.githubRead, call.Arguments, s.checkout, s.private)
		if err != nil {
			text = err.Error()
		} else {
			text, success = result, true
		}
	}
	return respond(map[string]any{"contentItems": []map[string]string{{"type": "inputText", "text": text}}, "success": success})
}
