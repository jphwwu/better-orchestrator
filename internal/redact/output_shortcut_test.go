package redact

import (
	"regexp"
	"strings"
	"testing"
)

// Keep the full expression as an independent oracle for the shortcut,
// including its treatment of Go short declarations.
var assignment = regexp.MustCompile(`(?i)\b([\w-]*(?:api[-_]?key|token|secret|password|passwd|authorization|cookie|credential)|pwd)["']?[ \t]*[=:][ \t]*("(?:\\.|[^"\\])*"?|'[^']*'?|(?:basic|bearer)\s+[^\s",;&}\x27]+|[^\s",;&}\x27]+)`)

func fullAssignmentFilter(text string) string {
	return assignment.ReplaceAllStringFunc(text, func(match string) string {
		// A Go short variable declaration is not a credential.
		name, rest, _ := strings.Cut(match, ":")
		if strings.HasPrefix(rest, "=") && !strings.Contains(name, "=") {
			return match
		}
		return assignment.ReplaceAllString(match, "${1}="+hidden)
	})
}

func FuzzRedactionShortcutsKeepEveryRegexMatch(f *testing.F) {
	for _, text := range []string{
		"prefix API-KEY\t: northMarker",
		`x-PaſſWoRd" = northMarker`,
		"credential: northMarker\nx-pwd: northMarker\nCOOKIE=northMarker",
		"authorization: bearer northMarker123",
		"Baſic b64Fixture1=\nBEaReR fixture_125",
		"Go password := value",
		"notpwd=secret:inner;pwd=again",
		"pwd=,cookie='first\nline'pwd:\"last",
		"authorization: bearer\nfixture\ntoken:=lexer.Next()",
		"Key-ſecret=first, paſſword : second",
		"pwd='first'pwd=\"second\"password=third",
		"batch: right=12\nhttps://build@example.invalid\nuser:fixture@example.invalid",
		"sk-fixture0000 sk_fixture0000 ghp_fixture0000000000 gho_fixture0000000000",
		"ghu_fixture0000000000 ghs_fixture0000000000 ghr_fixture0000000000",
		"AKIA0000000000000000 AIzafixture0000000000000 xoxb-fixture001 eyJfixture.part.",
		"\xffpassWORD='fixture'\x00",
	} {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if got, want := maskAssignments(text), fullAssignmentFilter(text); got != want {
			t.Fatal("assignment shortcut changed the result")
		}
		if !mayContainAuthorization(text) && auth.MatchString(text) {
			t.Fatal("authorization shortcut missed a regex match")
		}
		if got, want := ProviderKeys(text), knownKeyShapes.ReplaceAllString(text, hidden); got != want {
			t.Fatal("provider-key shortcut changed the result")
		}
	})
}

func TestRedactionShortcutPreservesMixedToolOutput(t *testing.T) {
	line := "Build task: right=12 Batch 25 finished at 19:45.\n"
	prefix := strings.Repeat(line, 30_000)
	input := prefix + "PaſſWoRd: fixtureNorth\nbaſic fixture_125\nAIzafixture0000000000000"
	want := prefix + "PaſſWoRd=[redacted]\nbaſic [redacted]\n[redacted]"
	if (Filter{}).Text(input) != want {
		t.Fatal("large tool output changed outside its synthetic credentials, or exposed them")
	}
}

func TestAssignmentBoundariesInLargeOutput(t *testing.T) {
	plain := strings.Repeat("plain text ", 9000)
	longName := strings.Repeat("build_", 1024) + "APIKEY"
	in := "token=\"first\npassword: nested\"pwd:second\n" + plain +
		"notpwd=secret:third\nx-pwd\t= 'fourth\nline'\n" +
		longName + "\" \t: fifth\n" + plain +
		"token:=lexer.Next()\nAuthorization: Bearer\nfixtureSix\n" +
		"PaſſWoRd: \"seventh\\\"\nline"
	want := "token=[redacted]pwd=[redacted]\n" + plain +
		"notpwd=secret=[redacted]\nx-pwd=[redacted]\n" +
		longName + "=[redacted]\n" + plain +
		"token:=lexer.Next()\nAuthorization=[redacted]\nPaſſWoRd=[redacted]"
	if (Filter{}).Text(in) != want {
		t.Fatal("filter skipped an assignment or changed surrounding text")
	}
}
