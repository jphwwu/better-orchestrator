package opencode

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestConnectionAccess(t *testing.T) {
	tests := []struct {
		name        string
		provider    string
		connections []authConnection
		want        Access
	}{
		{"copilot oauth", "github-copilot", []authConnection{{Type: "credential", Method: "oauth", ID: "c1"}}, Access{BillingMode: BillingCopilot}},
		{"copilot two stored", "github-copilot", []authConnection{{Type: "credential", Method: "oauth", ID: "c1"}, {Type: "credential", Method: "oauth", ID: "c2"}}, Access{BillingMode: BillingUnknown}},
		{"copilot key method", "github-copilot", []authConnection{{Type: "credential", Method: "key", ID: "c1"}}, Access{BillingMode: BillingUnknown}},
		{"copilot env only", "github-copilot", []authConnection{{Type: "env", Name: "GITHUB_TOKEN"}}, Access{BillingMode: BillingUnknown}},
		{"copilot none", "github-copilot", nil, Access{BillingMode: BillingUnknown}},
		{"openai oauth", "openai", []authConnection{{Type: "credential", Method: "oauth", ID: "o1"}}, Access{BillingMode: BillingChatGPT, CredentialID: "o1"}},
		{"openai key", "openai", []authConnection{{Type: "credential", Method: "key", ID: "o1"}}, Access{BillingMode: BillingAPI, CredentialID: "o1"}},
		{"openai env key", "openai", []authConnection{{Type: "env", Name: "OPENAI_API_KEY"}}, Access{BillingMode: BillingAPI}},
		{"unknown provider", "anthropic", []authConnection{{Type: "credential", Method: "key", ID: "a1"}}, Access{BillingMode: BillingUnknown}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := connectionAccess(test.provider, test.connections); got != test.want {
				t.Fatalf("connectionAccess(%q) = %+v, want %+v", test.provider, got, test.want)
			}
		})
	}
}

// recordedAuthList mirrors the shape of `opencode auth list --format json`
// with fake IDs and no secrets.
const recordedAuthList = `[
  {"id":"anthropic","name":"Anthropic","connections":[{"type":"credential","id":"cred_anthropic","label":"work","method":"key"}]},
  {"id":"github-copilot","name":"GitHub Copilot","connections":[{"type":"credential","id":"cred_copilot","label":"me","method":"oauth"}]},
  {"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"cred_openai","label":"plan","method":"oauth"}]}
]`

func fakeOpenCode(t *testing.T, authList, debugConfig string) *exec.Cmd {
	t.Helper()
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("auth.json", authList)
	write("config.json", debugConfig)
	script := filepath.Join(dir, "opencode")
	body := "#!/bin/sh\ncase \"$*\" in\n" +
		"*\"auth list\"*) cat '" + filepath.Join(dir, "auth.json") + "' ;;\n" +
		"*\"debug config\"*) cat '" + filepath.Join(dir, "config.json") + "' ;;\n" +
		"*) exit 1 ;;\nesac\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}

	return &exec.Cmd{Path: script, Args: []string{script, "acp"}, Dir: dir}
}

func TestProviderAccessReadsRecordedAuthList(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		auth     string
		config   string
		want     Access
	}{
		{"copilot among other providers", "github-copilot", recordedAuthList, `[{"info":{}}]`, Access{BillingMode: BillingCopilot}},
		{"openai among other providers", "openai", recordedAuthList, `[{"info":{}}]`, Access{BillingMode: BillingChatGPT, CredentialID: "cred_openai"}},
		{"unknown provider", "anthropic", recordedAuthList, `[{"info":{}}]`, Access{BillingMode: BillingUnknown}},
		{"copilot signed out", "github-copilot", `[{"id":"openai","name":"OpenAI","connections":[]}]`, `[{"info":{}}]`, Access{BillingMode: BillingUnknown}},
		{"copilot provider override", "github-copilot", recordedAuthList, `[{"info":{"provider":{"github-copilot":{}}}}]`, Access{BillingMode: BillingUnknown}},
		{"openai integration override", "openai", recordedAuthList, `[{"info":{"integrations":{"openai":{}}}}]`, Access{BillingMode: BillingUnknown}},
		{"config unreadable", "github-copilot", recordedAuthList, `not json`, Access{BillingMode: BillingUnknown}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			process := fakeOpenCode(t, test.auth, test.config)
			if got := providerAccess(context.Background(), process, test.provider); got != test.want {
				t.Fatalf("providerAccess(%q) = %+v, want %+v", test.provider, got, test.want)
			}
		})
	}
}
