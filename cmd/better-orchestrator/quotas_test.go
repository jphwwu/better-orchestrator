package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

type fakeQuotas struct {
	calls int
	err   error
}

func (f *fakeQuotas) AccountQuotas(context.Context) (core.AccountQuotaReport, error) {
	f.calls++
	return core.AccountQuotaReport{Sources: []core.AccountQuotaSource{{Source: core.QuotaSourceCodex, Status: core.QuotaNoData, Reason: "none yet"}}}, f.err
}

func TestQuotasPrintsTheServicesReportAsJSON(t *testing.T) {
	source := &fakeQuotas{}
	var out bytes.Buffer

	err := runQuotas(t.Context(), nil, &out, source)

	var printed core.AccountQuotaReport
	if err != nil || json.Unmarshal(out.Bytes(), &printed) != nil || len(printed.Sources) != 1 || printed.Sources[0].Reason != "none yet" {
		t.Fatalf("output = %q, error %v", out.String(), err)
	}
}

func TestQuotasPassesThePlainErrorOfTheService(t *testing.T) {
	var out bytes.Buffer

	err := runQuotas(t.Context(), nil, &out, &fakeQuotas{err: errors.New("update the service")})

	if err == nil || err.Error() != "update the service" || out.Len() != 0 {
		t.Errorf("output %q, error %v", out.String(), err)
	}
}

func TestQuotasRefusesArguments(t *testing.T) {
	for _, args := range [][]string{{"extra"}, {"--nonsense"}} {
		source := &fakeQuotas{}
		if err := runQuotas(t.Context(), args, new(bytes.Buffer), source); err == nil || source.calls != 0 {
			t.Errorf("%v: error %v, calls %d", args, err, source.calls)
		}
	}
}
