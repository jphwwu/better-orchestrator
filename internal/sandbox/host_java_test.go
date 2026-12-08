package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// JAVA_HOME becomes readable only if it is a JDK, so a JAVA_HOME naming the
// home directory or another dot directory opens nothing.
func TestJavaReadPathsTakeJavaHomeOnlyIfItIsAJDK(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	jdk := filepath.Join(home, ".sdkman", "candidates", "java", "25")
	for path, contents := range map[string]string{
		filepath.Join(jdk, "release"):         "JAVA_VERSION=\"25\"\n",
		filepath.Join(jdk, "bin", "java"):     "",
		filepath.Join(home, ".ssh", "config"): "",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(home, ".jenv-version")
	if err := os.Symlink(jdk, link); err != nil {
		t.Fatal(err)
	}

	for javaHome, want := range map[string]string{
		jdk: jdk, link: jdk, home: "", filepath.Join(home, ".ssh"): "", "/": "", "": "",
	} {
		subpaths, literals := javaReadPaths(hostPaths{home: home, env: []string{"JAVA_HOME=" + javaHome}})

		if !slices.Contains(subpaths, javaVirtualMachines) {
			t.Errorf("JAVA_HOME %q: subpaths %v lack %s", javaHome, subpaths, javaVirtualMachines)
		}
		if want != "" && !slices.Contains(subpaths, want) {
			t.Errorf("JAVA_HOME %q: subpaths %v lack the JDK", javaHome, subpaths)
		}
		for _, path := range subpaths {
			if path != javaVirtualMachines && path != want {
				t.Errorf("JAVA_HOME %q made %s readable", javaHome, path)
			}
		}
		if !slices.Equal(literals, []string{filepath.Join(home, ".m2", "settings.xml")}) {
			t.Errorf("literals %v", literals)
		}
	}
}
