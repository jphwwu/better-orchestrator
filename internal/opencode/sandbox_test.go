package opencode

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

// openCodeMatches reproduces the wildcard matcher of OpenCode 2.4.1: an
// anchored pattern in which "*" spans any characters and "?" one character.
func openCodeMatches(value, pattern string) bool {
	quoted := regexp.MustCompile(`[.+^${}()|\[\]\\]`).ReplaceAllString(pattern, `\$0`)
	quoted = strings.ReplaceAll(strings.ReplaceAll(quoted, "*", ".*"), "?", ".")
	if strings.HasSuffix(quoted, " .*") {
		quoted = strings.TrimSuffix(quoted, " .*") + "( .*)?"
	}

	return regexp.MustCompile(`(?s)^` + quoted + `$`).MatchString(value)
}

// openCodeEffect applies OpenCode's rule precedence: the last matching rule
// wins, and "ask" applies when no rule matches.
func openCodeEffect(rules []restriction, action, resource string) string {
	for index := len(rules) - 1; index >= 0; index-- {
		rule := rules[index]
		if openCodeMatches(action, rule.Action) && openCodeMatches(resource, rule.Resource) {
			return rule.Effect
		}
	}

	return "ask"
}

func TestWritingWorkerWebFetchDeniesNonPublicTargets(t *testing.T) {
	config := applyWorkerConfig(WorkerPolicy{Checkout: "/w", SourceCheckout: "/s"}, map[string]json.RawMessage{})
	var agents map[string]struct {
		Permissions []restriction `json:"permissions"`
	}
	if err := json.Unmarshal(config["agents"], &agents); err != nil {
		t.Fatal(err)
	}
	var global []restriction
	if err := json.Unmarshal(config["permissions"], &global); err != nil {
		t.Fatal(err)
	}

	// Redirect hops reach OpenCode in their WHATWG-serialized form.
	denied := []string{
		"http://127.0.0.1:8080/secret", "https://127.1.2.3/", "http://0.0.0.0/",
		"http://169.254.169.254/latest/meta-data/", "http://10.0.0.7/", "http://172.16.0.1/",
		"http://172.31.255.255/", "https://192.168.1.1/admin", "http://100.64.0.1/", "http://100.127.0.1/",
		"http://198.18.0.1/", "http://[::1]/", "https://[::]:8443/", "http://[::ffff:7f00:1]/",
		"http://[fe80::1]/", "http://[fd12:3456::1]/", "http://[fc00::1]/", "http://[64:ff9b::a9fe:a9fe]/", "http://[2002:a9fe:a9fe::1]/",
		"http://localhost/", "https://localhost:3000/x", "http://localhost./", "http://api.localhost/",
		"http://printer.local/", "http://printer.local:631/",
		"http://224.0.0.251/", "http://239.255.255.250:1900/", "http://240.0.0.1/", "http://255.255.255.255/",
		"http://192.0.0.170/",
		"http://docs.example.com@127.0.0.1/", "http://u:p@localhost/", "https://a@[::1]/", "http://a@10.0.0.7:8080/",
	}
	asked := []string{
		"https://docs.example.com/x", "https://172.32.0.1/", "https://172.15.0.1/", "http://100.63.0.1/",
		"http://100.128.0.1/", "https://11.0.0.1/", "https://[2001:db8::1]/", "https://localhost.example.com/",
		"https://example.com/redirect?to=http://127.0.0.1/", "https://example.com/?next=http://localhost/",
		"https://10best.example/", "https://223.255.255.1/", "https://192.0.1.1/",
	}
	for name, rules := range map[string][]restriction{"agent": agents[writingAgent].Permissions, "global": global} {
		for _, target := range denied {
			if effect := openCodeEffect(rules, "webfetch", target); effect != "deny" {
				t.Errorf("%s webfetch %s = %s, want deny", name, target, effect)
			}
		}
		for _, target := range asked {
			if effect := openCodeEffect(rules, "webfetch", target); effect != "ask" {
				t.Errorf("%s webfetch %s = %s, want ask", name, target, effect)
			}
		}
	}
}
