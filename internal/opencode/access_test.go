package opencode

import "testing"

func TestConnectionAccess(t *testing.T) {
	tests := []struct {
		name        string
		provider    string
		connections []authConnection
		want        Access
	}{
		{"copilot oauth", "github-copilot", []authConnection{{Type: "credential", Method: "oauth", ID: "c1"}}, Access{BillingMode: BillingCopilot, CredentialID: "c1"}},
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
