package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A JVM binds its attach socket in the private temporary directory, and
// HotSpot skips a socket path that does not fit sun_path without a message;
// Mockito's self-attach then times out. The directories of the workers'
// prefixes leave room for it, and a parent that would not is refused.
func TestNewHostDirsLeavesRoomForTheJVMAttachSocket(t *testing.T) {
	for _, prefix := range []string{"better-orchestrator-opencode-host-", "better-orchestrator-claude-host-"} {
		dirs, err := NewHostDirs("/private/tmp", prefix)
		if err != nil {
			t.Fatal(err)
		}
		dirs.Remove()
		if socket := dirs.Temp.Path() + longestAttachSocket; len(socket) >= unixSocketPathSize {
			t.Errorf("%s has %d bytes, too many for sun_path", socket, len(socket))
		}
	}

	parent := filepath.Join(t.TempDir(), strings.Repeat("d", 60))
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	_, err := NewHostDirs(parent, "better-orchestrator-opencode-host-")
	if err == nil || !strings.Contains(err.Error(), "attach socket") {
		t.Fatalf("NewHostDirs in a long parent returned %v, want a refusal", err)
	}
	if entries, _ := os.ReadDir(parent); len(entries) != 0 {
		t.Errorf("the refusal left %d entries in the parent", len(entries))
	}
}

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
		if len(literals) != 0 {
			t.Errorf("literals %v without a settings copy", literals)
		}
	}

	copied := filepath.Join(home, "marker", "maven-settings.xml")
	_, literals := javaReadPaths(hostPaths{home: home, mavenSettings: copied})
	if !slices.Equal(literals, []string{copied}) {
		t.Errorf("literals %v, want only the settings copy", literals)
	}
}

const settingsWithServers = `<?xml version="1.0" encoding="UTF-8"?>
<!-- <servers> in a comment stays -->
<settings xmlns="http://maven.apache.org/SETTINGS/1.2.0"
          xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
  <servers>
    <server>
      <id>private</id>
      <username>me</username>
      <password>fixture-secret-token</password>
    </server>
  </servers>
  <proxies>
    <proxy>
      <id>office</id>
      <host>proxy.example.invalid</host>
      <username>me</username>
      <password>fixture-proxy-token</password>
    </proxy>
  </proxies>
  <mirrors>
    <mirror>
      <id>company</id>
      <mirrorOf>*</mirrorOf>
      <url>https://repo.example.invalid/maven</url>
    </mirror>
  </mirrors>
  <profiles>
    <profile>
      <id>company</id>
      <repositories><repository><id>releases</id><url>https://repo.example.invalid/releases</url></repository></repositories>
      <properties><servers>a property named servers stays</servers></properties>
    </profile>
  </profiles>
  <servers/>
  <activeProfiles><activeProfile>company</activeProfile></activeProfiles>
</settings>
`

func TestWithoutMavenCredentialsRemovesOnlyServersAndProxies(t *testing.T) {
	sanitized, err := withoutMavenCredentials([]byte(settingsWithServers))
	if err != nil {
		t.Fatal(err)
	}
	text := string(sanitized)

	for _, removed := range []string{"fixture-secret-token", "<server>", "<servers/>", "fixture-proxy-token", "<proxies>", "<proxy>"} {
		if strings.Contains(text, removed) {
			t.Errorf("the copy keeps %q:\n%s", removed, text)
		}
	}
	for _, kept := range []string{
		"<!-- <servers> in a comment stays -->", `xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"`,
		"<mirrorOf>*</mirrorOf>", "<url>https://repo.example.invalid/maven</url>", "<id>releases</id>",
		"<servers>a property named servers stays</servers>", "<activeProfile>company</activeProfile>",
	} {
		if !strings.Contains(text, kept) {
			t.Errorf("the copy lacks %q:\n%s", kept, text)
		}
	}
	if _, err := withoutMavenCredentials(sanitized); err != nil {
		t.Errorf("the copy does not parse: %v", err)
	}
}

func TestWithoutMavenCredentialsRejectsWhatItCannotParse(t *testing.T) {
	for _, document := range []string{
		"",
		"<settings><servers><password>x</password></settings>",
		"<settings><servers></server></servers></settings>",
		"<project><servers/></project>",
		"<settings/><settings/>",
		"<settings><servers>",
	} {
		if _, err := withoutMavenCredentials([]byte(document)); err == nil {
			t.Errorf("%q parsed", document)
		}
	}
}

func TestWriteMavenSettingsFollowsALinkAndSkipsWhatItCannotUse(t *testing.T) {
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, ".m2"), 0700); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(home, ".m2", "settings.xml")

	if copied := writeMavenSettings(home, t.TempDir()); copied != "" {
		t.Errorf("wrote %s without a settings file", copied)
	}

	dotfiles := filepath.Join(home, "dotfiles", "settings.xml")
	if err := os.MkdirAll(filepath.Dir(dotfiles), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dotfiles, []byte(settingsWithServers), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dotfiles, settings); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	copied := writeMavenSettings(home, dir)
	if copied != filepath.Join(dir, "maven-settings.xml") {
		t.Fatalf("copy %q", copied)
	}
	info, err := os.Stat(copied)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("mode %v, want 0600", info.Mode().Perm())
	}
	data, _ := os.ReadFile(copied)
	if strings.Contains(string(data), "fixture-secret-token") || !strings.Contains(string(data), "<mirrorOf>*</mirrorOf>") {
		t.Errorf("copy:\n%s", data)
	}

	if err := os.WriteFile(dotfiles, []byte("<settings><servers>"), 0644); err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	if copied := writeMavenSettings(home, dir); copied != "" {
		t.Errorf("wrote %s from a file that does not parse", copied)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("left %v", entries)
	}
}
