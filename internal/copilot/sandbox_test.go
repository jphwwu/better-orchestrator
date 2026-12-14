package copilot

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/copilotquota"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func canonical(t *testing.T, path string) string {
	t.Helper()
	resolved, err := sandbox.CanonicalPath(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// startPolicy is the file access in the settings.json a fake process started
// with.
func startPolicy(t *testing.T, start logEntry) filesystemPolicy {
	t.Helper()
	var settings struct {
		Sandbox *sandboxSettings `json:"sandbox"`
	}
	if err := json.Unmarshal([]byte(start.Settings), &settings); err != nil || settings.Sandbox == nil || !settings.Sandbox.Enabled {
		t.Fatalf("settings at start = %q, %v; want an enabled sandbox", start.Settings, err)
	}
	return settings.Sandbox.UserPolicy.Filesystem
}

func TestEveryCopilotStartCarriesTheSandboxAndItsPolicy(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor("gpt-6.2-sol")
	d.ReadDirectories = []string{t.TempDir()}
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	id := session.(*Session).ID()
	session.Close()

	// The policy is written again for a restored session, whatever the
	// file holds by then.
	if err := os.WriteFile(filepath.Join(f.home, settingsFile), []byte(`{"sandbox":{"enabled":false},"env":{"TMPDIR":"/tmp"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	d.ResumeSessionID = id
	if session, _, err = f.open(d, ""); err != nil {
		t.Fatal(err)
	}
	if !session.(*Session).resumed {
		t.Fatal("the session was not restored")
	}
	session.Close()

	backend := Backend{Scratch: filepath.Join(t.TempDir(), "scratch")}
	if _, err := backend.Models(t.Context()); err != nil {
		t.Fatal(err)
	}
	otherState := t.TempDir()
	if err := backend.ValidateModel(t.Context(), f.checkout, []string{otherState}, worker.ModelSettings{Model: "gpt-6.2-sol"}); err != nil {
		t.Fatal(err)
	}

	starts := f.starts()
	if len(starts) != 4 {
		t.Fatalf("starts = %d, want the new, the restored and two throwaway sessions", len(starts))
	}
	if files := startPolicy(t, starts[3]); !slices.Contains(files.DeniedPaths, canonical(t, otherState)) {
		t.Errorf("the model check does not deny its caller's state directory: %v", files.DeniedPaths)
	}
	for i, start := range starts {
		if !slices.Contains(start.Args, "--sandbox") {
			t.Errorf("start %d: arguments = %v", i, start.Args)
		}
		files := startPolicy(t, start)
		if strings.Contains(start.Settings, `"env"`) {
			t.Errorf("start %d keeps the variables of the old settings: %s", i, start.Settings)
		}
		temp := files.ReadwritePaths[0]
		if filepath.Base(temp) != "tmp" || !strings.HasPrefix(filepath.Base(filepath.Dir(temp)), sandbox.RuntimeDirectoryPrefix+"copilot-") {
			t.Errorf("start %d: the temporary directory is not the first of %v", i, files.ReadwritePaths)
		}
		if goruntime.GOOS == "darwin" && len(temp) > sandbox.MaxHostTempPath {
			t.Errorf("start %d: %s is too long for a JVM's attach socket", i, temp)
		}
		if cache := canonical(t, start.Home) + "/commands/cache"; i < 2 && !files.writable(cache+"/x") {
			t.Errorf("start %d: %s is not writable: %+v", i, cache, files)
		}
		if checkout := canonical(t, f.checkout); i != 2 && (!slices.Contains(files.ReadonlyPaths, checkout) || files.writable(checkout)) {
			t.Errorf("start %d: the checkout is not read-only: %+v", i, files)
		}
		if path := canonical(t, d.ReadDirectories[0]); slices.Contains(files.ReadonlyPaths, path) != (i < 2) {
			t.Errorf("start %d: read path granted = %v", i, i >= 2)
		}
	}
}

func TestCopilotThatIgnoresItsSettingsFailsTheOpenBeforeAnyTask(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor("gpt-6.2-sol")
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	d.ResumeSessionID = session.(*Session).ID()
	session.Close()

	copilottest.Set(t, copilottest.ScenarioVariable, copilottest.IgnoreSettings)
	for name, resume := range map[string]string{"new session": "", "restored session": d.ResumeSessionID} {
		d.ResumeSessionID = resume
		if _, _, err := f.open(d, ""); err == nil || !strings.Contains(err.Error(), "does not apply the worker's sandbox policy") {
			t.Errorf("%s: open = %v, want a refusal", name, err)
		}
	}
	backend := Backend{Scratch: filepath.Join(t.TempDir(), "scratch")}
	if _, err := backend.Models(t.Context()); err == nil {
		t.Error("the model list ran without the sandbox policy")
	}
	if prompts := f.prompts(); len(prompts) != 0 {
		t.Errorf("Copilot took prompts without its policy: %q", prompts)
	}
	for _, start := range f.starts() {
		if processExists(start.PID) {
			t.Errorf("Copilot process %d still runs", start.PID)
		}
	}
}

func TestPathTheSandboxCannotExpressFailsTheOpenBeforeCopilotStarts(t *testing.T) {
	f := newFixture(t)
	f.checkout = filepath.Join(t.TempDir(), "price $HOME")
	if err := os.Mkdir(f.checkout, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.open(f.descriptor("gpt-6.2-sol"), ""); err == nil || !strings.Contains(err.Error(), "price $HOME") {
		t.Fatalf("open = %v, want a refusal that names the path", err)
	}
	if _, err := os.Stat(f.log); err == nil {
		t.Fatal("Copilot started without a valid policy")
	}
}

// measuredReport is what Copilot CLI 1.0.125 printed on December 14, 2026,
// for a writer's restored session, with shorter paths.
const measuredReport = "Effective sandbox policy for /s/wt/a\n" +
	"  Execution OS: macOS\n\n" +
	"\x1b[1mConfigured filesystem (session configuration):\x1b[22m\n  All OSes (common):\n    Read-only paths (2):\n      /opt/homebrew\n      /r/.git\n" +
	"    Read-write paths (2):\n      /s/home/commands/tmp\n      /s/wt/a\n    Denied paths (1):\n      /h/.ssh\n\n" +
	"\x1b[1mEffective configured paths:\x1b[22m\n  Read-only paths (2):\n    /r/.git\n    /s/wt/a/.claude/settings.json\n  Read-write paths (1):\n    /s/wt/a\n" +
	"  Denied paths (4):\n    /h/.ssh\n    /s/wt/a/.claude/settings.local.json\n    /s/wt/a/.github/copilot/settings.json\n    /s/wt/a/.github/copilot/settings.local.json\n\n" +
	"\x1b[1mSystem:\x1b[22m\n  Read-only paths (3):\n    /bin\n    /opt/homebrew\n    /usr/lib\n  Read-write paths (1):\n    /s/home/commands/tmp\n\n" +
	"\x1b[1mCurrent session:\x1b[22m\n  Read-only paths (1):\n    /s/home/session-state/1/events.jsonl\n" +
	"  Read-write paths (2):\n    /s/home/session-state/1/files\n    /s/home/session-state/1/research\n\n" +
	"\x1b[1mCopilot home:\x1b[22m\n  Read-only paths (1):\n    /s/home/logs\n\n" +
	"\x1b[1mPersonal skill roots:\x1b[22m\n  Read-only paths (1):\n    /h/builtin\n\n" +
	"\x1b[1mDev tools:\x1b[22m\n  Not granted.\n\n" +
	"\x1b[1mNetwork:\x1b[22m\n  Outbound: blocked\n  Local network: blocked\n\n" +
	"\x1b[1mCapabilities:\x1b[22m\n  Allow sandbox bypass: no\n  Sandbox MCP servers: not sandboxed\n  Sandbox LSP servers: sandboxed\n" +
	"  Sandbox extensions: sandboxed\n  Authenticate git (sandbox setting): off\n  Authenticate gh (sandbox setting): off\n" +
	"  Allow keychain access: off\n  Denial capture: off\n\n" +
	"\x1b[1mNotes:\x1b[22m\n  - sandbox: developer tool access is off, so the tool directories (PATH entries and toolchain env locations such as " +
	"CARGO_HOME/GOROOT/VIRTUAL_ENV) and the user-profile tool directories were not granted; grant the ones a command needs in the sandbox policy\n\n" +
	"\x1b[1mAuthentication:\x1b[22m\n  GitHub credentials for gh: none\n"

// reportedPolicy is the policy measuredReport shows.
func reportedPolicy() expectedPolicy {
	return expectedPolicy{
		checkout: "/s/wt/a", temp: "/s/home/commands/tmp", session: "/s/home/session-state/1", logs: "/s/home/logs", skills: "/h/builtin",
		policy: filesystemPolicy{
			ReadwritePaths: []string{"/s/home/commands/tmp", "/s/wt/a"}, ReadonlyPaths: []string{"/r/.git", "/opt/homebrew"}, DeniedPaths: []string{"/h/.ssh"},
		},
		repositorySettings: []string{
			"/s/wt/a/.claude/settings.json", "/s/wt/a/.claude/settings.local.json", "/s/wt/a/.github/copilot/settings.json", "/s/wt/a/.github/copilot/settings.local.json",
		},
	}
}

func checkReport(text string) error {
	report, err := parsePolicyReport(text)
	if err != nil {
		return err
	}
	return reportedPolicy().check(report)
}

func TestMeasuredPolicyReportIsAccepted(t *testing.T) {
	if err := checkReport(measuredReport); err != nil {
		t.Fatalf("the measured report was refused: %v", err)
	}
	// A new session has no events, and other Macs lack some directories.
	for _, change := range [][2]string{
		{"  Read-only paths (1):\n    /s/home/session-state/1/events.jsonl\n", ""},
		{"Read-only paths (3):\n    /bin", "Read-only paths (4):\n    /Applications/Xcode.app\n    /bin"},
	} {
		if err := checkReport(changedReport(t, change)); err != nil {
			t.Errorf("%q: %v", change[1], err)
		}
	}
}

// The policy of a worker with MCP servers denies its logs and session files,
// and Copilot then leaves out the sections that would list them (measured).
func TestPolicyReportMayLackOnlySectionsTheWrittenPolicyCloses(t *testing.T) {
	const (
		session = "\x1b[1mCurrent session:\x1b[22m\n  Read-only paths (1):\n    /s/home/session-state/1/events.jsonl\n" +
			"  Read-write paths (2):\n    /s/home/session-state/1/files\n    /s/home/session-state/1/research\n\n"
		home = "\x1b[1mCopilot home:\x1b[22m\n  Read-only paths (1):\n    /s/home/logs\n\n"
	)
	for section, closing := range map[string]string{session: "/s/home/session-state", home: "/s/home/logs"} {
		changed := changedReport(t, [2]string{section, ""})
		if checkReport(changed) == nil {
			t.Errorf("a report without %q was accepted although the policy opens it", section)
		}
		for _, change := range [][2]string{
			{"    Denied paths (1):\n      /h/.ssh\n", "    Denied paths (2):\n      /h/.ssh\n      " + closing + "\n"},
			{"  Denied paths (4):\n    /h/.ssh\n", "  Denied paths (5):\n    /h/.ssh\n    " + closing + "\n"},
		} {
			if !strings.Contains(changed, change[0]) {
				t.Fatalf("%q changes nothing", change[0])
			}
			changed = strings.Replace(changed, change[0], change[1], 1)
		}
		report, err := parsePolicyReport(changed)
		if err != nil {
			t.Fatal(err)
		}
		expected := reportedPolicy()
		expected.policy.DeniedPaths = append(expected.policy.DeniedPaths, closing)
		if err := expected.check(report); err != nil {
			t.Errorf("a report without the closed %q was refused: %v", section, err)
		}
		if section == home {
			// Imported skills stay readable, so the section has to list them.
			expected.importedSkills = "/s/home/skills"
			if expected.check(report) == nil {
				t.Error("a report without the home was accepted although the worker has skills")
			}
		}
	}
}

func TestPolicyReportMayNoteOnlyPathsTheWrittenPolicyCloses(t *testing.T) {
	const ignored = `  - inherited read-only path "/s/home/session-state/1/events.jsonl" is at or below denied path "/s/home/session-state"; ignoring it.` + "\n"
	const withheld = `  - sandbox: the session files path "/s/home/session-state/1/files" is covered by a denied path in the sandbox policy, so it was not granted read-write.` + "\n"
	closing := reportedPolicy()
	closing.policy.DeniedPaths = []string{"/s/home/session-state"}
	closed := closing.closedNotes()
	for _, note := range []string{ignored, withheld} {
		if !slices.Contains(closed, strings.TrimSpace(note)) {
			t.Errorf("the measured note %q is not expected, only %q", note, closed)
		}
		if checkReport(changedReport(t, [2]string{"\x1b[1mNotes:\x1b[22m\n", "\x1b[1mNotes:\x1b[22m\n" + note})) == nil {
			t.Errorf("the note %q was accepted although the policy closes nothing", note)
		}
	}
}

func TestPolicyReportMayListOnlyImportedSkillsOfTheHome(t *testing.T) {
	report, err := parsePolicyReport(changedReport(t, [2]string{"Read-only paths (1):\n    /s/home/logs", "Read-only paths (2):\n    /s/home/logs\n    /s/home/skills"}))
	if err != nil {
		t.Fatal(err)
	}
	expected := reportedPolicy()
	if expected.check(report) == nil {
		t.Error("skills nobody imported were accepted")
	}
	expected.importedSkills = "/s/home/skills"
	if err := expected.check(report); err != nil {
		t.Errorf("the imported skills were refused: %v", err)
	}
}

func changedReport(t *testing.T, change [2]string) string {
	t.Helper()
	changed := strings.Replace(measuredReport, change[0], change[1], 1)
	if changed == measuredReport {
		t.Fatalf("%q changes nothing", change[0])
	}
	return changed
}

// Every report here keeps the counts and the layout right, so the comparison
// of the sections has to find the difference.
func TestPolicyReportWithOtherAccessThanWrittenIsRefused(t *testing.T) {
	const session = "Read-write paths (2):\n    /s/home/session-state/1/files\n    /s/home/session-state/1/research"
	for name, change := range map[string][2]string{
		"additional read in effect":       {"Read-only paths (2):\n    /r/.git", "Read-only paths (3):\n    /Users/Shared\n    /r/.git"},
		"additional read in the settings": {"Read-only paths (2):\n      /opt", "Read-only paths (3):\n      /Users/Shared\n      /opt"},
		"additional write":                {"Read-write paths (1):\n    /s/wt/a", "Read-write paths (2):\n    /s/wt/a\n    /s/wt/b"},
		"additional system read":          {"Read-only paths (3):\n    /bin", "Read-only paths (4):\n    /Users\n    /bin"},
		"additional system write":         {"Read-write paths (1):\n    /s/home/commands/tmp", "Read-write paths (2):\n    /private/tmp\n    /s/home/commands/tmp"},
		"another temporary directory":     {"Read-write paths (1):\n    /s/home/commands/tmp", "Read-write paths (1):\n    /private/tmp"},
		"another session":                 {session, strings.ReplaceAll(session, "state/1", "state/2")},
		"every session":                   {session, "Read-write paths (1):\n    /s/home/session-state"},
		"writable home":                   {session, "Read-write paths (1):\n    /s/home"},
		"readable home":                   {"Read-only paths (1):\n    /s/home/logs", "Read-only paths (1):\n    /s/home"},
		"writable logs":                   {"Read-only paths (1):\n    /s/home/logs", "Read-write paths (1):\n    /s/home/logs"},
		"other skills":                    {"/h/builtin", "/h/skills"},
		"missing grant":                   {"  Read-write paths (1):\n    /s/wt/a\n", ""},
		"missing read":                    {"Read-only paths (2):\n    /r/.git\n", "Read-only paths (1):\n"},
		"missing denial":                  {"Denied paths (4):\n    /h/.ssh\n", "Denied paths (3):\n"},
		"writable repository settings":    {"Denied paths (4):\n    /h/.ssh\n    /s/wt/a/.claude/settings.local.json\n", "Denied paths (3):\n    /h/.ssh\n"},
		"another checkout":                {"policy for /s/wt/a", "policy for /s/wt/b"},
		"outbound":                        {"Outbound: blocked", "Outbound: allowed"},
		"local network":                   {"Local network: blocked", "Local network: allowed"},
		"bypass":                          {"Allow sandbox bypass: no", "Allow sandbox bypass: yes"},
		"keychain":                        {"Allow keychain access: off", "Allow keychain access: on"},
		"GitHub login for git":            {"Authenticate git (sandbox setting): off", "Authenticate git (sandbox setting): on"},
		"GitHub login for gh":             {"GitHub credentials for gh: none", "GitHub credentials for gh: token"},
		"developer tools":                 {"  Not granted.", "  Read-only paths (1):\n    /Users/me/go/bin"},
	} {
		changed := changedReport(t, change)
		report, err := parsePolicyReport(changed)
		if err != nil {
			t.Errorf("%s: the layout was refused, not the access: %v", name, err)
			continue
		}
		if reportedPolicy().check(report) == nil {
			t.Errorf("%s: the report was accepted", name)
		}
	}
}

func TestPolicyReportWithAnUnknownLayoutIsRefused(t *testing.T) {
	const network = "\x1b[1mNetwork:\x1b[22m\n  Outbound: blocked\n  Local network: blocked\n\n"
	for name, change := range map[string][2]string{
		"count too low":       {"Denied paths (4)", "Denied paths (3)"},
		"count too high":      {"Denied paths (4)", "Denied paths (5)"},
		"count beyond it":     {"Denied paths (4)", "Denied paths (400)"},
		"path twice":          {"    /bin\n    /opt", "    /bin\n    /bin"},
		"list twice":          {"  Read-only paths (2):\n    /r/.git", "  Read-only paths (1):\n    /Users/Shared\n  Read-only paths (2):\n    /r/.git"},
		"unknown line":        {"  Outbound", "  Loopback: allowed\n  Outbound"},
		"fact twice":          {"  Outbound: blocked\n", "  Outbound: blocked\n  Outbound: allowed\n"},
		"missing fact":        {"  Denial capture: off\n", ""},
		"deeper indentation":  {"  Outbound", "      Outbound"},
		"no indentation":      {"  Outbound", "Outbound"},
		"unknown section":     {network, network + "\x1b[1mManaged filesystem floor (locked):\x1b[22m\n  Read-write paths (1):\n    /\n\n"},
		"section twice":       {network, network + network},
		"missing section":     {network, ""},
		"settings per system": {"  All OSes (common):", "  macOS:"},
		"line before":         {"Effective sandbox policy", "!! Learning mode\nEffective sandbox policy"},
		"another system":      {"macOS", "Linux"},
		"line after":          {"gh: none\n", "gh: none\n\nLearning mode is on\n"},
		"relative path":       {"    /h/builtin", "    builtin"},
		"nothing":             {measuredReport, ""},
		"an error":            {measuredReport, "Failed to run /sandbox: Error: Invalid sandbox filesystem readonlyPaths[0]"},
	} {
		if checkReport(changedReport(t, change)) == nil {
			t.Errorf("%s: the report was accepted", name)
		}
	}
}

// A model that takes the question for a task can write any report, so
// nothing but Copilot's own answer counts.
func TestPolicyReportThatCopilotDidNotAnswerItselfFailsTheOpen(t *testing.T) {
	for flag, want := range map[string]string{
		copilottest.WidenedPolicy: copilottest.WidenedPath, copilottest.PolicyFromModel: "model.call_start", copilottest.PolicyWithTool: "tool_call",
		copilottest.PolicyWithPermission: "session/request_permission", copilottest.PolicyWithUsage: "session.usage_checkpoint",
		copilottest.PolicyWithError: "session.error", copilottest.PolicyCutShort: "max_tokens",
		copilottest.PolicyWithTokens: "it used", copilottest.PolicyWithImage: "not text",
	} {
		t.Run(flag, func(t *testing.T) {
			f := newFixture(t, flag)
			if _, _, err := f.open(f.descriptor("gpt-6.2-sol"), ""); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("open = %v, want a refusal that names %s", err, want)
			}
		})
	}
}

func TestPolicyReportMayArriveInPartsAfterAnotherMessage(t *testing.T) {
	f := newFixture(t, copilottest.PolicyInChunks)
	session, _ := f.openWorker(t)
	session.Close()
}

func TestSecondRequestForOneCommandIsRefusedWhateverTheFirstAnswerWas(t *testing.T) {
	f := newFixture(t)
	session, d := f.openWorker(t)
	defer session.Close()
	var seen observed
	_, reply, err := Backend{}.Run(session, seen.request(f, d, copilottest.AskTwiceTask, t.Context()))
	if err != nil || !strings.Contains(reply, readOnlyRefusal) || !strings.Contains(reply, repeatedCommandRefusal) {
		t.Fatalf("reply = %q, %v; want both refusals", reply, err)
	}
	var reasons []string
	for _, update := range seen.tools {
		if update.Status == "declined" {
			reasons = append(reasons, update.Refusal)
		}
	}
	if !slices.Equal(reasons, []string{readOnlyRefusal, repeatedCommandRefusal}) {
		t.Errorf("refused steps = %q", reasons)
	}

	// So does a first request the user allowed: Copilot asks for the same
	// command again to run it outside the sandbox.
	opened := session.(*Session)
	decide := func(id string) string {
		params, _ := json.Marshal(object{
			"sessionId": opened.sessionID,
			"toolCall":  object{"toolCallId": id, "title": "ls", "kind": "execute", "status": "pending", "rawInput": object{"command": "ls", "commands": []string{"ls"}}},
			"options":   []object{{"optionId": "allow_once", "kind": "allow_once"}, {"optionId": "reject_once", "kind": "reject_once"}},
		})
		_, reason := opened.decidePermission(params)
		return reason
	}
	// The test plays the user who overrules the read-only refusal here.
	if first, second := decide("allowed"), decide("allowed"); first != readOnlyRefusal || second != repeatedCommandRefusal {
		t.Errorf("a command asked for twice = %q, then %q", first, second)
	}

	// The ID stays taken in the turns that follow, also for another command.
	if reason := decide("tool-twice"); reason != repeatedCommandRefusal {
		t.Errorf("a later request with the same ID = %q", reason)
	}
}

func TestReadOutsideTheCheckoutIsAllowedWhereTheSandboxOpensIt(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor("gpt-6.2-sol")
	readPath, outside := t.TempDir(), t.TempDir()
	d.ReadDirectories = []string{readPath}
	// A link in the read path leads out of it.
	if err := os.Symlink(outside, filepath.Join(readPath, "link")); err != nil {
		t.Fatal(err)
	}
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	for path, allowed := range map[string]bool{
		readPath + "/spec.md":                                true,
		readPath + "/a.md, " + readPath + "/b.md":            true,
		session.(*Session).policy.ReadwritePaths[0] + "/x":   true,
		outside + "/o.md":                                    false,
		readPath + "/spec.md, " + outside + "/o.md":          false,
		readPath + "/link/o.md":                              false,
		readPath + "/../" + filepath.Base(outside) + "/o.md": false,
		filepath.Dir(readPath):                               false,
		f.home + "/" + settingsFile:                          false,
		"spec.md":                                            false,
	} {
		var seen observed
		_, reply, err := Backend{}.Run(session, seen.request(f, d, copilottest.ReadTask+path, t.Context()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(reply, "Read "+path) != allowed || strings.Contains(reply, "refused access to `"+path+"`") == allowed {
			t.Errorf("%s: reply = %q, want allowed %v", path, reply, allowed)
		}
	}

	// Only the request for a path is answered so, not an edit or a command.
	for _, tool := range []toolUpdate{
		{ToolCallID: "1", Kind: "edit", Title: pathAccessTitle}, {ToolCallID: "2", Kind: "execute", Title: pathAccessTitle}, {ToolCallID: "3", Kind: "read", Title: "Fetch"},
	} {
		tool.RawInput.Path = readPath + "/spec.md"
		params, _ := json.Marshal(object{"toolCall": object{
			"toolCallId": tool.ToolCallID, "title": tool.Title, "kind": tool.Kind, "status": "pending",
			"rawInput": object{"path": tool.RawInput.Path}, "locations": []object{{"path": tool.RawInput.Path}},
		}})
		if session.(*Session).permission(tool, params) == "" {
			t.Errorf("%+v was allowed", tool)
		}
	}
}

func TestWorkerGetsOnlyTheVariablesOnTheList(t *testing.T) {
	f := newFixture(t)
	kept := []string{"HTTPS_PROXY", "NO_PROXY", "SSL_CERT_FILE", "NODE_EXTRA_CA_CERTS", "LANG", "LC_ALL", "DEVELOPER_DIR", "GOPRIVATE"}
	dropped := []string{
		"COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN", "COPILOT_ALLOW_ALL", "SSH_AUTH_SOCK", "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE",
		"GIT_CONFIG_COUNT", "GIT_SSH_COMMAND", "ANTHROPIC_API_KEY", "CLAUDE_CODE_MESSAGING_TOKEN", "AWS_SECRET_ACCESS_KEY", "NODE_OPTIONS", "NPM_TOKEN",
	}
	for _, name := range append(slices.Clone(kept), dropped...) {
		t.Setenv(name, "/fixture")
	}
	session, _, err := f.open(f.descriptor("gpt-6.2-sol"), "")
	if err != nil {
		t.Fatal(err)
	}
	session.Close()

	variables := f.starts()[0].Variables
	for _, name := range append(kept, "PATH", "HOME", "COPILOT_HOME", "TMPDIR", "GIT_CONFIG_GLOBAL") {
		if !slices.Contains(variables, name) {
			t.Errorf("the worker lacks %s", name)
		}
	}
	for _, name := range dropped {
		if slices.Contains(variables, name) {
			t.Errorf("the worker has %s", name)
		}
	}
}

func TestWorkerVariablesPointAtItsPrivateFiles(t *testing.T) {
	t.Setenv("PATH", "/usr/bin")
	t.Setenv("GIT_CONFIG_GLOBAL", "/Users/me/.gitconfig")
	files := privateFiles{temp: "/h/commands/tmp", cache: "/h/commands/cache", gitConfig: "/h/commands/gitconfig"}
	command := exec.Command("/usr/bin/env")
	command.Env = workerEnvironment("/h", files, []string{"GOCACHE=/h/commands/cache/go-build", "TMPDIR=/h/commands/tmp"})
	output, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	for _, want := range []string{
		"PATH=" + sandbox.PathWithDeveloperTools("/usr/bin"), "COPILOT_HOME=/h", "TMPDIR=/h/commands/tmp", "GOCACHE=/h/commands/cache/go-build",
		"GIT_CONFIG_GLOBAL=/h/commands/gitconfig", "COPILOT_DISABLE_LOGIN_SHELL_ENV=1", "NODE_DISABLE_COMPILE_CACHE=1",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("the environment lacks %s: %q", want, lines)
		}
	}
}

// A worker never gets a token, so a token alone is no sign-in for it.
func TestTokenWithoutAStoredLoginIsNoSignInForAWorker(t *testing.T) {
	f := newFixture(t, copilottest.SignedInByToken)
	path, err := binary()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range tokenVariables {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "dummy-value")
			if err := copilotquota.SignedIn(t.Context(), path); err != nil {
				t.Fatalf("the quota's question = %v, want it to keep the token", err)
			}
			err := SignedIn(t.Context(), path)
			if !errors.Is(err, copilotquota.ErrNotSignedIn) || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "dummy-value") {
				t.Fatalf("worker sign-in = %v, want a refusal that names %s", err, name)
			}
		})
	}
	copilottest.Set(t, copilottest.ScenarioVariable, "")
	if err := SignedIn(t.Context(), path); err != nil {
		t.Errorf("stored login = %v", err)
	}

	// The question runs with the environment a worker gets.
	asked := f.starts()
	session, _ := f.openWorker(t)
	session.Close()
	started := f.starts()
	probe, worker := asked[len(asked)-1], started[len(started)-1]
	slices.Sort(probe.Variables)
	slices.Sort(worker.Variables)
	if !slices.Contains(probe.Variables, "COPILOT_DISABLE_LOGIN_SHELL_ENV") || !slices.Equal(probe.Variables, worker.Variables) {
		t.Errorf("the sign-in question has the variables\n%v, a worker\n%v", probe.Variables, worker.Variables)
	}
}

// git runs a git command in directory without the user's configuration.
func git(t *testing.T, directory string, arguments ...string) {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", directory, "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, arguments...)...)
	command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", arguments, err, output)
	}
}

// linkedWorktree creates a repository and a linked worktree of it.
func linkedWorktree(t *testing.T, root string) (repository, worktree string) {
	t.Helper()
	repository, worktree = filepath.Join(root, "repository"), filepath.Join(root, "worktree")
	if err := os.MkdirAll(repository, 0o700); err != nil {
		t.Fatal(err)
	}
	git(t, repository, "init", "-q", "-b", "main")
	git(t, repository, "commit", "-q", "--allow-empty", "-m", "start")
	git(t, repository, "worktree", "add", "-q", "-b", "work", worktree)
	return repository, worktree
}

func TestReadOnlyWorkerInALinkedWorktreeReadsItsGitMetadata(t *testing.T) {
	root := canonical(t, t.TempDir())
	repository, worktree := linkedWorktree(t, root)
	common := filepath.Join(repository, ".git")
	paths, err := gitMetadataPaths(worktree, worker.ReadOnly, sandboxAccess{})
	if want := []string{common, filepath.Join(common, "worktrees", "worktree"), filepath.Join(worktree, ".git")}; err != nil || !slices.Equal(paths, want) {
		t.Fatalf("Git metadata = %v, %v; want %v", paths, err, want)
	}
	if paths, err := gitMetadataPaths(repository, worker.ReadOnly, sandboxAccess{}); err != nil || paths != nil {
		t.Fatalf("Git metadata of a main checkout = %v, %v; want none", paths, err)
	}

	// A pointer Git's records do not confirm opens nothing.
	fake := filepath.Join(root, "fake")
	secret := filepath.Join(root, "secret")
	for _, directory := range []string{fake, secret} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, target := range []string{secret, filepath.Join(common, "worktrees", "worktree")} {
		if err := os.WriteFile(filepath.Join(fake, ".git"), []byte("gitdir: "+target+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if paths, err := gitMetadataPaths(fake, worker.ReadOnly, sandboxAccess{}); err != nil || paths != nil {
			t.Errorf("a pointer at %s opens %v, %v", target, paths, err)
		}
	}

	if _, err := gitMetadataPaths(worktree, worker.Writing, sandboxAccess{}); err == nil {
		t.Error("a writer without recorded Git metadata was accepted")
	}
}
