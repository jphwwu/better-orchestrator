package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// buildFixture is a home directory with toolchains below it and the
// credential files next to them.
type buildFixture struct{ home, temp, cache, settings string }

func newBuildFixture(t *testing.T) buildFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := buildFixture{home: root + "/home", temp: root + "/tmp", cache: root + "/cache", settings: root + "/settings"}
	for _, directory := range []string{f.home, f.temp, f.cache, f.settings} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", f.home)
	for _, name := range []string{"GOROOT", "GOPATH", "GOMODCACHE", "JAVA_HOME", "GH_CONFIG_DIR", "XDG_CONFIG_HOME"} {
		t.Setenv(name, "")
	}
	return f
}

func (f buildFixture) write(t *testing.T, name, text string) {
	t.Helper()
	path := filepath.Join(f.home, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
		t.Fatal(err)
	}
}

func (f buildFixture) access(t *testing.T) BuildAccess {
	t.Helper()
	access, err := NewBuildAccess(BuildDirectories{Temp: f.temp, Cache: f.cache, Settings: f.settings})
	if err != nil {
		t.Fatal(err)
	}
	return access
}

// A worker whose runtime runs its commands gets the toolchains and caches the
// host sandbox opens, and nothing of the credentials next to them.
func TestBuildAccessOpensToolchainsBelowTheHomeAndNoCredentials(t *testing.T) {
	f := newBuildFixture(t)
	for name, text := range map[string]string{
		"sdk/go/src/runtime/runtime.go": "", "sdk/go/bin/go": "#!/bin/sh\n",
		"mods/example.com/m/go.mod": "", "jdk/release": "", "jdk/bin/java": "",
		".nvm/versions/node/v26/bin/node": "#!/bin/sh\n", ".nvm/versions/node/v26/include/node/node_version.h": "",
		".nvm/versions/node/v26/etc/npmrc": "//registry/:_authToken=x\n",
		".m2/repository/a.jar":             "", ".gradle/caches/a.jar": "", ".npmrc": "", ".gradle/gradle.properties": "",
		".m2/settings.xml": "<settings><servers><server><password>secret</password></server></servers><profiles/></settings>",
	} {
		f.write(t, name, text)
	}
	t.Setenv("PATH", f.home+"/sdk/go/bin:"+f.home+"/.nvm/versions/node/v26/bin:/usr/bin:/bin")
	t.Setenv("GOMODCACHE", f.home+"/mods")
	t.Setenv("JAVA_HOME", f.home+"/jdk")

	access := f.access(t)
	for _, name := range []string{"sdk/go", "mods", "jdk", ".m2/repository", ".gradle/caches", ".nvm/versions/node/v26"} {
		if !slices.Contains(access.Read, filepath.Join(f.home, name)) {
			t.Errorf("%s is missing in %v", name, access.Read)
		}
	}
	settings := filepath.Join(f.settings, "maven-settings.xml")
	if !slices.Contains(access.Read, settings) {
		t.Errorf("the sanitized Maven settings are missing in %v", access.Read)
	}
	if data, err := os.ReadFile(settings); err != nil || strings.Contains(string(data), "secret") {
		t.Errorf("sanitized settings = %q, %v", data, err)
	}
	for _, name := range []string{"", ".m2", ".m2/settings.xml", ".gradle", ".gradle/gradle.properties", ".npmrc", ".nvm"} {
		if slices.Contains(access.Read, filepath.Join(f.home, name)) {
			t.Errorf("%q is readable", name)
		}
	}
	if !slices.Contains(access.Denied, f.home+"/.nvm/versions/node/v26/etc/npmrc") {
		t.Errorf("npm's global configuration is not denied: %v", access.Denied)
	}

	env := access.Environment
	for name, want := range map[string]string{
		"TMPDIR": f.temp, "GOTMPDIR": f.temp, "GOCACHE": f.cache + "/go-build", "GOENV": "off", "OPENSSL_CONF": os.DevNull, "MAVEN_SKIP_RC": "1",
		"MAVEN_ARGS": "--offline -Daether.syncContext.named.factory=rwlock-local --settings " + settings,
	} {
		if got := lookupEnv(env, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

// A directory that only looks like a toolchain opens nothing: a program in
// the home directory itself would open all of it.
func TestBuildAccessOpensNothingForAProgramOutsideAToolchain(t *testing.T) {
	f := newBuildFixture(t)
	f.write(t, "bin/node", "#!/bin/sh\n")
	f.write(t, "bin/go", "#!/bin/sh\n")
	f.write(t, "tools/bin/node", "#!/bin/sh\n")
	for _, path := range []string{f.home + "/bin", f.home + "/tools/bin"} {
		t.Setenv("PATH", path+":/usr/bin:/bin")
		for _, read := range f.access(t).Read {
			if within(read, f.home) || within(f.home+"/tools", read) || within(f.home+"/bin", read) {
				t.Errorf("PATH %s opens %s", path, read)
			}
		}
	}
}

// The host sandbox's environment is the one its commands always had.
func TestHostEnvironmentKeepsItsBuildVariables(t *testing.T) {
	f := newBuildFixture(t)
	env := hostEnvironment(hostPaths{home: f.home, temp: f.temp, cache: f.cache})
	for name, want := range map[string]string{
		"OPENSSL_CONF": os.DevNull, "TMPDIR": f.temp, "GOTMPDIR": f.temp, "GOCACHE": f.cache + "/go-build",
		"CLANG_MODULE_CACHE_PATH": f.cache + "/clang-module-cache", "XCRUN_NOCACHE": "1", "xcrun_nocache": "1",
		"GIT_OPTIONAL_LOCKS": "0", "GIT_TERMINAL_PROMPT": "0", "GIT_CONFIG_GLOBAL": os.DevNull,
		"XDG_CONFIG_HOME": f.temp + "/config", "GOENV": "off", "TMPPREFIX": f.temp + "/zsh",
	} {
		if got := lookupEnv(env, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if slices.ContainsFunc(env, func(entry string) bool { return strings.HasPrefix(strings.ToUpper(entry), "NPM_") }) {
		t.Errorf("the host sandbox got npm variables: %v", env)
	}
}
