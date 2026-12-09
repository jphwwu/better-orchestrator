//go:build darwin

package opencode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

// readOnlyCacheFixture is a read-only worker's session with fixture caches
// in a fixture home, outside the user's temporary directory.
func readOnlyCacheFixture(t *testing.T) (*acpFixture, sandboxtest.DependencyCaches) {
	t.Helper()
	f := newACPFixture(t)
	f.turn.approvals = nil
	f.session.private = false
	home := filepath.Join(sandboxtest.HostTempDir(t), "home")
	t.Setenv("HOME", home)
	caches := sandboxtest.NewDependencyCaches(t, home)
	policy := WorkerPolicy{Checkout: f.checkout, DependencyCaches: sandbox.DependencyCaches(nil)}
	f.session.readOnlyScope = shellScope(policy, os.Environ(), t.TempDir())
	return f, caches
}

// A read-only worker lists and prints a member of a jar in the caches and
// runs javap on a class in it; Better Orchestrator runs each in the
// read-only host sandbox and declines OpenCode's own run.
func TestReadOnlyWorkerLooksIntoArchivesInTheDependencyCaches(t *testing.T) {
	for command, want := range map[string]string{
		"unzip -l %s":                              "com/example/Fixture.class",
		"unzip -p %s README.txt":                   sandboxtest.DependencyCacheMarker,
		"javap -cp %s " + sandboxtest.FixtureClass: "public class " + sandboxtest.FixtureClass,
	} {
		t.Run(command, func(t *testing.T) {
			f, caches := readOnlyCacheFixture(t)
			command := strings.Replace(command, "%s", caches.Jar, 1)
			f.ask(t, 4, "execute", "shell", command, shellInputFor(f, command))
			f.finishHostRuns(t)

			if decision := f.reply(t); !strings.Contains(decision, `"optionId":"reject"`) {
				t.Fatalf("decision = %s, want OpenCode's own run declined", decision)
			}
			reports := f.turn.takeToolReports()
			if len(reports) != 1 || !strings.Contains(reports[0], "exit code 0") || !strings.Contains(reports[0], want) {
				t.Fatalf("reports = %q", reports)
			}
		})
	}
}

// Every other command, form and path is refused outright, without asking.
func TestReadOnlyWorkerRunsNothingElse(t *testing.T) {
	f, caches := readOnlyCacheFixture(t)
	for _, command := range []string{
		"ls", "pwd", "cat " + caches.Text, "unzip -o " + caches.Jar + " -d out", "unzip -lo " + caches.Jar,
		"unzip -l " + caches.Jar + " | head", "unzip -p " + caches.Settings[0], "javap -J-version " + caches.Class,
		"unzip -l ~/.m2/repository/com/example/fixture/1.0/fixture-1.0.jar", "sh -c 'unzip -l " + caches.Jar + "'",
	} {
		f.turn.callbackIDs = map[string]bool{}
		f.turn.shellCalls = map[string]approvalCall[shellInput]{}
		f.ask(t, 4, "execute", "shell", command, shellInputFor(f, command))
		f.finishHostRuns(t)
		if decision := f.reply(t); !strings.Contains(decision, `"optionId":"reject"`) {
			t.Errorf("%s: decision = %s", command, decision)
		}
		reports := f.turn.takeToolReports()
		if len(reports) != 1 || !strings.Contains(reports[0], "refused the command without asking") {
			t.Errorf("%s: reports = %q", command, reports)
		}
	}
	if _, err := os.Stat(filepath.Join(f.checkout, "out")); err == nil {
		t.Error("an extraction wrote into the checkout")
	}

	// Without dependency caches a read-only worker keeps having no shell.
	f.session.readOnlyScope = nil
	f.turn.callbackIDs = map[string]bool{}
	f.turn.shellCalls = map[string]approvalCall[shellInput]{}
	command := "unzip -l " + caches.Jar
	f.ask(t, 4, "execute", "shell", command, shellInputFor(f, command))
	if decision := f.reply(t); !strings.Contains(decision, `"optionId":"reject"`) {
		t.Errorf("decision without caches = %s", decision)
	}
}

// The configuration offers a read-only worker the shell only with caches,
// and then only behind the session's own check.
func TestReadOnlyConfigurationOffersTheShellOnlyForTheCaches(t *testing.T) {
	plain := applyWorkerConfig(WorkerPolicy{Checkout: "/repo"}, map[string]json.RawMessage{})
	if !strings.Contains(string(plain["policies"]), `"shell:*"`) {
		t.Errorf("a read-only worker without caches lost the shell denial: %s", plain["policies"])
	}

	config := applyWorkerConfig(WorkerPolicy{Checkout: "/repo", DependencyCaches: []string{"/home/.m2/repository"}}, map[string]json.RawMessage{})
	if strings.Contains(string(config["policies"]), `"shell:*"`) || !strings.Contains(string(config["policies"]), `"edit:*"`) {
		t.Errorf("policies = %s", config["policies"])
	}
	var permissions []restriction
	if err := json.Unmarshal(config["permissions"], &permissions); err != nil {
		t.Fatal(err)
	}
	if effect := openCodeEffect(permissions, "shell", "ls"); effect != "ask" {
		t.Errorf("shell = %s, want ask", effect)
	}
	for _, action := range []string{"edit", "webfetch", "external_directory"} {
		if effect := openCodeEffect(permissions, action, "/home/.m2/settings.xml"); effect != "deny" {
			t.Errorf("%s = %s, want deny", action, effect)
		}
	}
	if !strings.Contains(string(config["agents"]), "Your shell runs only these commands") {
		t.Error("the charter does not name the commands")
	}
}
