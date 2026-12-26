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

func TestProjectOnlyBuildAccessSkipsUserSettingsAndRedirectsNPM(t *testing.T) {
	f := newBuildFixture(t)
	f.write(t, ".npmrc", "script-shell=/missing-shell\n")
	f.write(t, ".m2/settings.xml", "<settings><profiles/></settings>")
	f.write(t, ".m2/repository/a.jar", "")
	access, err := NewBuildAccess(BuildDirectories{ProjectOnly: true, Temp: f.temp, Cache: f.cache, Settings: f.settings})
	if err != nil {
		t.Fatal(err)
	}
	if len(access.Read) != 0 {
		t.Fatalf("shared build paths = %v", access.Read)
	}
	if files, err := os.ReadDir(f.settings); err != nil || len(files) != 0 {
		t.Fatalf("copied settings = %v, %v", files, err)
	}
	for name, want := range map[string]string{
		"NPM_CONFIG_USERCONFIG": os.DevNull, "NPM_CONFIG_GLOBALCONFIG": filepath.Join(f.temp, "npmrc"),
		"GOCACHE": filepath.Join(f.cache, "go-build"), "TMPDIR": f.temp,
	} {
		if got := lookupEnv(access.Environment, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

// A worker whose runtime runs its commands gets the toolchains and caches the
// host sandbox opens, and nothing of the credentials next to them.
func TestBuildAccessOpensToolchainsBelowTheHomeAndNoCredentials(t *testing.T) {
	f := newBuildFixture(t)
	for name, text := range map[string]string{
		"sdk/go/src/runtime/runtime.go": "", "sdk/go/bin/go": "#!/bin/sh\n",
		"mods/example.com/m/go.mod": "", "jdk/release": "", "jdk/bin/java": "",
		".nvm/versions/node/v26/bin/node": "#!/bin/sh\n", ".nvm/versions/node/v26/include/node/node_version.h": "",
		".nvm/versions/node/v26/lib/node_modules/npm/package.json": "", ".nvm/versions/node/v26/lib/libnode.1.dylib": "",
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
	for _, name := range []string{
		"sdk/go", "mods", "jdk", ".m2/repository", ".gradle/caches", ".nvm/versions/node/v26/bin/node",
		".nvm/versions/node/v26/include/node", ".nvm/versions/node/v26/lib/node_modules", ".nvm/versions/node/v26/lib/libnode.1.dylib",
	} {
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
	for _, name := range []string{"", ".m2", ".m2/settings.xml", ".gradle", ".gradle/gradle.properties", ".npmrc", ".nvm", ".nvm/versions/node/v26", ".nvm/versions/node/v26/lib", ".nvm/versions/node/v26/etc/npmrc"} {
		if slices.Contains(access.Read, filepath.Join(f.home, name)) {
			t.Errorf("%q is readable", name)
		}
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

// A toolchain can share its prefix with everything else of the user, as
// ~/.local does. Node opens its own parts of it only, never a link out of it.
func TestBuildAccessOpensOnlyNodesPartsOfASharedPrefix(t *testing.T) {
	f := newBuildFixture(t)
	for _, name := range []string{
		".local/bin/node", ".local/bin/other", ".local/include/node/node_version.h", ".local/share/opencode/auth.json", ".local/share/opencode/opencode.db",
		".local/lib/other/secret", "secrets/key",
	} {
		f.write(t, name, "#!/bin/sh\n")
	}
	if err := os.Symlink(f.home+"/secrets", f.home+"/.local/lib/node_modules"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", f.home+"/.local/bin:/usr/bin:/bin")
	var opened []string
	for _, path := range f.access(t).Read {
		if within(f.home+"/.local", path) || within(f.home+"/secrets", path) || within(path, f.home+"/.local") {
			opened = append(opened, path)
		}
	}
	if want := []string{f.home + "/.local/bin/node", f.home + "/.local/include/node"}; !slices.Equal(opened, want) {
		t.Errorf("opened = %v, want %v", opened, want)
	}
}

// Files below the prefixes Copilot opens by itself are named whether they
// exist or not, and so is npm's configuration of a Node that opens nothing.
func TestReadableCredentialFilesCoverTheOpenPrefixesAndNode(t *testing.T) {
	f := newBuildFixture(t)
	f.write(t, "tools/real/node-v1", "#!/bin/sh\n")
	if err := os.Mkdir(f.home+"/tools/bin", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../real/node-v1", f.home+"/tools/bin/node"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", f.home+"/tools/bin:/usr/bin:/bin")
	if read := nodePaths(hostPaths{home: f.home}); len(read) != 0 {
		t.Fatalf("precondition: Node opens %v", read)
	}

	files := ReadableCredentialFiles()
	for _, want := range []string{
		"/usr/local/etc/npmrc", "/opt/homebrew/etc/npmrc", "/opt/homebrew/etc/gitconfig", "/usr/local/etc/my.cnf", "/private/etc/gitconfig",
		"/Library/Application Support/pip/pip.conf", f.home + "/tools/etc/npmrc",
	} {
		if !slices.Contains(files, want) {
			t.Errorf("%s is missing in %v", want, files)
		}
	}
}

// The stores count whether they exist or not.
func TestCredentialStoresNameTheRuntimesLogins(t *testing.T) {
	f := newBuildFixture(t)
	for _, name := range []string{"XDG_DATA_HOME", "OPENCODE_DB", "CODEX_HOME", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(name, "")
	}
	stores, err := CredentialStores()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".local/share/opencode", ".codex", ".claude", ".copilot", ".npmrc", ".m2/settings.xml", ".ssh"} {
		if !slices.Contains(stores, filepath.Join(f.home, name)) {
			t.Errorf("%s is missing in %v", name, stores)
		}
	}

	t.Setenv("XDG_DATA_HOME", f.home+"/data")
	t.Setenv("OPENCODE_DB", f.home+"/elsewhere/opencode.db")
	t.Setenv("CODEX_HOME", f.home+"/codex")
	if stores, err = CredentialStores(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"data/opencode", "elsewhere/opencode.db", "codex", ".local/share/opencode", ".codex"} {
		if !slices.Contains(stores, filepath.Join(f.home, name)) {
			t.Errorf("%s is missing in %v", name, stores)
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
