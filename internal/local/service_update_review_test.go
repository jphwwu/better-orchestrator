package local

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
)

func TestFailedUpdateRestoresThePreviousExecutableAndService(t *testing.T) {
	dir := t.TempDir()
	executable := filepath.Join(dir, "better-orchestrator")
	candidate := filepath.Join(dir, "candidate")
	writeUpdateFixture(t, executable, "old binary")
	writeUpdateFixture(t, candidate, "new binary")
	original, err := os.Stat(executable)
	if err != nil {
		t.Fatal(err)
	}
	startFailure := errors.New("new service crashed")
	restored := false

	_, err = activateInstalledBuild(dir, candidate, goServiceUpdate{Executable: executable}, func() (ServiceIdentity, error) {
		backup, err := os.Stat(executable + ".previous")
		if err != nil || !os.SameFile(original, backup) {
			t.Fatalf("previous executable was not hard-linked: %v", err)
		}
		if data, err := os.ReadFile(executable); err != nil || string(data) != "new binary" {
			t.Fatalf("executable at restart = %q, %v", data, err)
		}
		return ServiceIdentity{}, serviceStartFailure{startFailure}
	}, func() error {
		info, err := os.Stat(executable)
		restored = err == nil && os.SameFile(original, info)
		return err
	})

	if !restored || !errors.Is(err, startFailure) || !strings.Contains(err.Error(), filepath.Join(dir, "service.log")) {
		t.Fatalf("rollback restored=%v, error=%v", restored, err)
	}
}

func TestUpdateVerifiesTheCandidateVersionCommand(t *testing.T) {
	candidate := filepath.Join(t.TempDir(), "better-orchestrator")
	build := buildinfo.Build{Version: "v1", Commit: "0123456789ab"}
	writeUpdateFixture(t, candidate, `#!/bin/sh
[ "$1" = version ] && [ "$2" = --json ] || exit 2
printf '%s\n' '{"version":"v1","commit":"0123456789ab","date":"","dirty":false}'
`)
	if err := verifyUpdateCandidate(t.Context(), candidate, build); err != nil {
		t.Fatal(err)
	}

	writeUpdateFixture(t, candidate, "#!/bin/sh\necho 'candidate could not start' >&2\nexit 1\n")
	if err := verifyUpdateCandidate(t.Context(), candidate, build); err == nil || !strings.Contains(err.Error(), "candidate could not start") {
		t.Fatalf("failed preflight = %v, want the candidate error", err)
	}
	writeUpdateFixture(t, candidate, "#!/bin/sh\nprintf '%s\\n' '{\"version\":\"wrong\"}'\n")
	if err := verifyUpdateCandidate(t.Context(), candidate, build); err == nil {
		t.Fatal("candidate with different build metadata passed preflight")
	}
}

func TestUpdateRunsTheCandidatesHistoryCheckOnTheStateDirectory(t *testing.T) {
	state := t.TempDir()
	candidate := filepath.Join(t.TempDir(), "better-orchestrator")
	writeUpdateFixture(t, candidate, `#!/bin/sh
[ "$1" = serve ] && [ "$2" = --check-history ] && [ "$BETTER_ORCHESTRATOR_STATE_DIR" = "`+state+`" ] || exit 2
echo 'Not restored: record request_OLD.json skipped: unknown field'
`)
	if err := verifyCandidateHistory(t.Context(), candidate, state); err != nil {
		t.Fatal(err)
	}

	writeUpdateFixture(t, candidate, `#!/bin/sh
echo 'Would close the running worker worker_OPEN: worker worker_OPEN loaded closed (records request_A.json): worker role and checkout disagree'
exit 1
`)
	err := verifyCandidateHistory(t.Context(), candidate, state)
	if err == nil || !strings.Contains(err.Error(), "worker_OPEN") || !strings.Contains(err.Error(), "request_A.json") ||
		!strings.Contains(err.Error(), "the running service stays as it is") {
		t.Fatalf("failed history check = %v, want the workers and records named", err)
	}
}

func TestUpdateDirectsCheckoutBuildsToTheMaintainerScript(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.CommandContext(t.Context(), "git", "init", "-q", dir)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, output)
	}
	executable := filepath.Join(dir, "better-orchestrator")
	writeUpdateFixture(t, executable, "checkout binary")
	for _, err := range []error{
		checkUpdateExecutable(executable),
		updateInstallationMismatch(42, executable, "/installed/better-orchestrator"),
	} {
		if err == nil || !strings.Contains(err.Error(), "this binary is built from a checkout; run scripts/update-service.sh in that checkout") {
			t.Errorf("checkout update = %v", err)
		}
	}
}

func TestServiceIdentityDistinguishesOldRouteFromTransportFailure(t *testing.T) {
	old := &Client{http: &http.Client{Transport: profileTestTransport{http.NewServeMux()}}}
	_, err := old.ServiceIdentity(t.Context())
	if !errors.Is(err, ErrServiceBuildUnsupported) {
		t.Fatalf("service identity from old service = %v", err)
	}
	unreachable := &Client{http: &http.Client{Transport: autostartProbe(func(*http.Request) (*http.Response, error) {
		return nil, context.DeadlineExceeded
	})}}
	_, err = unreachable.ServiceIdentity(t.Context())
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrServiceBuildUnsupported) {
		t.Fatalf("timed-out service identity = %v", err)
	}
}

func writeUpdateFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0700); err != nil {
		t.Fatal(err)
	}
}
