package copilot

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// pathAccessTitle is the title of the request Copilot sends before a tool or
// a command reads or writes outside the checkout, also for a path the
// sandbox policy opens (measured). It covers the path alone: a command or an
// edit that needs a permission still asks for its own.
const pathAccessTitle = "Access paths outside trusted directories"

// The reasons a permission request is refused.
const (
	// unreadableRefusal is for a request that does not have the form Copilot
	// is known to send.
	unreadableRefusal = "Better Orchestrator could not read Copilot CLI's permission request"
	readOnlyRefusal   = "a read-only Copilot CLI worker is refused shell commands and edits; read and search files with the file tools (view, grep, glob)"
	// repeatedCommandRefusal is for the second request for one command.
	repeatedCommandRefusal = "Copilot CLI asked again for a command it already had an answer for, which can mean it would run outside the sandbox"
	outsideRefusal         = "it lies outside what this worker's sandbox opens"
	gitFileRefusal         = "Git's own files are not the worker's to edit"
	agentSettingsRefusal   = "no worker writes the agent settings of the repository (.codex and .agents)"
	networkRefusal         = "a Copilot CLI worker has no network"
	unknownRefusal         = "Better Orchestrator does not know this kind of operation"
)

// permissionRequest is the params of session/request_permission.
type permissionRequest struct {
	SessionID string     `json:"sessionId"`
	ToolCall  toolUpdate `json:"toolCall"`
	Options   []struct {
		ID   string `json:"optionId"`
		Kind string `json:"kind"`
	} `json:"options"`
}

// answerable reports whether every option has an ID of its own, so that an
// answer means one option.
func (r permissionRequest) answerable() bool {
	seen := map[string]bool{"": true}
	for _, option := range r.Options {
		if seen[option.ID] {
			return false
		}
		seen[option.ID] = true
	}
	return true
}

// option is the ID of the one answer of a kind, or "".
func (r permissionRequest) option(kind string) string {
	id := ""
	if !r.answerable() {
		return ""
	}
	for _, option := range r.Options {
		if option.Kind != kind {
			continue
		}
		if id != "" {
			return ""
		}
		id = option.ID
	}
	return id
}

// decidePermission decides a permission request and returns it, as far as it
// could be read, with the reason it is refused, or "" when it is allowed.
// Nothing else allows one, and no answer ever allows more than the one
// operation.
//
// Under a policy Copilot cannot apply it asks for the same command a second
// time, with the same ID and nothing else to tell the two apart, and runs it
// outside the sandbox when allowed (measured). So one command gets one answer,
// whatever the first one was, also when the first request could not be read.
func (s *Session) decidePermission(params json.RawMessage) (permissionRequest, string) {
	id, kind := requestIdentity(params)
	var request permissionRequest
	readable := decode(params, &request) && request.SessionID == s.sessionID && id != "" && request.ToolCall.ToolCallID == id && request.ToolCall.Kind == kind
	asked := s.askedCommands[id]
	if id != "" && (kind == "execute" || !readable) {
		s.askedCommands[id] = true
	}
	switch {
	case !readable:
		return request, unreadableRefusal
	case kind == "execute" && asked:
		return request, repeatedCommandRefusal
	}

	reason := s.permission(request.ToolCall, params)
	if reason == "" && request.option("allow_once") == "" {
		reason = unreadableRefusal
	}
	return request, reason
}

// requestIdentity reads the tool call ID and the kind of a request, each also
// when the rest of it cannot be read.
func requestIdentity(params json.RawMessage) (id, kind string) {
	var fields struct {
		ToolCall map[string]json.RawMessage `json:"toolCall"`
	}
	_ = json.Unmarshal(params, &fields)
	return text(fields.ToolCall, "toolCallId"), text(fields.ToolCall, "kind")
}

// permission decides about one operation and returns why it is refused, or
// "" when it is allowed. Copilot's sandbox confines what is allowed here.
func (s *Session) permission(tool toolUpdate, params json.RawMessage) string {
	if tool.Kind == "read" && tool.Title == pathAccessTitle && s.readablePaths(tool.RawInput.Path) {
		if !isPathRequest(params) {
			return unreadableRefusal
		}
		return ""
	}
	if s.role != worker.Writing {
		return readOnlyRefusal
	}

	switch tool.Kind {
	case "read":
		return outsideRefusal
	case "execute":
		if !isCommandRequest(params) {
			return unreadableRefusal
		}
		return s.shellRefusal(tool.RawInput.Command)
	case "edit":
		if !isEditRequest(params) {
			return unreadableRefusal
		}
		return s.editRefusal(tool.RawInput.FileName)
	case "fetch":
		return networkRefusal
	default:
		return unknownRefusal
	}
}

// shellRefusal refuses a Git write in the shell. The sandbox stops one that
// hides in a script or an alias.
func (s *Session) shellRefusal(command string) string {
	write := sandbox.ShellGitWrite(command)
	switch {
	case write == "":
		return ""
	case write == "`git commit`" && s.git.NoCommit:
		return sandbox.CommitRefusal()
	default:
		return write + " does not run in the shell of a Copilot CLI worker; stage, commit and merge with the tool " + gitToolTitle
	}
}

// editRefusal refuses an edit of a file the worker's commands could not write
// either, and of the Git and agent settings files. Copilot's sandbox covers
// its edit tool too (measured), so this is the second barrier.
func (s *Session) editRefusal(name string) string {
	path, err := resolveRequestedPath(name)
	if err != nil {
		return outsideRefusal
	}
	if contains(s.checkout, path) && path != s.checkout {
		names := strings.Split(strings.TrimPrefix(path, s.checkout+"/"), "/")
		if slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, ".git") }) {
			return gitFileRefusal
		}
		if slices.ContainsFunc(sandbox.AgentSettingsDirectories, func(settings string) bool { return strings.EqualFold(names[0], settings) }) {
			return agentSettingsRefusal
		}
	}
	if !s.policy.writable(path) {
		return outsideRefusal
	}
	return ""
}

// requestFields are the toolCall of a permission request and its rawInput,
// field by field.
func requestFields(params json.RawMessage) (call, input map[string]json.RawMessage) {
	var fields struct {
		ToolCall map[string]json.RawMessage `json:"toolCall"`
	}
	if !decode(params, &fields) || !decode(fields.ToolCall["rawInput"], &input) {
		return nil, nil
	}
	return fields.ToolCall, input
}

// isPending reports whether a request has exactly the named fields besides
// the four every request has, and waits for its answer.
func isPending(call map[string]json.RawMessage, names ...string) bool {
	var status string
	return hasExactly(call, append(names, "toolCallId", "title", "kind", "status")...) && decode(call["status"], &status) && status == "pending"
}

func hasExactly(fields map[string]json.RawMessage, names ...string) bool {
	return len(fields) == len(names) && !slices.ContainsFunc(names, func(name string) bool { _, ok := fields[name]; return !ok })
}

// text returns a field that is a string and not empty.
func text(fields map[string]json.RawMessage, name string) string {
	var value string
	if !decode(fields[name], &value) {
		return ""
	}
	return value
}

// isCommandRequest reports whether the request has exactly the form measured
// for a command. A request with anything else could ask for more, such as a
// run outside the sandbox. The programs need not match the command: Copilot
// leaves out those it takes for harmless, and all of them for "echo hi > file"
// (measured).
func isCommandRequest(params json.RawMessage) bool {
	call, input := requestFields(params)
	var programs []string
	return isPending(call, "rawInput") && hasExactly(input, "command", "commands") &&
		strings.TrimSpace(text(input, "command")) != "" && decode(input["commands"], &programs) && programs != nil && !slices.Contains(programs, "")
}

// editTitles are the titles of requests that change the one file they name
// (the first two measured, the others from Copilot's binary). A request to
// move a file names only where it goes.
var editTitles = []string{"Create file", "Edit file", "Update file", "Write file", "Delete file"}

// isEditRequest reports whether the request has exactly the form measured for
// an edit: one file, which the location and the diff name too.
func isEditRequest(params json.RawMessage) bool {
	call, input := requestFields(params)
	var locations []map[string]string
	if !isPending(call, "rawInput", "locations") || !hasExactly(input, "fileName", "diff") || !slices.Contains(editTitles, text(call, "title")) {
		return false
	}
	name := text(input, "fileName")
	if name == "" || !decode(call["locations"], &locations) || len(locations) != 1 || !maps.Equal(locations[0], map[string]string{"path": name}) {
		return false
	}
	return isDiffOf(text(input, "diff"), name)
}

// isDiffOf reports whether a diff has Copilot's form and changes the file
// name alone. Every measured request has one, also for a new empty file.
func isDiffOf(diff, name string) bool {
	if !strings.Contains(diff, "diff --git a"+name+" b"+name+"\n") {
		return false
	}
	// In the body a changed line that starts with two dashes looks like the
	// name of a file.
	inHeader := true
	for line := range strings.Lines(diff) {
		line = strings.TrimSuffix(line, "\n")
		switch {
		case strings.HasPrefix(line, "diff --git "):
			inHeader = true
			if line != "diff --git a"+name+" b"+name {
				return false
			}
		case !inHeader:
		case strings.HasPrefix(line, "@@"):
			inHeader = false
		case strings.HasPrefix(line, "--- "):
			if line != "--- a"+name && line != "--- a/dev/null" {
				return false
			}
		case strings.HasPrefix(line, "+++ "):
			if line != "+++ b"+name && line != "+++ b/dev/null" {
				return false
			}
		case strings.HasPrefix(line, "rename "), strings.HasPrefix(line, "copy "):
			return false
		}
	}
	return true
}

// isPathRequest reports whether the request has exactly the form measured for
// a path request, with one location that repeats the path. A request with
// anything else could ask for more than the path.
func isPathRequest(params json.RawMessage) bool {
	call, input := requestFields(params)
	var locations []map[string]string
	path := text(input, "path")
	return isPending(call, "rawInput", "locations") && hasExactly(input, "path") && path != "" &&
		decode(call["locations"], &locations) && len(locations) == 1 && maps.Equal(locations[0], map[string]string{"path": path})
}

// maxListedPaths bounds the paths of one request, and with them the names
// readablePaths looks up.
const maxListedPaths = 16

// readablePaths reports whether the sandbox opens every path of a path
// access request. Copilot joins several paths with commas and gives them in
// no other form (measured), so any neighbors in the list can also be the name
// of one file. That file must be readable too, unless it cannot be meant: its
// directory does not exist, or no file can have so long a name. If one
// appears after this check, the sandbox still decides about every access.
//
// For "cd DIRECTORY && cat FILE" Copilot lists the directory and the plain
// name of the file (measured). Such a name counts in every listed path and in
// the checkout, and needs at least one listed path.
func (s *Session) readablePaths(list string) bool {
	const separator = ", "
	paths := strings.Split(list, separator)
	if len(paths) > maxListedPaths {
		return false
	}
	bases := []string{s.checkout}
	for first, path := range paths {
		if !filepath.IsAbs(path) {
			continue
		}
		bases = append(bases, path)
		// A directory's own name can hold the separator.
		for last := first + 1; last < len(paths); last++ {
			name := strings.Join(paths[first:last+1], separator)
			if _, err := os.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
				bases = append(bases, name)
			}
		}
	}

	for first := range paths {
		for last := first; last < len(paths); last++ {
			name := strings.Join(paths[first:last+1], separator)
			// Copilot can cut a shell redirection to /dev/null followed by
			// closing parentheses. Nobody but root can create a file in /dev,
			// so only that exact misspelling is safe to treat as /dev/null.
			if suffix, cut := strings.CutPrefix(name, "/dev/null"); cut && suffix != "" && strings.Trim(suffix, ")") == "" {
				continue
			}
			if !filepath.IsAbs(name) {
				if len(bases) == 1 || !s.readableIn(bases, name) {
					return false
				}
				continue
			}
			resolved, err := resolveRequestedPath(name)
			if err == nil && s.policy.readable(resolved) {
				continue
			}
			// Beside a listed directory "DIRECTORY, FILE" could always become
			// a file, so there only one that exists counts.
			meant := canBeAFile(name)
			if !filepath.IsAbs(paths[last]) {
				_, err := os.Lstat(name)
				meant = !errors.Is(err, fs.ErrNotExist)
			}
			if first == last || meant {
				return false
			}
		}
	}
	return true
}

// readableIn reports whether the sandbox opens name in each of the
// directories. A name the shell would expand is refused.
func (s *Session) readableIn(directories []string, name string) bool {
	if name == "" || strings.HasPrefix(name, "~") || strings.ContainsAny(name, "$`*?[{") || slices.Contains(strings.Split(name, "/"), "..") {
		return false
	}
	for _, directory := range directories {
		resolved, err := resolveRequestedPath(filepath.Join(directory, name))
		if err != nil || !s.policy.readable(resolved) {
			return false
		}
	}
	return true
}

// canBeAFile reports whether name is a file or could become one in an
// existing directory.
func canBeAFile(name string) bool {
	if _, err := os.Lstat(name); errors.Is(err, syscall.ENAMETOOLONG) {
		return false
	}
	_, err := os.Lstat(filepath.Dir(name))
	return !errors.Is(err, fs.ErrNotExist)
}

// resolveRequestedPath resolves a path Copilot asks for as the file system
// does. It refuses "..", which after a link leads elsewhere than the text
// says, and a path that does not resolve for another reason than a missing
// name, such as a link to nowhere.
func resolveRequestedPath(path string) (string, error) {
	if !filepath.IsAbs(path) || slices.Contains(strings.Split(path, "/"), "..") {
		return "", fmt.Errorf("%q is no plain absolute path", path)
	}
	existing := filepath.Clean(path)
	for {
		_, err := os.Lstat(existing)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		existing = filepath.Dir(existing)
	}
	if _, err := os.Stat(existing); err != nil {
		return "", err
	}
	return sandbox.CanonicalPath(path)
}

// answerPermission answers a permission request and records which operation
// was refused. A refusal is a JSON-RPC error: the operation does not run and
// the turn goes on, also next to other calls of the same step (measured),
// while the answer reject_once ends the turn. The model learns only that the
// permission was denied, so the step and the reply carry the reason.
func (t *turn) answerPermission(event message) {
	request, reason := t.session.decidePermission(event.Params)
	if reason == "" {
		_ = t.session.conn.answer(event.ID, object{"outcome": object{"outcome": "selected", "optionId": request.option("allow_once")}})
		return
	}

	tool := request.ToolCall
	operation, call := "an operation", tool.Title
	switch {
	case tool.RawInput.Command != "":
		operation, call = "the command "+quote(tool.RawInput.Command), tool.RawInput.Command
	case tool.RawInput.FileName != "":
		operation, call = "an edit of "+quote(tool.RawInput.FileName), tool.RawInput.FileName
	case tool.RawInput.Path != "":
		operation, call = "access to "+quote(tool.RawInput.Path), tool.RawInput.Path
	case tool.Title != "":
		operation = "the tool " + quote(tool.Title)
	}
	refused := refusal{operation, reason}
	if !slices.Contains(t.refused, refused) {
		t.refused = append(t.refused, refused)
	}
	t.unanswered = &refused
	t.decline(tool.ToolCallID, toolKind(tool.Kind), call, reason)
	_ = t.session.conn.refuse(event.ID, refusedPermission, "Better Orchestrator refused "+operation+": "+reason)
}

// refusedPermission is the JSON-RPC error code of a refusal, the first of the
// range for an application's own errors.
const refusedPermission = -32000

func quote(text string) string { return "`" + strings.ReplaceAll(text, "`", "'") + "`" }
