package sandboxtest

import (
	"os"
	"path/filepath"
	"testing"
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

// WriteMavenSample writes the sample into dir.
func WriteMavenSample(t testing.TB, dir string) {
	t.Helper()
	for path, contents := range mavenSample {
		full := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}
}
