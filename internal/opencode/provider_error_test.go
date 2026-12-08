package opencode

import (
	"errors"
	"strings"
	"testing"
)

func TestProviderMessageRedactsSecrets(t *testing.T) {
	cases := []struct {
		name, in string
		hidden   []string
		shown    string
	}{
		{"bearer token", "Request failed with Authorization: Bearer abc123SECRETtoken.value", []string{"abc123SECRETtoken"}, ""},
		{"bearer inline", "denied for Bearer abc123SECRETtoken", []string{"abc123SECRETtoken"}, "denied for"},
		{"api key shape", "bad key sk-proj-AbCdEfGhIjKlMnOp12345678 rejected", []string{"sk-proj-AbCdEfGhIjKlMnOp12345678"}, "rejected"},
		{"key value", "api_key=hunter2hunter2 and token: s3cr3tvalue1 failed", []string{"hunter2hunter2", "s3cr3tvalue1"}, "failed"},
		{"url credentials", "calling https://user:p4ssw0rd@api.example.com/v1/chat failed", []string{"p4ssw0rd", "user:"}, "api.example.com"},
		{"url query secret", "GET https://api.example.com/v1?key=AIzaSyAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA&x=1 failed", []string{"AIzaSyAAAA"}, "api.example.com"},
		{"header lines", "Insufficient balance\nx-api-key: topsecretvalue\nCookie: session=abc\nretry later", []string{"topsecretvalue", "session=abc"}, "Insufficient balance"},
		{"json key", `{"apiKey":"abcdef123456","other":"x"} failed`, []string{"abcdef123456"}, "failed"},
		{"prefixed names", "client_secret=abcdef9 and access_token=abcdef123 rejected", []string{"abcdef9", "abcdef123"}, "rejected"},
		{"query token", "GET https://api.example.com/x?access_token=abcdefgh failed", []string{"abcdefgh"}, "failed"},
		{"underscore key", "key sk_live_abcdefgh1234 rejected", []string{"sk_live_abcdefgh1234"}, "rejected"},
		{"letters only key", "key ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnop bad", []string{"ABCDEFGHIJKLMNOP"}, "bad"},
		{"scheme-less credentials", "proxy user:pass@host.example.com failed", []string{"user:pass"}, "host.example.com"},
		{"bearer colon", "Bearer: abcdefgh1 invalid", []string{"abcdefgh1"}, "invalid"},
		{"jwt", "token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U bad", []string{"eyJhbGci"}, "bad"},
		{"long opaque token", "invalid credential 0123456789abcdef0123456789abcdef0123 for account", []string{"0123456789abcdef0123456789abcdef"}, "for account"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			got := providerMessage(test.in)
			for _, secret := range test.hidden {
				if strings.Contains(got, secret) {
					t.Errorf("providerMessage leaked %q: %q", secret, got)
				}
			}
			if test.shown != "" && !strings.Contains(got, test.shown) {
				t.Errorf("providerMessage dropped %q: %q", test.shown, got)
			}
		})
	}
}

func TestProviderMessageKeepsReadableCauseAndCapsLength(t *testing.T) {
	cause := "Insufficient balance. Requests are billed to OpenCode Models credits; OpenCode Go covers only requests to the OpenCode Go provider."
	if got := providerMessage(cause); got != cause {
		t.Fatalf("providerMessage changed a harmless cause: %q", got)
	}

	got := providerMessage(strings.Repeat("word ", 500))
	if len([]rune(got)) > maxProviderMessage+1 || !strings.HasSuffix(got, "…") {
		t.Fatalf("providerMessage did not cap its length: %d runes", len([]rune(got)))
	}
	if providerMessage("  \n ") != "" {
		t.Fatal("a blank message must stay empty")
	}
}

func TestDecodeResultPassesTheProviderCauseThrough(t *testing.T) {
	event := message{Error: &rpcError{Code: -32603, Message: "Insufficient balance. Bearer sk-live-abcdefghijklmnop1234"}}
	err := decodeResult("session/prompt", "", event, nil)
	if err == nil {
		t.Fatal("expected an error")
	}

	text := err.Error()
	for _, want := range []string{"OpenCode session/prompt failed (ACP code -32603)", "Insufficient balance"} {
		if !strings.Contains(text, want) {
			t.Errorf("error %q lacks %q", text, want)
		}
	}
	if strings.Contains(text, "abcdefghijklmnop1234") {
		t.Errorf("error leaked a secret: %q", text)
	}
}

func TestDecodeResultKeepsAuthenticationWording(t *testing.T) {
	for _, event := range []message{
		{Error: &rpcError{Code: -32000, Message: "Authentication required: fixture-secret"}},
		{Error: &rpcError{Code: -32603, Message: "Unauthorized fixture-secret"}},
	} {
		err := decodeResult("session/prompt", "", event, nil)
		want := "OpenCode provider authentication is required; run opencode auth login or configure the provider credentials"
		if err == nil || err.Error() != want {
			t.Errorf("authentication error = %v", err)
		}
	}
}

func TestDecodeResultWithoutMessageKeepsGenericSentence(t *testing.T) {
	err := decodeResult("session/prompt", "", message{Error: &rpcError{Code: -32603}}, nil)
	if err == nil || err.Error() != "OpenCode session/prompt failed (ACP code -32603); check its local configuration and provider" {
		t.Fatalf("error = %v", err)
	}
}

func TestDecodeResultNamesTheConfigOptionOpenCodeRejected(t *testing.T) {
	for _, test := range []struct {
		option, advice string
	}{
		{"model", "choose a provider/model from OpenCode's model list"},
		{"effort", "choose a reasoning effort variant the model offers"},
		{"mode", "check OpenCode's local or managed configuration"},
	} {
		event := message{Error: &rpcError{Code: -32602, Message: "Invalid value. Authorization: Bearer sk-live-abcdefghijklmnop1234\nNo such variant"}}
		err := decodeResult("session/set_config_option", test.option, event, nil)
		if err == nil {
			t.Fatalf("%s: expected an error", test.option)
		}

		text := err.Error()
		for _, want := range []string{"could not set the " + test.option + " option (ACP code -32602)", test.advice, "Provider message: Invalid value", "No such variant"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: error %q lacks %q", test.option, text, want)
			}
		}
		if strings.Contains(text, "abcdefghijklmnop1234") {
			t.Errorf("%s: error leaked a secret: %q", test.option, text)
		}
	}
}

func TestDecodeResultKeepsAuthenticationWordingForConfigOptions(t *testing.T) {
	event := message{Error: &rpcError{Code: -32000, Message: "Authentication required: fixture-secret"}}
	err := decodeResult("session/set_config_option", "model", event, nil)
	want := "OpenCode provider authentication is required; run opencode auth login or configure the provider credentials"
	if err == nil || err.Error() != want {
		t.Fatalf("authentication error = %v", err)
	}
}

func TestBillingHintNamesTheOpenCodeGoSibling(t *testing.T) {
	cause := errors.New("OpenCode session/prompt failed (ACP code -32603); check its local configuration and provider. Provider message: Insufficient balance; OpenCode Go covers only requests to the OpenCode Go provider.")
	got := withProviderHint(cause, "opencode/glm-5.3")
	if !strings.Contains(got.Error(), "`opencode/glm-5.3` bills OpenCode Models credits") ||
		!strings.Contains(got.Error(), "Did you mean `opencode-go/glm-5.3`?") {
		t.Fatalf("hint = %v", got)
	}

	if withProviderHint(cause, "opencode-go/glm-5.3") != cause || withProviderHint(errors.New("rate limited"), "opencode/glm-5.3").Error() != "rate limited" {
		t.Fatal("the hint must only apply to opencode models failing on OpenCode Go billing")
	}
}

func TestProviderCoverageNamesConnectedProviders(t *testing.T) {
	known := map[string]struct{}{"openai": {}, "opencode": {}}

	if err := checkProviderCoverage("openai", known, false); err != nil {
		t.Fatalf("covered provider rejected: %v", err)
	}
	if err := checkProviderCoverage("opencode-go", known, false); err != nil {
		t.Fatalf("opencode-go shares the OpenCode account: %v", err)
	}
	if err := checkProviderCoverage("anthropic", known, true); err != nil {
		t.Fatalf("SDK-chain providers cannot be checked locally: %v", err)
	}
	if err := checkProviderCoverage("anthropic", map[string]struct{}{}, false); err != nil {
		t.Fatalf("a signed-out profile uses the public catalog: %v", err)
	}

	err := checkProviderCoverage("anthropic", known, false)
	if err == nil {
		t.Fatal("an unconnected provider must fail the start")
	}
	for _, want := range []string{"`anthropic`", "openai, opencode", "opencode auth login"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}
