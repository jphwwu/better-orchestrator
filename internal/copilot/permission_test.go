package copilot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// permissionFixture is a session whose sandbox opens one directory, and the
// measured request for a file in it.
func permissionFixture(t *testing.T) (*Session, string, func(change func(params, tool object)) json.RawMessage) {
	t.Helper()
	open := canonical(t, t.TempDir())
	session := &Session{sessionID: "session-1", policy: filesystemPolicy{ReadonlyPaths: []string{open}}, askedCommands: map[string]bool{}}
	return session, open, func(change func(params, tool object)) json.RawMessage {
		tool := object{
			"toolCallId": "tool-1", "title": pathAccessTitle, "kind": "read", "status": "pending",
			"rawInput": object{"path": open + "/a.md"}, "locations": []object{{"path": open + "/a.md"}},
		}
		params := object{"sessionId": "session-1", "toolCall": tool, "options": []object{
			{"optionId": "once", "kind": "allow_once"}, {"optionId": "always", "kind": "allow_always"}, {"optionId": "no", "kind": "reject_once"},
		}}
		change(params, tool)
		data, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
}

func TestPathRequestIsAllowedOnlyInItsMeasuredForm(t *testing.T) {
	session, open, request := permissionFixture(t)
	paths := func(tool object, path string) {
		tool["rawInput"], tool["locations"] = object{"path": path}, []object{{"path": path}}
	}
	for name, change := range map[string]func(params, tool object){
		"one path":  func(_, _ object) {},
		"two paths": func(_, tool object) { paths(tool, open+"/a.md, "+open+"/b.md") },
	} {
		if _, reason := session.decidePermission(request(change)); reason != "" {
			t.Errorf("%s: refused: %s", name, reason)
		}
	}

	for name, change := range map[string]func(params, tool object){
		"another session":    func(params, _ object) { params["sessionId"] = "session-2" },
		"no session":         func(params, _ object) { delete(params, "sessionId") },
		"no tool call ID":    func(_, tool object) { tool["toolCallId"] = "" },
		"wrong type":         func(_, tool object) { tool["rawInput"] = "text" },
		"path of two types":  func(_, tool object) { tool["rawInput"] = object{"path": []string{open}} },
		"no option to allow": func(params, _ object) { params["options"] = []object{{"optionId": "no", "kind": "reject_once"}} },
		"only always":        func(params, _ object) { params["options"] = []object{{"optionId": "always", "kind": "allow_always"}} },
		"option twice": func(params, _ object) {
			params["options"] = []object{{"optionId": "a", "kind": "allow_once"}, {"optionId": "b", "kind": "allow_once"}}
		},
		"option without ID": func(params, _ object) {
			params["options"] = []object{{"optionId": "once", "kind": "allow_once"}, {"optionId": "", "kind": "reject_once"}}
		},
		"one ID for two options": func(params, _ object) {
			params["options"] = []object{{"optionId": "a", "kind": "allow_once"}, {"optionId": "a", "kind": "allow_always"}}
		},
		"no locations":        func(_, tool object) { delete(tool, "locations") },
		"another location":    func(_, tool object) { tool["locations"] = []object{{"path": "/etc/passwd"}} },
		"further location":    func(_, tool object) { tool["locations"] = []object{{"path": open + "/a.md"}, {"path": "/etc/passwd"}} },
		"location with more":  func(_, tool object) { tool["locations"] = []object{{"path": open + "/a.md", "line": "1"}} },
		"command in the same": func(_, tool object) { tool["rawInput"] = object{"path": open + "/a.md", "command": "rm"} },
		"further field":       func(_, tool object) { tool["content"] = []string{} },
		"another state":       func(_, tool object) { tool["status"] = "completed" },
	} {
		if _, reason := session.decidePermission(request(change)); reason == "" {
			t.Errorf("%s: allowed", name)
		}
	}
	if _, reason := session.decidePermission(json.RawMessage(`{"sessionId":`)); reason == "" {
		t.Error("a broken request was allowed")
	}
}

func TestDevNullWithCopilotsClosingParentheses(t *testing.T) {
	session, _, request := permissionFixture(t)
	for _, test := range []struct {
		path    string
		allowed bool
	}{
		{"/dev/null)", true},
		{"/dev/null)))", true},
		{"/etc/passwd)", false},
		{"/dev/null/x)", false},
		{"/dev/null)x", false},
		{"/tmp/a)", false},
		{"/dev/null", false},
	} {
		t.Run(test.path, func(t *testing.T) {
			if allowed := session.readablePaths(test.path); allowed != test.allowed {
				t.Errorf("readablePaths(%q) = %v, want %v", test.path, allowed, test.allowed)
			}
			params := request(func(_, tool object) {
				tool["rawInput"], tool["locations"] = object{"path": test.path}, []object{{"path": test.path}}
			})
			_, reason := session.decidePermission(params)
			if allowed := reason == ""; allowed != test.allowed {
				t.Errorf("permission for %q refused with %q, want allowed %v", test.path, reason, test.allowed)
			}
		})
	}
}

// A list of paths can be the name of one file as well. Here "first, " is a
// link out of the open directory, so the one file lies outside.
func TestListOfPathsIsRefusedWhenItNamesOneUnreadableFile(t *testing.T) {
	session, open, _ := permissionFixture(t)
	outside := canonical(t, t.TempDir())
	if err := os.MkdirAll(outside+open, 0o700); err != nil {
		t.Fatal(err)
	}
	list := open + "/first, " + open + "/second"
	if !session.readablePaths(list) {
		t.Fatal("two readable paths were refused")
	}
	if err := os.Symlink(outside, open+"/first, "); err != nil {
		t.Fatal(err)
	}
	if session.readablePaths(list) {
		t.Error("the list was allowed although it names a file outside")
	}

	// The measured request also names paths of two directories, whose names
	// together lead nowhere.
	other := canonical(t, t.TempDir())
	session.policy.ReadonlyPaths = append(session.policy.ReadonlyPaths, other)
	if !session.readablePaths(open + ", " + other) {
		t.Error("two readable directories were refused")
	}
	if session.readablePaths(open + "/a, " + outside) {
		t.Error("a list with an unreadable path was allowed")
	}
}

// "cd DIRECTORY && cat commits.txt committed.patch" names the directory and
// then the plain names (measured on December 14, 2026).
func TestPlainNamesAreReadInTheListedDirectory(t *testing.T) {
	session, open, _ := permissionFixture(t)
	session.checkout = open
	parent, outside := canonical(t, t.TempDir()), canonical(t, t.TempDir())
	review := parent + "/review"
	if err := os.Mkdir(review, 0o700); err != nil {
		t.Fatal(err)
	}
	session.policy.ReadonlyPaths = append(session.policy.ReadonlyPaths, review)
	for path, target := range map[string]string{review + "/link": outside, open + "/checkout-link": outside} {
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}

	if list := review + ", commits.txt, committed.patch"; !session.readablePaths(list) {
		t.Errorf("%q was refused", list)
	}
	for _, list := range []string{
		"commits.txt",
		"commits.txt, committed.patch",
		outside + ", commits.txt",
		review + ", " + outside + ", commits.txt",
		review + ", ../other",
		review + ", sub/../../other",
		review + ", ~/.ssh/config",
		review + ", $HOME/file",
		review + ", link/file",
		review + ", lin*",
		review + ", lin?",
		review + ", {link,a}/file",
		review + ", checkout-link/file",
		review + ", ",
	} {
		if session.readablePaths(list) {
			t.Errorf("%q was allowed", list)
		}
	}

	// The directory's name holds a comma, and its file leads outside.
	if err := os.Mkdir(review+", two", 0o700); err != nil {
		t.Fatal(err)
	}
	session.policy.ReadonlyPaths = append(session.policy.ReadonlyPaths, review+", two")
	if err := os.Symlink(outside, review+", two/report"); err != nil {
		t.Fatal(err)
	}
	if session.readablePaths(review + ", two, report") {
		t.Error("a link in a directory with a comma in its name was allowed")
	}

	if err := os.Symlink(outside, review+", commits.txt"); err != nil {
		t.Fatal(err)
	}
	if session.readablePaths(review + ", commits.txt") {
		t.Error("the list was allowed although it names a file beside the directory")
	}
}

// Any neighbors in the list can be one name, not only all of them.
func TestListOfPathsIsCheckedInEveryGrouping(t *testing.T) {
	session, open, _ := permissionFixture(t)
	outside := canonical(t, t.TempDir())
	if err := os.MkdirAll(outside+open, 0o700); err != nil {
		t.Fatal(err)
	}
	list := open + "/first, " + open + "/second, " + open + "/third"
	if !session.readablePaths(list) {
		t.Fatal("three readable paths were refused")
	}
	if err := os.Symlink(outside, open+"/second, "); err != nil {
		t.Fatal(err)
	}
	for _, wider := range []string{list, list + ", " + open + "/fourth"} {
		if session.readablePaths(wider) {
			t.Errorf("%q was allowed although two of its parts name a file outside", wider)
		}
	}

	parts := slices.Repeat([]string{open + "/file"}, maxListedPaths)
	if !session.readablePaths(strings.Join(parts, ", ")) {
		t.Errorf("%d readable paths were refused", len(parts))
	}
	if session.readablePaths(strings.Join(append(parts, open+"/file"), ", ")) {
		t.Error("a longer list was allowed")
	}
}

func TestRequestedPathIsResolvedAsTheFileSystemDoes(t *testing.T) {
	session, open, request := permissionFixture(t)
	outside := canonical(t, t.TempDir())
	if err := os.MkdirAll(filepath.Join(outside, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(open, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		"out": outside, "deep": outside + "/sub", "nowhere": outside + "/missing", "loop": open + "/loop", "inside": open + "/file",
	} {
		if err := os.Symlink(target, filepath.Join(open, link)); err != nil {
			t.Fatal(err)
		}
	}

	for path, allowed := range map[string]bool{
		open + "/file":            true,
		open + "/inside":          true,
		open + "/new/later.md":    true,
		open + "/out/o.md":        false,
		open + "/nowhere":         false,
		open + "/nowhere/o.md":    false,
		open + "/loop":            false,
		open + "/file/below":      false,
		open + "/../" + "x":       false,
		open + "/sub/../file":     false,
		open + "/deep/../file":    false,
		"file":                    false,
		"":                        false,
		open + "/file, ":          false,
		open + "/file, relative":  false,
		open + "/file," + outside: true, // One odd name below the open directory.
	} {
		params := request(func(_, tool object) {
			tool["rawInput"], tool["locations"] = object{"path": path}, []object{{"path": path}}
		})
		if _, reason := session.decidePermission(params); (reason == "") != allowed {
			t.Errorf("%q: refused with %q, want allowed %v", path, reason, allowed)
		}
	}
}
