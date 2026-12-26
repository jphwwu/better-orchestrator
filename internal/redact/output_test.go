package redact

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/redact/redacttest"
)

func TestDiagnosticSecretsStructuredReview(t *testing.T) {
	for _, summary := range []string{"bad token: alpha", "Authorization: Bearer alpha", "Basic alpha123="} {
		got := (Filter{}).Text(`{"verdict":"findings","summary":"` + summary + `","findings":[]}`)
		var result struct {
			Verdict, Summary string
			Findings         []string
		}
		if json.Unmarshal([]byte(got), &result) != nil || result.Verdict != "findings" || result.Findings == nil || !strings.Contains(result.Summary, hidden) {
			t.Fatal("credential filtering broke a structured review")
		}
		redacttest.Check(t, "review", got, "findings", "alpha")
	}
}

func TestDiagnosticSecretsPreserveProse(t *testing.T) {
	for _, text := range []string{"Basic tests pass", "The primary key: id", "a bearer of news", `{"verdict":"clean","summary":"Basic tests pass"}`} {
		if (Filter{}).Text(text) != text {
			t.Fatal("filtered ordinary prose")
		}
	}
}

func TestDiagnosticSecretsSplitRecordedText(t *testing.T) {
	const value = "fragNorthfragSouth"
	f := New([]string{value})
	for split := 1; split < len(value); split++ {
		data := `{"parts":[{"text":"control ` + value[:split] + `"},{"text":"` + value[split:] + `!"}]}`
		out, err := f.Record([]byte(data))
		if err != nil || string(out) != `{"parts":[{"text":"control [redacted]"},{"text":"!"}]}` {
			t.Errorf("split %d exposed a credential or changed surrounding text", split)
		}
	}
	out, err := f.Record([]byte(`{"parts":[{"text":"control frag"},{"text":"Northfrag"},{"text":"South!"}]}`))
	if err != nil || string(out) != `{"parts":[{"text":"control [redacted]"},{"text":""},{"text":"!"}]}` {
		t.Fatal("lost surrounding text across three parts")
	}
}

func TestDiagnosticSecretsRecordKeepsUnrelatedWords(t *testing.T) {
	out, err := New([]string{"env-file-database-password"}).Record([]byte(`{"parts":[{"text":"password env-file-database-password port 5432"}]}`))
	if err != nil || !strings.Contains(string(out), "password [redacted] port 5432") {
		t.Fatal("an ordinary suffix of a credential was hidden")
	}
}

func TestDiagnosticSecretsRecordLines(t *testing.T) {
	f := New([]string{"fragNorthfragSouth"})
	out, err := f.RecordLines("{\"text\":\"control fragNorth\"}\n{\"text\":\"fragSouth!\"}\n")
	if err != nil || out != "{\"text\":\"control [redacted]\"}\n{\"text\":\"!\"}\n" {
		t.Fatal("split JSONL text changed or leaked")
	}
	if data, err := f.RecordLines("{\"text\":\"fragNorth"); err == nil || data != "" {
		t.Fatal("malformed record exposed its partial text")
	}
}

func TestDiagnosticSecretsHeaderAndProxy(t *testing.T) {
	basic := base64.StdEncoding.EncodeToString([]byte("loginFixture:p4Z"))
	f := New(Environment([]string{"ANTHROPIC_CUSTOM_HEADERS=Authorization: Basic " + basic + "\nX-API-Key: v8K", "https_proxy=https://proxyFixture:z%38W@example.invalid", "CLAUDE_CODE_SKIP_BEDROCK_AUTH=1"}))
	for _, v := range []string{"p4Z", basic, "loginFixture", "v8K", "proxyFixture", "z8W", "proxyFixture:z%38W"} {
		raw := "control 1 " + v
		redacttest.Check(t, "header or proxy", f.Text(raw), "control 1", v)
		for cut := 1; cut < len(v); cut++ {
			visible := f.Partial("control 1 " + v[:cut])
			if visible != "control 1 " && visible != "control 1 "+hidden {
				t.Fatal("partial value reached a live view")
			}
		}
	}
}

func TestDiagnosticSecretsToolBlocks(t *testing.T) {
	f := New([]string{"fragNorthfragSouth"})
	for _, raw := range []string{"fixture-control fragNorth\nfragSouth!", `{"content":[{"type":"text","text":"fixture-control fragNorth"},{"type":"text","text":"fragSouth!"}]}`} {
		redacttest.Check(t, "tool blocks", f.Text(raw), "fixture-control", "fragNorth", "fragSouth")
	}
}

func TestDiagnosticSecretsKnownProviderKey(t *testing.T) {
	const canary = "sk-fixture999999999"
	err := (Filter{}).Error(errors.New("fixture-control rejected " + canary))
	redacttest.Check(t, "provider failure", err.Error(), "fixture-control", canary)
}

func TestDiagnosticSecretsPreserveReviewFields(t *testing.T) {
	f := New([]string{"clean", "p4Z"})
	text := f.Text(`{"verdict":"clean","reason":"p4Z"}`)
	if text != `{"verdict":"clean","reason":"[redacted]"}` {
		t.Fatal("a short value changed a review verdict")
	}
}

func TestDiagnosticSecretsPartialOverlappingPrefix(t *testing.T) {
	f := New([]string{"fragNorth-piece-fragNorth"})
	redacttest.Check(t, "live reply", f.Partial("control fragNorth-piece-fragNorth"), "control", "fragNorth", "piece")
}

func TestDiagnosticSecretsUntrustedFields(t *testing.T) {
	const marker = "markerSecretFixture"
	f := New([]string{marker})
	for _, key := range []string{"status", "id", "verdict"} {
		redacttest.Check(t, key, f.Text(`{"control":"ok","`+key+`":"`+marker+`"}`), "control", marker)
	}
	for _, raw := range []string{"control sk-fixture999999999", `{"text":"control sk-fixture999999999"}`} {
		redacttest.Check(t, "provider", f.Text(raw), "control", "sk-fixture999999999")
	}
}

func TestDiagnosticSecretsCodeAndFencedReview(t *testing.T) {
	f := New(Environment([]string{"PWD=/project", "DATABASE_URL=postgres://test:x@example.invalid"}))
	const code = "token := lexer.Next()\ntoken:=lexer.Next()\nredis:7.2@sha256:ff\ncd /project && go test"
	if f.Text(code) != code {
		t.Fatal("filter changed harmless code or the working directory")
	}
	const fence = "```json\n"
	const end = "\n```"
	body := `{"verdict":"findings","findings":[{"message":"control token=\"abc\""}]}`
	got := f.Text(fence + body + end)
	if !strings.HasPrefix(got, fence) || !strings.HasSuffix(got, end) || !json.Valid([]byte(got[len(fence):len(got)-len(end)])) {
		t.Fatal("filter damaged the fenced verdict")
	}
	redacttest.Check(t, "fenced review", got, "control", "abc")
}

func TestDiagnosticSecretsKeepOpenCodeGrantWildcard(t *testing.T) {
	const policy = `{"permissions":[{"action":"webfetch","resource":"https://*@127.*?token=globFixture","effect":"deny"}],"providers":{"fixture":{"apiKey":"k8R"}}}`
	f := New(Environment([]string{"OPENCODE_CONFIG_CONTENT=" + policy}))
	if got := f.Text("./check.sh *"); got != "./check.sh *" {
		t.Fatal("a generated URL glob hid the grant's wildcard")
	}
	redacttest.Check(t, "provider", f.Text("control k8R globFixture"), "control", "k8R", "globFixture")
	// The same character still needs masking when it is a password.
	f = New(Setting("HTTPS_PROXY", "https://user:*@example.invalid"))
	redacttest.Check(t, "password", f.Text("control *"), "control", "*")
}
