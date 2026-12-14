package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// policyCommand is the slash command that prints the policy Copilot applies.
// Copilot answers it itself: no model call, no credits, and nothing of it
// enters the stored session (measured with Copilot CLI 1.0.125).
const policyCommand = "/sandbox policy"

// verifySandbox asks Copilot which sandbox policy the session runs with and
// fails unless it is the one the service wrote.
//
// Copilot drops a settings file it cannot use and runs commands under its
// defaults, which make the checkout writable for every role. It tells its
// client nothing: for an invalid value it writes a warning to its log, for
// broken JSON or an unknown key not even that (measured). So the check asks
// for what applies instead of looking for a warning.
func (s *Session) verifySandbox(ctx context.Context, canonicalHome string) error {
	var report strings.Builder
	collect := func(event message) {
		if text, ok := s.messageText(event); ok {
			report.WriteString(text)
			return
		}
		s.ignore(event)
	}
	params := object{"sessionId": s.sessionID, "prompt": []object{{"type": "text", "text": policyCommand}}}
	if err := s.conn.call(ctx, "session/prompt", params, nil, collect); err != nil {
		return s.startupError(policyCommand, ctx, err)
	}
	if err := s.policy.check(parsePolicyReport(report.String()), canonicalHome); err != nil {
		return fmt.Errorf("the Copilot CLI does not apply the worker's sandbox policy: %w", err)
	}
	return nil
}

// messageText is the text of an agent_message_chunk of the session.
func (s *Session) messageText(event message) (string, bool) {
	if event.Method != "session/update" {
		return "", false
	}
	var chunk struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			SessionUpdate string `json:"sessionUpdate"`
			Content       struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"update"`
	}
	// The content of other updates has other shapes, so a failed decode is
	// no message.
	if json.Unmarshal(event.Params, &chunk) != nil || chunk.SessionID != s.sessionID || chunk.Update.SessionUpdate != "agent_message_chunk" {
		return "", false
	}
	return chunk.Update.Content.Text, true
}

// policyReport is the answer to policyCommand.
type policyReport struct {
	// paths are the listed paths of all sections by access, such as "Denied
	// paths". Copilot lists a path once: the temporary directory under
	// "System", though the policy names it too.
	paths map[string][]string
	// facts are the "Section: name" pairs with their values, such as
	// "Network: Outbound".
	facts map[string]string
	// statements are the sections with a bare sentence, such as "Dev tools".
	statements map[string]string
}

var (
	ansiStyle  = regexp.MustCompile("\x1b\\[[0-9;]*m")
	pathsLabel = regexp.MustCompile(`^(Read-only paths|Read-write paths|Denied paths) \(\d+\):$`)
)

// parsePolicyReport reads the report: sections start in the first column,
// their entries are indented by two columns and listed paths by four. The
// first section repeats settings.json one level deeper and is left out.
func parsePolicyReport(text string) policyReport {
	report := policyReport{paths: map[string][]string{}, facts: map[string]string{}, statements: map[string]string{}}
	section, access := "", ""
	for _, line := range strings.Split(ansiStyle.ReplaceAllString(text, ""), "\n") {
		entry := strings.TrimLeft(line, " ")
		switch indent := len(line) - len(entry); {
		case entry == "":
		case indent == 0:
			section, access = strings.TrimSuffix(entry, ":"), ""
		case indent == 2:
			access = ""
			if label := pathsLabel.FindStringSubmatch(entry); label != nil {
				access = label[1]
			} else if name, value, found := strings.Cut(entry, ": "); found {
				report.facts[section+": "+name] = value
			} else {
				report.statements[section] = entry
			}
		case indent == 4 && access != "":
			report.paths[access] = append(report.paths[access], entry)
		}
	}
	return report
}

// check compares the policy Copilot reports with the written one. home is
// the canonical Copilot home, where Copilot opens the session's files.
func (p filesystemPolicy) check(report policyReport, home string) error {
	for access, wanted := range map[string][]string{
		"Read-write paths": p.ReadwritePaths, "Read-only paths": p.ReadonlyPaths, "Denied paths": p.DeniedPaths,
	} {
		for _, path := range wanted {
			if !slices.Contains(report.paths[access], path) {
				return fmt.Errorf("%s is missing among its %s", path, strings.ToLower(access))
			}
		}
	}

	for _, path := range report.paths["Read-write paths"] {
		if !contains(home+"/session-state", path) && !slices.Contains(p.ReadwritePaths, path) {
			return fmt.Errorf("it opens %s for writing", path)
		}
	}

	for name, wanted := range map[string]string{
		"Network: Outbound": "blocked", "Network: Local network": "blocked",
		"Capabilities: Allow sandbox bypass": "no", "Capabilities: Allow keychain access": "off",
		"Capabilities: Authenticate git (sandbox setting)": "off", "Capabilities: Authenticate gh (sandbox setting)": "off",
	} {
		if value := report.facts[name]; value != wanted {
			return fmt.Errorf("it reports %q for %q instead of %q", value, name, wanted)
		}
	}
	if report.statements["Dev tools"] != "Not granted." {
		return errors.New("it opens the user's developer tool directories")
	}
	return nil
}
