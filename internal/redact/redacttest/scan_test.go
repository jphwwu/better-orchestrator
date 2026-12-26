package redacttest

import "testing"

type probe struct {
	testing.TB
	failed bool
}

func (p *probe) Errorf(string, ...any) { p.failed = true }

func TestDiagnosticSecretsScanRejectsEachLeak(t *testing.T) {
	markers := []string{"fragNorth", "fragSouth", "p4Z", "v8K", "z8W", "foreign-content", "alpha", "headerFixture", "proxyFixture", "argumentFixture", "queryFixture", "unknownFixture", "loginFixture", "sk-fixture999999999", "piece"}
	for _, marker := range markers {
		p := probe{TB: t}
		Check(&p, "injection", "fixture-control "+marker, "fixture-control", markers...)
		if !p.failed {
			t.Fatal("scanner accepted an injected leak")
		}
	}
}
