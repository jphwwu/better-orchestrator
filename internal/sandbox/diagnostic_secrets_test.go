package sandbox

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/redact/redacttest"
)

func TestDiagnosticSecretsEnvFile(t *testing.T) {
	variables, err := parseEnvFile([]byte("DB_PASSWORD=p4Z\nDB_TOKEN=fragNorthfragSouth\nDB_PORT=5432\nDB_NAME=test\nDATABASE_URL=postgres://db:z8W@db.invalid/db"))
	if err != nil {
		t.Fatal(err)
	}
	mask := (EnvFileContents{Variables: variables}).Masker()
	var live strings.Builder
	writer := mask.Writer(&live)
	for _, chunk := range []string{"test 5432 p4Zebra p", "4", "Z fragNorth", "frag", "South z8W\n"} {
		if _, err := writer.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(live.String(), "fragNorth") {
			t.Fatal("live output released the first part of the credential")
		}
	}
	writer.Flush()
	redacttest.Check(t, "host output", live.String(), "test 5432 p4Zebra [masked] [masked] [masked]", "fragNorth", "fragSouth", " p4Z ", "z8W")
}

func TestDiagnosticSecretsHostLimitAndFlush(t *testing.T) {
	mask := (EnvFileContents{Variables: []string{"DB_PASSWORD=p4Z", "DB_TOKEN=fragNorthfragSouth"}}).Masker()
	for _, test := range []struct {
		chunks []string
		limit  int
	}{
		{[]string{"fixture-control p", "4", "Z"}, 64},
		{[]string{"fixture-control fragNorth", "fragSouth truncated"}, 24},
	} {
		var output strings.Builder
		budget := outputBudget{left: test.limit, limit: test.limit, full: make(chan struct{})}
		writer := mask.Writer(budget.writer(&output, nil))
		for _, chunk := range test.chunks {
			if _, err := writer.Write([]byte(chunk)); err != nil {
				t.Fatal(err)
			}
		}
		writer.Flush()
		redacttest.Check(t, "host limit", output.String(), "fixture-control [masked]", "p4Z", "fragNorth", "fragSouth")
	}
}
