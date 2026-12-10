package main

import (
	"context"
	"fmt"
	"io"

	"github.com/jphwwu/better-orchestrator/internal/local"
)

// checkHistoryOption is the hidden serve option update and
// scripts/update-service.sh run on a new build before they switch to it.
const checkHistoryOption = "--check-history"

// runHistoryCheck reads the shared state directory the way a service start of
// this build would and prints what it would not restore. It starts no
// service, takes no lock and writes nothing. It returns errReported when a
// start would fail or would close a worker the running service holds open.
func runHistoryCheck(ctx context.Context, out io.Writer) error {
	dir, err := local.StateDirectory()
	if err != nil {
		return err
	}
	report, err := local.CheckHistory(ctx, dir)
	report.Write(out)
	if err != nil {
		fmt.Fprintln(out, err)
		return errReported
	}
	if !report.OK() {
		return errReported
	}
	return nil
}
