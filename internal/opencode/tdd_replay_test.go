//go:build darwin

package opencode

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// tddSample is the Maven sample of integration/maven_host_sandbox_test.go
// before the writer's change: JUnit 5, Mockito with an inline mock of a
// final class, and no Greeter yet.
var tddSample = map[string]string{
	"pom.xml": `<?xml version="1.0" encoding="UTF-8"?>
<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <groupId>example</groupId>
  <artifactId>sample</artifactId>
  <version>1.0</version>
  <properties>
    <maven.compiler.release>21</maven.compiler.release>
    <project.build.sourceEncoding>UTF-8</project.build.sourceEncoding>
  </properties>
  <dependencies>
    <dependency>
      <groupId>org.junit.jupiter</groupId>
      <artifactId>junit-jupiter</artifactId>
      <version>5.12.2</version>
      <scope>test</scope>
    </dependency>
    <dependency>
      <groupId>org.mockito</groupId>
      <artifactId>mockito-core</artifactId>
      <version>5.23.0</version>
      <scope>test</scope>
    </dependency>
  </dependencies>
  <build>
    <plugins>
      <plugin>
        <artifactId>maven-surefire-plugin</artifactId>
        <version>3.5.3</version>
      </plugin>
    </plugins>
  </build>
</project>
`,
	"src/main/java/sample/Clock.java": `package sample;

public final class Clock {
    public int hour() {
        return java.time.LocalTime.now().getHour();
    }
}
`,
}

const greeterTest = `package sample;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.when;

import org.junit.jupiter.api.Test;

class GreeterTest {
    @Test
    void greetsInTheMorning() {
        Clock clock = mock(Clock.class);
        when(clock.hour()).thenReturn(9);
        assertEquals("Good morning", new Greeter().greeting(clock));
    }
}
`

const greeter = `package sample;

public final class Greeter {
    public String greeting(Clock clock) {
        return clock.hour() < 12 ? "Good morning" : "Hello";
    }
}
`

// tddStep is one shell call of a TDD writer, as OpenCode sends it, or a
// file the writer edits with its edit tool before the next call.
type tddStep struct {
	command string
	timeout int
	// wantFailure marks the red run.
	wantFailure bool
	edit        map[string]string
}

// A test-driven OpenCode writer in a Maven project needs at most one grant:
// its reads, mkdir and test runs, alone, joined with reads and with a
// timeout, run without asking (ticket 03, with ticket 04 for Maven). The
// command strings are those of the work day's feedback (mvn test, mvn -q
// test with output filters, grep, mkdir) in the forms models send them. It
// skips without mvn or when the Maven repository lacks the sample's
// artifacts; prime it outside any sandbox with mvn dependency:go-offline
// test in a copy of the sample.
func TestTDDWriterInAMavenProjectNeedsAtMostOneGrant(t *testing.T) {
	if testing.Short() {
		t.Skip("the Maven runs take half a minute")
	}
	if _, err := exec.LookPath("mvn"); err != nil {
		t.Skip("no mvn")
	}
	primed := t.TempDir()
	writeFiles(t, primed, tddSample)
	writeFiles(t, primed, map[string]string{"src/test/java/sample/GreeterTest.java": greeterTest, "src/main/java/sample/Greeter.java": greeter})
	check := exec.Command("mvn", "--offline", "--quiet", "-Daether.syncContext.named.factory=rwlock-local", "test")
	check.Dir = primed
	if output, err := check.CombinedOutput(); err != nil {
		t.Skipf("the sample does not build offline outside the sandbox; prime the Maven repository first: %v\n%s", err, output)
	}

	f := newACPFixture(t)
	f.withHostSandbox(t)
	writeFiles(t, f.checkout, tddSample)
	steps := []tddStep{
		{command: "ls -la"},
		{command: "cat pom.xml"},
		{command: "find src -name '*.java'"},
		{command: "mkdir -p src/test/java/sample"},
		{edit: map[string]string{"src/test/java/sample/GreeterTest.java": greeterTest}},
		{command: "mvn -q test", timeout: 300000, wantFailure: true},
		{command: "grep -rn Greeter src"},
		{edit: map[string]string{"src/main/java/sample/Greeter.java": greeter}},
		{command: "cd " + f.checkout + " && mvn -q test 2>&1 | tail -40", timeout: 300000},
		{command: "mvn test -Dtest=GreeterTest"},
		{command: "mvn test 2>&1 | grep -E 'Tests run|FAIL|ERROR'", timeout: 180000},
		{command: "grep -rn Greeter src", timeout: 120000},
	}

	var grants []sandbox.Pattern
	asked, offered := 0, 0
	for index, step := range steps {
		if step.edit != nil {
			writeFiles(t, f.checkout, step.edit)
			continue
		}
		id := fmt.Sprintf("call-%d", index)
		input := map[string]any{"command": step.command, "workdir": f.checkout, "description": "TDD step"}
		if step.timeout != 0 {
			input["timeout"] = step.timeout
		}
		before := len(f.operations)
		f.askCall(t, 10+index, id, step.command, input)
		f.finishHostRuns(t)

		for _, operation := range f.operations[before:] {
			covered := false
			for _, grant := range grants {
				covered = covered || operation.Invocation != nil && grant.Matches(*operation.Invocation)
			}
			if covered {
				continue
			}
			asked++
			t.Logf("%q asked: grant %q, no grant %q, denials %q", step.command, operation.Grant, operation.NoGrant, operation.Denials)
			if operation.Invocation != nil {
				offered++
				grants = append(grants, operation.Invocation.Pattern())
			}
		}
		if result, ran := f.turn.hostResult(id); ran {
			if failed := result.exit != 0; failed != step.wantFailure {
				t.Errorf("%q exited with %d in the host sandbox:\n%s", step.command, result.exit, result.output)
			}
		}
	}

	if offered > 1 || asked > offered {
		t.Fatalf("the TDD run asked %d times and offered %d grants, want at most one grant and nothing else", asked, offered)
	}
}

// askCall is ask with a tool call ID of its own, as OpenCode gives every
// call of a turn.
func (f *acpFixture) askCall(t *testing.T, request int, id, command string, input map[string]any) {
	t.Helper()
	call := func(status string) string {
		data, err := json.Marshal(map[string]any{
			"toolCallId": id, "title": command, "name": "shell", "kind": "execute", "status": status, "rawInput": input,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	f.handle(t, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":`+
		strings.Replace(call("in_progress"), "{", `{"sessionUpdate":"tool_call_update",`, 1)+`}}`)
	f.handle(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"session/request_permission","params":{"sessionId":"session-1","toolCall":%s,`+
		`"options":[{"kind":"allow_once","optionId":"once"},{"kind":"reject_once","optionId":"reject"}]}}`, request, call("pending")))
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for path, contents := range files {
		full := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}
}
