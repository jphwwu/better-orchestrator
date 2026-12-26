// Package redact filters runtime output before it becomes service history.
// Credentials are scoped to one launch or command, never shared by workers.
package redact

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
)

var credentialName = regexp.MustCompile(`(?i)(?:api[_-]?key|token|secret|password|passwd|credential|authorization|cookie|access[_-]key|auth[_-]header|(?:^|[_-])(?:auth|key|pass|pwd)$)`)

func Sensitive(name string) bool { return credentialName.MatchString(name) }

// Environment takes the environment actually supplied to the process.
func Environment(entries []string) []string {
	var values []string
	for _, entry := range entries {
		name, value, _ := strings.Cut(entry, "=")
		if name == "OPENCODE_CONFIG_CONTENT" {
			// Inspect its fields, not the entire document as a single URL.
			values = append(values, Configuration([]byte(value))...)
			continue
		}
		if name != "PWD" && (!strings.Contains(name, "_SKIP_") || !strings.HasSuffix(name, "_AUTH")) {
			values = append(values, Setting(name, value)...)
		}
		if strings.HasSuffix(strings.ToUpper(name), "_HEADERS") {
			for line := range strings.SplitSeq(value, "\n") {
				if key, val, ok := strings.Cut(line, ":"); ok {
					values = append(values, Header(strings.TrimSpace(key), strings.TrimSpace(val))...)
				}
			}
		}
	}
	return values
}

// Setting collects credentials embedded in URLs as well as naked tokens.
// A client can echo just the decoded password or the encoded userinfo.
func Setting(name, value string) []string {
	var values []string
	if Sensitive(name) {
		values = Header(name, value)
	}
	address := value
	if !strings.Contains(address, "://") {
		if !strings.HasSuffix(strings.ToUpper(name), "_PROXY") || !strings.Contains(address, "@") {
			return values
		}
		address = "//" + address
	}
	u, err := url.Parse(address)
	if err != nil {
		return append(values, value)
	}
	if u.User != nil {
		password, supplied := u.User.Password()
		if supplied {
			values = append(values, base64.StdEncoding.EncodeToString([]byte(u.User.Username()+":"+password)))
		}
		// Do not hide ordinary short login names throughout the transcript.
		if len(u.User.Username()) >= 8 || !supplied {
			values = append(values, u.User.Username())
		}
		values = append(values, password, u.User.String())
		// URL.String normalizes escapes. Retain the spelling the process
		// actually received too, including a percent-encoded password.
		_, authority, _ := strings.Cut(address, "//")
		if raw, _, ok := strings.Cut(authority, "@"); ok {
			login, pass, _ := strings.Cut(raw, ":")
			if len(login) >= 8 {
				values = append(values, login)
			}
			values = append(values, raw, pass)
		}
	}
	for key, query := range u.Query() {
		if Sensitive(key) {
			for _, token := range query {
				values = append(values, token, url.QueryEscape(token))
			}
		}
	}
	return values
}

func Header(name, value string) []string {
	if !Sensitive(name) {
		return nil
	}
	values := []string{value}
	if fields := strings.Fields(value); len(fields) == 2 && (strings.EqualFold(fields[0], "basic") || strings.EqualFold(fields[0], "bearer") || strings.HasSuffix(strings.ToLower(name), "authorization")) {
		values = append(values, fields[1])
		if strings.EqualFold(fields[0], "basic") {
			decoded, err := base64.StdEncoding.DecodeString(fields[1])
			if user, password, ok := strings.Cut(string(decoded), ":"); err == nil && ok {
				values = append(values, user, password)
			}
		}
	}
	if strings.Contains(strings.ToLower(name), "cookie") {
		for item := range strings.SplitSeq(value, ";") {
			if _, val, ok := strings.Cut(item, "="); ok {
				values = append(values, strings.TrimSpace(val))
			}
		}
	}
	return values
}

// Configuration examines only data the launcher already needed, including
// the selected account's access and refresh tokens. It reads no files.
func Configuration(data []byte) []string {
	var root any
	if json.Unmarshal(data, &root) != nil {
		return nil
	}
	var values []string
	var visit func(string, any)
	visit = func(key string, node any) {
		switch v := node.(type) {
		case map[string]any:
			for name, child := range v {
				// OpenCode webfetch denials use URL globs such as
				// https://*@127.*. The star matches any userinfo.
				if resource, ok := child.(string); ok && name == "resource" && v["action"] == "webfetch" && v["effect"] == "deny" {
					child = strings.Replace(resource, "://*@", "://", 1)
				}
				visit(name, child)
			}
		case []any:
			for _, child := range v {
				visit(key, child)
			}
		case string:
			if key == "access" || key == "refresh" {
				values = append(values, v)
			}
			values = append(values, Setting(key, v)...)
		}
	}
	visit("", root)
	return values
}

// MCPValues collects the launch credentials of a selected server. Do not
// resolve environment references or load additional configuration files.
func MCPValues(address string, env, headers map[string]string, args []string) []string {
	values := Setting("url", address)
	for name, value := range env {
		values = append(values, Setting(name, value)...)
	}
	for name, value := range headers {
		values = append(values, Header(name, value)...)
	}
	for i, arg := range args {
		name, value, inline := strings.Cut(arg, "=")
		if !inline && strings.HasPrefix(name, "-") && i+1 < len(args) {
			value = args[i+1]
		}
		values = append(values, Setting(name, value)...)
		values = append(values, Setting("url", arg)...)
		if name, value, ok := strings.Cut(arg, ":"); ok {
			values = append(values, Header(name, strings.TrimSpace(value))...)
		}
	}
	return values
}
