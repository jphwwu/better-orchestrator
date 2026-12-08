//go:build darwin

package integration

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

// mavenSample is a plain Maven project with JUnit 5 and a Mockito inline mock
// of a final class, which makes Mockito attach Byte Buddy's agent to its own
// test JVM.
var mavenSample = map[string]string{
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
	"src/test/java/sample/GreeterTest.java": `package sample;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.when;

import org.junit.jupiter.api.Test;

class GreeterTest {
    @Test
    void greetsInTheMorning() {
        Clock clock = mock(Clock.class);
        when(clock.hour()).thenReturn(9);
        assertEquals("Good morning", clock.hour() < 12 ? "Good morning" : "Hello");
    }
}
`,
}

// A writer's mvn test runs in the host sandbox without extra environment
// variables and leaves the user's Maven repository as it was. It skips
// without mvn or when the repository lacks the sample's artifacts; prime it
// outside any sandbox with mvn dependency:go-offline test in a copy of the
// sample.
func TestMavenTestRunsInTheHostSandbox(t *testing.T) {
	if testing.Short() {
		t.Skip("mvn test takes half a minute")
	}
	if _, err := exec.LookPath("mvn"); err != nil {
		t.Skip("no mvn")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	repository := filepath.Join(home, ".m2", "repository")

	// Offline and with in-JVM locks, as in the host sandbox, so this check
	// writes nothing into the repository either.
	primed := writeMavenSample(t)
	check := exec.Command("mvn", "--offline", "--quiet", "-Daether.syncContext.named.factory=rwlock-local", "test")
	check.Dir = primed
	if output, err := check.CombinedOutput(); err != nil {
		t.Skipf("the sample does not build offline outside the sandbox; prime the Maven repository first: %v\n%s", err, lastLines(string(output), 20))
	}

	// Better Orchestrator takes the settings from HOME; a test home links the
	// real repository and holds settings with a mirror and a server password.
	// Maven itself takes the repository from user.home, the real one, and the
	// settings only from the sanitized copy; a copy it cannot parse fails the
	// build.
	testHome := sandboxtest.HostTempDir(t)
	if err := os.Mkdir(filepath.Join(testHome, ".m2"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repository, filepath.Join(testHome, ".m2", "repository")); err != nil {
		t.Fatal(err)
	}
	const secret = "fixture-secret-token"
	settings := `<settings xmlns="http://maven.apache.org/SETTINGS/1.2.0">
  <servers><server><id>central</id><username>me</username><password>` + secret + `</password></server></servers>
  <mirrors><mirror><id>central</id><mirrorOf>central</mirrorOf><url>https://repo.maven.apache.org/maven2</url></mirror></mirrors>
</settings>
`
	if err := os.WriteFile(filepath.Join(testHome, ".m2", "settings.xml"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", testHome)

	before := directoryState(t, repository)
	worktree := writeMavenSample(t)
	dirs, err := sandbox.NewHostDirs(sandboxtest.HostTempDir(t), "host-")
	if err != nil {
		t.Fatal(err)
	}
	command := dirs.Command("mvn test", worktree)
	command.Timeout = 5 * time.Minute

	run, err := sandbox.RunCommand(context.Background(), command)
	if err != nil {
		t.Fatal(err)
	}

	if run.ExitCode != 0 || !strings.Contains(run.Stdout, "Tests run: 1, Failures: 0, Errors: 0") {
		t.Fatalf("exit code %d\n%s\n%s", run.ExitCode, lastLines(run.Stdout, 60), run.Stderr)
	}
	// The profile allows the global preferences in HOME, the test home, while
	// the JVM looks for them in the real one.
	for _, denial := range run.Denials {
		preferences := strings.HasPrefix(denial.Target, filepath.Join(home, "Library", "Preferences")+"/") ||
			denial.Target == filepath.Join(home, ".CFUserTextEncoding")
		if !preferences {
			t.Errorf("mvn test hit the denial %v", denial)
		}
	}
	if strings.Contains(run.Stdout+run.Stderr, secret) {
		t.Errorf("the server password reached the output")
	}
	after := directoryState(t, repository)
	if !maps.Equal(before, after) {
		for path, state := range after {
			if before[path] != state {
				t.Errorf("the run changed %s", path)
			}
		}
		for path := range before {
			if _, ok := after[path]; !ok {
				t.Errorf("the run removed %s", path)
			}
		}
	}
}

// writeMavenSample writes the sample into a new directory outside the user's
// temporary directory, which the host sandbox hides.
func writeMavenSample(t *testing.T) string {
	t.Helper()
	dir := sandboxtest.HostTempDir(t)
	for path, contents := range mavenSample {
		full := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// directoryState records size, mode and modification time of everything
// below dir.
func directoryState(t *testing.T, dir string) map[string]string {
	t.Helper()
	state := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		state[path] = fmt.Sprintf("%d %v %d", info.Size(), info.Mode(), info.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func lastLines(text string, count int) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-count):], "\n")
}
