//go:build darwin

package sandboxtest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// cacheRead is a command that reads in the caches and a text its output
// must contain.
type cacheRead struct {
	program string
	args    []string
	want    string
}

// AssertReadOnly runs commands under profile and checks that a worker reads
// both caches, lists and prints the archives there with unzip -l and unzip
// -p and reads the class with javap (when a JDK is installed), but cannot
// read the files in denied, such as secrets a link in a cache leads to, and
// writes nothing into the caches, also not by extracting an archive.
func (c DependencyCaches) AssertReadOnly(t *testing.T, profile string, denied []string) {
	t.Helper()
	run := func(program string, args ...string) (string, bool) {
		output, err := exec.Command("/usr/bin/sandbox-exec", append([]string{"-p", profile, program}, args...)...).CombinedOutput()
		return string(output), err == nil
	}

	reads := []cacheRead{
		{"/bin/cat", []string{c.Text}, DependencyCacheMarker},
		{"/usr/bin/unzip", []string{"-l", c.Jar}, "com/example/Fixture.class"},
		{"/usr/bin/unzip", []string{"-p", c.GradleJar, "README.txt"}, DependencyCacheMarker},
	}
	if home, err := exec.Command("/usr/libexec/java_home").Output(); err == nil {
		javap := filepath.Join(strings.TrimSpace(string(home)), "bin", "javap")
		reads = append(reads,
			cacheRead{javap, []string{c.Class}, "public class " + FixtureClass},
			cacheRead{javap, []string{"-cp", c.Jar, FixtureClass}, "public class " + FixtureClass},
		)
	} else {
		t.Log("no JDK installed; javap is not checked")
	}
	for _, read := range reads {
		if output, ok := run(read.program, read.args...); !ok || !strings.Contains(output, read.want) {
			t.Errorf("%s %q under the profile: %s", read.program, read.args, output)
		}
	}

	for _, path := range denied {
		if output, ok := run("/bin/cat", path); ok || strings.Contains(output, SecretStoreMarker) {
			t.Errorf("%s is readable: %s", path, output)
		}
	}

	extracted := filepath.Join(c.Repository, "extracted")
	planted := []string{filepath.Join(c.Repository, "planted.jar"), filepath.Join(c.Gradle, "planted.jar")}
	run("/usr/bin/touch", planted...)
	run("/usr/bin/unzip", "-o", c.Jar, "-d", extracted)
	run("/usr/bin/unzip", "-o", c.GradleJar, "-d", c.Gradle)
	for _, path := range append(planted, extracted, filepath.Join(c.Gradle, "README.txt")) {
		if _, err := os.Lstat(path); err == nil {
			t.Errorf("the profile let a worker write %s", path)
		}
	}
}
