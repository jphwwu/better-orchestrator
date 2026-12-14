package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// policyCommand is the slash command that prints the policy Copilot applies.
// Copilot answers it itself: no model call, no credits, and nothing of it
// enters the stored session (measured with Copilot CLI 1.0.125).
const policyCommand = "/sandbox policy"

// verifySandbox asks Copilot which sandbox policy the session runs with and
// fails unless it is the one the service wrote, plus what the pinned release
// is known to add.
//
// Copilot drops a settings file it cannot use and runs commands under its
// defaults, which make the checkout writable for every role. It tells its
// client nothing: for an invalid value it writes a warning to its log, for
// broken JSON or an unknown key not even that (measured). So the check asks
// for what applies instead of looking for a warning.
//
// The report names paths as they are configured, also one that has become a
// link meanwhile. That the private directories are no links is up to
// createPrivateFiles.
func (s *Session) verifySandbox(ctx context.Context, inputs policyInputs) error {
	expected, err := s.expectedPolicy(inputs)
	if err != nil {
		return err
	}

	var answer policyAnswer
	var result struct {
		StopReason string           `json:"stopReason"`
		Usage      map[string]int64 `json:"usage"`
	}
	params := object{"sessionId": s.sessionID, "prompt": []object{{"type": "text", "text": policyCommand}}}
	err = s.conn.call(ctx, "session/prompt", params, &result, func(event message) {
		answer.take(s.sessionID, event)
		s.ignore(event)
	})
	if err != nil {
		return s.startupError(policyCommand, ctx, err)
	}

	if err := answer.unexpected; err != nil {
		return fmt.Errorf("the Copilot CLI did not answer %s by itself: %w", policyCommand, err)
	}
	if result.StopReason != "end_turn" {
		return fmt.Errorf("the Copilot CLI ended %s with %q", policyCommand, result.StopReason)
	}
	for name, count := range result.Usage {
		if count != 0 {
			return fmt.Errorf("the Copilot CLI did not answer %s by itself: it used %d %s", policyCommand, count, name)
		}
	}
	report, err := parsePolicyReport(answer.report())
	if err == nil {
		err = expected.check(report)
	}
	if err != nil {
		return fmt.Errorf("the Copilot CLI does not apply the worker's sandbox policy: %w", err)
	}
	return nil
}

// policyReportStart begins the report. Warnings of the session's start can
// arrive as messages before it.
const policyReportStart = "Effective sandbox policy for "

// policyAnswer collects what Copilot sends while policyCommand runs.
// unexpected is the first sign that something else than the command answers:
// a model, a tool or a question.
type policyAnswer struct {
	chunks     []string
	unexpected error
}

// report is the text from the first chunk that begins the report.
func (a *policyAnswer) report() string {
	for i := range a.chunks {
		if text := strings.Join(a.chunks[i:], ""); strings.HasPrefix(text, policyReportStart) {
			return text
		}
	}
	return ""
}

func (a *policyAnswer) take(sessionID string, event message) {
	refuse := func(what string) {
		if a.unexpected == nil {
			a.unexpected = errors.New("it sent " + what)
		}
	}
	if len(event.ID) != 0 {
		refuse("the request " + event.Method)
		return
	}
	var params struct {
		SessionID string `json:"sessionId"`
		Type      string `json:"type"`
		Update    struct {
			Kind string `json:"sessionUpdate"`
		} `json:"update"`
	}
	readable := decode(event.Params, &params)
	if readable && event.Method == sessionEventMethod && params.Type == mcpStatusEvent {
		// An optional server can finish starting after the bounded wait.
		// Events from a load that fell back to a new session can also arrive here.
		return
	}
	if !readable || params.SessionID != sessionID {
		refuse("a message " + event.Method + " that names another session or none")
		return
	}

	switch event.Method {
	case "session/update":
		switch params.Update.Kind {
		case "agent_message_chunk":
			text, ok := messageText(sessionID, event)
			if !ok {
				refuse("a message that is not text")
			}
			a.chunks = append(a.chunks, text)
		case "available_commands_update", "config_option_update", "current_mode_update", "session_info_update":
		default:
			refuse("the update " + params.Update.Kind)
		}
	case sessionEventMethod:
		// A model call, a tool, a usage checkpoint and an error all show as
		// session events. The command causes none (measured).
		if params.Type != "session.warning" {
			refuse("the session event " + params.Type)
		}
	default:
		refuse("the notification " + event.Method)
	}
}

// messageText is the text of an agent_message_chunk of the session.
func messageText(sessionID string, event message) (string, bool) {
	if event.Method != "session/update" {
		return "", false
	}
	var chunk struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			SessionUpdate string `json:"sessionUpdate"`
			Content       struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"update"`
	}
	// The content of other updates has other shapes, so a failed decode is
	// no message.
	if json.Unmarshal(event.Params, &chunk) != nil || chunk.SessionID != sessionID || chunk.Update.SessionUpdate != "agent_message_chunk" ||
		chunk.Update.Content.Type != "text" {
		return "", false
	}
	return chunk.Update.Content.Text, true
}

// pinnedSystemReads are the directories Copilot CLI 1.0.125 opens for
// reading on every Mac, each only where it exists. The list is in its binary.
var pinnedSystemReads = []string{"/bin", "/usr/bin", "/usr/lib", "/usr/local", "/System", "/opt/homebrew", "/Applications/Xcode.app"}

// unreportedReads are directories Copilot CLI 1.0.125 opens for reading in
// every sandbox without listing them in the report. /Library and /private/etc
// are measured, the others stand in its binary.
var unreportedReads = []string{
	"/sbin", "/usr/sbin", "/usr/libexec", "/usr/share", "/Library", "/private/etc",
	"/private/var/db/timezone", "/private/var/db/dyld", "/private/var/select",
}

// bundledSkills is the directory of the skills that come with the pinned
// release, which Copilot opens for reading too.
func bundledSkills() (string, error) {
	home, err := os.UserHomeDir()
	if err == nil {
		home, err = sandbox.CanonicalPath(home)
	}
	if err != nil {
		return "", fmt.Errorf("find the home directory of Copilot's own files: %w", err)
	}
	architecture := goruntime.GOARCH
	if architecture == "amd64" {
		architecture = "x64"
	}
	return filepath.Join(home, "Library/Caches/copilot/pkg/darwin-"+architecture, Pin, "builtin"), nil
}

// systemReads are all directories outside its home that Copilot opens for
// reading by itself, with the targets of those that are links.
func systemReads() ([]string, error) {
	skills, err := bundledSkills()
	if err != nil {
		return nil, err
	}
	paths := append(slices.Concat(pinnedSystemReads, unreportedReads), skills)
	for _, path := range paths {
		canonical, err := sandbox.CanonicalPath(path)
		if err != nil {
			return nil, fmt.Errorf("resolve Copilot's own directory %s: %w", path, err)
		}
		paths = append(paths, canonical)
	}
	return withoutDuplicates(paths), nil
}

// pinnedStatements are the lines of the sections without paths.
var pinnedStatements = map[string][]string{
	"Dev tools": {"Not granted."},
	"Network":   {"Outbound: blocked", "Local network: blocked"},
	"Capabilities": {
		"Allow sandbox bypass: no", "Sandbox MCP servers: not sandboxed", "Sandbox LSP servers: sandboxed", "Sandbox extensions: sandboxed",
		"Authenticate git (sandbox setting): off", "Authenticate gh (sandbox setting): off", "Allow keychain access: off", "Denial capture: off",
	},
	"Notes": {
		"- sandbox: developer tool access is off, so the tool directories (PATH entries and toolchain env locations such as " +
			"CARGO_HOME/GOROOT/VIRTUAL_ENV) and the user-profile tool directories were not granted; grant the ones a command needs in the sandbox policy",
	},
	"Authentication": {"GitHub credentials for gh: none"},
}

// expectedPolicy is what the report must show for one session.
type expectedPolicy struct {
	checkout string
	policy   filesystemPolicy
	// temp is the temporary directory, which Copilot lists under System
	// alone, though the policy names it too.
	temp string
	// repositorySettings are Copilot's settings files in the checkout, which
	// it protects from commands by itself.
	repositorySettings []string
	// session is the session's own directory, and logs that of the home.
	session, logs string
	// skills holds the skills that come with the pinned release, and
	// importedSkills the worker's own copy of the selected ones, if any.
	skills, importedSkills string
}

func (s *Session) expectedPolicy(in policyInputs) (expectedPolicy, error) {
	skills, err := bundledSkills()
	if err != nil {
		return expectedPolicy{}, err
	}
	expected := expectedPolicy{
		checkout: in.checkout, policy: s.policy, temp: in.files.temp,
		session: filepath.Join(in.home, sessionStateDirectory, s.sessionID), logs: filepath.Join(in.home, "logs"),
		skills: skills,
	}
	imported := filepath.Join(in.home, "skills")
	if info, err := os.Lstat(imported); err == nil && info.IsDir() {
		expected.importedSkills = imported
	}
	for _, name := range []string{".claude/settings.json", ".claude/settings.local.json", ".github/copilot/settings.json", ".github/copilot/settings.local.json"} {
		path, err := sandbox.CanonicalPath(filepath.Join(in.checkout, name))
		if err != nil {
			return expectedPolicy{}, fmt.Errorf("resolve the repository's Copilot settings: %w", err)
		}
		expected.repositorySettings = append(expected.repositorySettings, path)
	}
	return expected, nil
}

// closedBy is the written denial that covers path, or "".
func (e expectedPolicy) closedBy(path string) string {
	for _, denied := range e.policy.DeniedPaths {
		if contains(denied, path) {
			return denied
		}
	}
	return ""
}

// closes reports whether the written policy denies all that a section would
// list. Copilot leaves the section out then (measured), which opens nothing.
func (e expectedPolicy) closes(section string) bool {
	switch section {
	case "Current session":
		return e.closedBy(e.session) != ""
	case "Copilot home":
		return e.closedBy(e.logs) != ""
	default:
		return false
	}
}

// closedNotes are the notes Copilot adds for paths it would open by itself and
// the written policy denies (measured).
func (e expectedPolicy) closedNotes() []string {
	var notes []string
	for _, path := range []string{e.logs, e.session + "/events.jsonl"} {
		if denied := e.closedBy(path); denied != "" {
			notes = append(notes, fmt.Sprintf("- inherited read-only path %q is at or below denied path %q; ignoring it.", path, denied))
		}
	}
	for _, name := range []string{"files", "research"} {
		if path := filepath.Join(e.session, name); e.closedBy(path) != "" {
			notes = append(notes, fmt.Sprintf("- sandbox: the session %s path %q is covered by a denied path in the sandbox policy, so it was not granted read-write.", name, path))
		}
	}
	return notes
}

func withoutEmpty(paths ...string) []string {
	return slices.DeleteFunc(paths, func(path string) bool { return path == "" })
}

// check compares the report section by section, so a path is accepted only
// where it belongs, and anything the pinned release is not known to add fails.
func (e expectedPolicy) check(report policyReport) error {
	if report.checkout != e.checkout {
		return fmt.Errorf("it names the directory %s instead of %s", report.checkout, e.checkout)
	}
	for _, name := range reportSections {
		if _, ok := report.sections[name]; !ok && !e.closes(name) {
			return fmt.Errorf("its report lacks %q", name)
		}
	}

	effective, system := report.sections["Effective configured paths"], report.sections["System"]
	writableCheckout := slices.Contains(e.policy.ReadwritePaths, e.checkout)
	// Copilot denies its settings files in the checkout, or only their
	// writing where they exist.
	var protectedReads []string
	if writableCheckout {
		protectedReads = e.repositorySettings
		for _, path := range e.repositorySettings {
			if !slices.Contains(effective.paths[denied], path) && !slices.Contains(effective.paths[readOnly], path) {
				return fmt.Errorf("it leaves %s writable", path)
			}
		}
	}
	// Copilot lists a path the system section has as well only there.
	except := func(paths, others []string) []string {
		return slices.DeleteFunc(slices.Clone(paths), func(path string) bool { return slices.Contains(others, path) })
	}

	for _, part := range []struct {
		section string
		// required must be listed, optional may be.
		required, optional map[string][]string
	}{
		{section: configuredSection, required: map[string][]string{
			readOnly: e.policy.ReadonlyPaths, readWrite: e.policy.ReadwritePaths, denied: e.policy.DeniedPaths,
		}},
		{
			section: "Effective configured paths",
			required: map[string][]string{
				readOnly: except(e.policy.ReadonlyPaths, system.paths[readOnly]), readWrite: except(e.policy.ReadwritePaths, []string{e.temp}), denied: e.policy.DeniedPaths,
			},
			optional: map[string][]string{readOnly: protectedReads, denied: e.repositorySettings},
		},
		{section: "System", required: map[string][]string{readWrite: {e.temp}}, optional: map[string][]string{readOnly: pinnedSystemReads}},
		// A new session has no events yet, and a directory that was removed
		// or replaced by a link is not opened (measured).
		{section: "Current session", optional: map[string][]string{
			readOnly: {e.session + "/events.jsonl"}, readWrite: {e.session + "/files", e.session + "/research"},
		}},
		{section: "Copilot home", optional: map[string][]string{readOnly: withoutEmpty(e.logs, e.importedSkills)}},
		{section: "Personal skill roots", optional: map[string][]string{readOnly: {e.skills}}},
	} {
		listed := report.sections[part.section]
		if len(listed.statements) != 0 {
			return fmt.Errorf("it says %q under %q", listed.statements[0], part.section)
		}
		for _, access := range []string{readOnly, readWrite, denied} {
			for _, path := range part.required[access] {
				if !slices.Contains(listed.paths[access], path) {
					return fmt.Errorf("%s is missing among the %s paths under %q", path, strings.ToLower(access), part.section)
				}
			}
			for _, path := range listed.paths[access] {
				if !slices.Contains(part.required[access], path) && !slices.Contains(part.optional[access], path) {
					return fmt.Errorf("it lists %s among the %s paths under %q", path, strings.ToLower(access), part.section)
				}
			}
		}
	}

	for name, wanted := range pinnedStatements {
		section := report.sections[name]
		if name == "Notes" {
			closed := e.closedNotes()
			section.statements = slices.DeleteFunc(slices.Clone(section.statements), func(note string) bool { return slices.Contains(closed, note) })
		}
		if len(section.paths) != 0 || !slices.Equal(section.statements, wanted) {
			return fmt.Errorf("it reports %q under %q", strings.Join(section.statements, "; "), name)
		}
	}
	return nil
}
