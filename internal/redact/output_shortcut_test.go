package redact

import (
	"strings"
	"testing"
)

func FuzzRedactionShortcutsKeepEveryRegexMatch(f *testing.F) {
	for _, text := range []string{
		"prefix API-KEY\t: northMarker",
		`x-PaſſWoRd" = northMarker`,
		"credential: northMarker\nx-pwd: northMarker\nCOOKIE=northMarker",
		"authorization: bearer northMarker123",
		"Baſic b64Fixture1=\nBEaReR fixture_125",
		"Go password := value",
		"batch: right=12\nhttps://build@example.invalid\nuser:fixture@example.invalid",
		"sk-fixture0000 sk_fixture0000 ghp_fixture0000000000 gho_fixture0000000000",
		"ghu_fixture0000000000 ghs_fixture0000000000 ghr_fixture0000000000",
		"AKIA0000000000000000 AIzafixture0000000000000 xoxb-fixture001 eyJfixture.part.",
		"\xffpassWORD='fixture'\x00",
	} {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if !mayContainAssignment(text) && assignment.MatchString(text) {
			t.Fatal("assignment shortcut missed a regex match")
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
