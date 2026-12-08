package sandbox

import (
	"os"
	"strings"
)

// BaseVariable reports the user, path, locale, proxy and certificate
// settings that every runtime process may inherit. None of them is a
// credential of its own; a proxy URL with embedded credentials stays a known
// limit.
func BaseVariable(name string) bool {
	switch name {
	case "PATH", "HOME", "USER", "LOGNAME", "SHELL", "TMPDIR",
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
		"http_proxy", "https_proxy", "all_proxy", "no_proxy",
		"SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS", "CODEX_CA_CERTIFICATE":
		return true
	}
	return LocaleVariable(name)
}

// LocaleVariable reports the language, time zone and locale settings.
func LocaleVariable(name string) bool {
	switch name {
	case "LANG", "LANGUAGE", "TZ", "LC_ALL", "LC_CTYPE", "LC_MESSAGES", "LC_COLLATE",
		"LC_MONETARY", "LC_NUMERIC", "LC_TIME":
		return true
	}
	return false
}

// ToolchainVariable identifies build tool settings shared by all writing
// runtimes: installation and cache paths and module path patterns. Settings
// that can hold credentials, such as GOPROXY, registry tokens or JVM and Node
// options, stay out.
func ToolchainVariable(name string) bool {
	switch name {
	case "JAVA_HOME", "JDK_HOME", "GOPATH", "GOROOT", "GOMODCACHE", "GOFLAGS", "GOTOOLCHAIN",
		// Patterns that keep private module paths away from the public proxy
		// and checksum database.
		"GOPRIVATE", "GONOPROXY", "GONOSUMDB", "GOINSECURE",
		"DEVELOPER_DIR", "SDKROOT",
		"RUSTUP_HOME", "CARGO_HOME", "VOLTA_HOME", "ANDROID_HOME", "ANDROID_SDK_ROOT", "GRADLE_USER_HOME":
		return true
	}
	return false
}

// RuntimeEnvironment selects the base and toolchain variables plus the
// runtime's configuration directory from the service's environment.
func RuntimeEnvironment(configDirectoryVariable string) []string {
	environment := []string{} // A nil Cmd.Env would inherit the entire parent environment.
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if BaseVariable(name) || ToolchainVariable(name) || name == configDirectoryVariable {
			environment = append(environment, entry)
		}
	}
	return environment
}
