package redacttest

import (
	"fmt"
	"testing"
)

type probe struct {
	testing.TB
	report string
}

func (p *probe) Errorf(format string, args ...any) { p.report = fmt.Sprintf(format, args...) }

func TestDiagnosticSecretsScanRejectsEachLeak(t *testing.T) {
	for _, test := range []struct{ output, want string }{
		{"", "fixture lost its harmless control"},
		{`{"reply":"control","error":"fragNorth"}`, "fixture exposed synthetic marker 0"},
		{`{"reply":"control fragSouth"}`, "fixture exposed synthetic marker 1"},
		{`{"reply":"control","error":"[redacted]"}`, ""},
	} {
		p := probe{TB: t}
		Check(&p, "fixture", test.output, "control", "fragNorth", "fragSouth")
		if p.report != test.want {
			t.Error("unexpected scan result or raw output in the failure report")
		}
	}
}
