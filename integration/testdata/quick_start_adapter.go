// A local Codex App Server double for the getting-started walkthrough.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

type packet = map[string]any

func main() {
	if err := serve(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func serve() error {
	dec, enc := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	for {
		var request struct {
			ID     json.RawMessage
			Method string
			Params struct {
				Input []struct{ Text string }
			}
		}
		if err := dec.Decode(&request); err != nil {
			return err
		}
		result := packet{}
		switch request.Method {
		case "initialized":
			continue
		case "initialize", "thread/backgroundTerminals/clean":
		case "account/rateLimits/read":
			result["rateLimits"] = packet{}
		case "config/read":
			result["config"] = packet{}
		case "thread/start":
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			result = packet{
				"thread": packet{"id": "thread"}, "cwd": cwd,
				"approvalPolicy": "never", "approvalsReviewer": "user",
				"sandbox": packet{"type": "workspaceWrite", "excludeTmpdirEnvVar": true, "excludeSlashTmp": true},
			}
		case "turn/start":
			if len(request.Params.Input) != 1 || !strings.Contains(request.Params.Input[0].Text, "Quick Start section to README.md") {
				return fmt.Errorf("expected the README task")
			}
			result["turn"] = packet{"id": "turn"}
			if err := enc.Encode(packet{"id": request.ID, "result": result}); err != nil {
				return err
			}
			if err := writeReadme(dec, enc); err != nil {
				return err
			}
			continue
		default:
			return fmt.Errorf("unexpected method %q", request.Method)
		}
		if err := enc.Encode(packet{"id": request.ID, "result": result}); err != nil {
			return err
		}
	}
}

func writeReadme(dec *json.Decoder, enc *json.Encoder) error {
	emit := func(method string, params packet) error {
		params["threadId"], params["turnId"] = "thread", "turn"
		return enc.Encode(packet{"method": method, "params": params})
	}
	if err := emit("turn/started", packet{"turn": packet{"id": "turn"}}); err != nil {
		return err
	}
	if err := enc.Encode(packet{"id": 911, "method": "item/tool/requestUserInput", "params": packet{
		"threadId": "thread", "turnId": "turn", "itemId": "question", "isBlocking": true,
		"questions": []packet{{
			"id": "command", "header": "Example", "question": "Which example command should the Quick Start show?",
			"options": []packet{
				{"label": "make serve", "description": "Start the server."},
				{"label": "make run", "description": "Run the API locally."},
			},
		}},
	}}); err != nil {
		return err
	}
	var answer struct {
		Result struct {
			Answers map[string]struct{ Answers []string }
		}
	}
	if err := dec.Decode(&answer); err != nil {
		return err
	}
	commands := answer.Result.Answers["command"].Answers
	if len(commands) != 1 {
		return fmt.Errorf("expected one command, got %v", commands)
	}
	heading := "## Quick Start"
	// Change only the heading between the two runs, keeping the answer fixed.
	if _, err := os.Stat("omit-heading"); err == nil {
		heading = "## Usage"
	} else if !os.IsNotExist(err) {
		return err
	}
	readme := "# Acme API\n\n" + heading + "\n\nRun `" + commands[0] + "`.\n"
	if err := os.WriteFile("README.md", []byte(readme), 0600); err != nil {
		return err
	}
	for i, command := range []string{"git add README.md", "git commit -m 'Document startup'"} {
		if err := enc.Encode(packet{"id": 920 + i, "method": "item/tool/call", "params": packet{
			"threadId": "thread", "turnId": "turn", "callId": fmt.Sprintf("git-%d", i),
			"tool": "worktree_git", "arguments": packet{"command": command},
		}}); err != nil {
			return err
		}
		var reply struct{ Result struct{ Success bool } }
		if err := dec.Decode(&reply); err != nil {
			return err
		}
		if !reply.Result.Success {
			return fmt.Errorf("Git tool failed: %s", command)
		}
	}
	if err := emit("item/completed", packet{"item": packet{"type": "agentMessage", "text": "Updated README.md."}}); err != nil {
		return err
	}
	return emit("turn/completed", packet{"turn": packet{"id": "turn", "status": "completed"}})
}
