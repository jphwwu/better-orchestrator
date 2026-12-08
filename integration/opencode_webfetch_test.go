package integration

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// serveFixtureWeb routes the worker's web fetches through a local forward
// proxy that answers for public-looking ".example" hosts. The worker
// configuration denies fetches to loopback addresses, so a fixture document
// cannot be served from an httptest URL directly. Loopback targets bypass
// the proxy, which keeps the scripted provider reachable.
func serveFixtureWeb(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	proxy := httptest.NewServer(handler)
	t.Cleanup(proxy.Close)
	for _, name := range []string{"HTTP_PROXY", "http_proxy"} {
		t.Setenv(name, proxy.URL)
	}
	for _, name := range []string{"NO_PROXY", "no_proxy"} {
		t.Setenv(name, "127.0.0.1,localhost,::1")
	}
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(name, "")
	}
}

func TestInstalledOpenCodeWebFetchBlocksRedirectsToLocalAddresses(t *testing.T) {
	const blockedReply = "The redirect to the local service was blocked."
	const publicReply = "The redirected public document arrived."
	var localFetches, mirrorFetches atomic.Int32
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		localFetches.Add(1)
		_, _ = io.WriteString(w, "Local service secret")
	}))
	t.Cleanup(local.Close)
	serveFixtureWeb(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Host + r.URL.Path {
		case "docs.fixture.example/private":
			http.Redirect(w, r, local.URL+"/secret", http.StatusFound)
		case "docs.fixture.example/moved":
			http.Redirect(w, r, "http://mirror.fixture.example/document", http.StatusFound)
		case "mirror.fixture.example/document":
			mirrorFetches.Add(1)
			_, _ = io.WriteString(w, "Mirror document contents")
		default:
			http.NotFound(w, r)
		}
	})
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if !request.hasTool("webfetch") {
			return map[string]any{"content": "The webfetch tool is unavailable."}
		}
		if request.hasUserText("Follow the public redirect.") {
			if !request.hasResult("public-redirect") {
				return openCodeTool("public-redirect", "webfetch", map[string]string{
					"url": "http://docs.fixture.example/moved", "format": "text",
				})
			}
			if request.resultContains("public-redirect", "mirror document contents") {
				return map[string]any{"content": publicReply}
			}

			return map[string]any{"content": "The public redirect was not followed."}
		}

		if !request.hasResult("private-redirect") {
			return openCodeTool("private-redirect", "webfetch", map[string]string{
				"url": "http://docs.fixture.example/private", "format": "text",
			})
		}
		if request.resultContains("private-redirect", "local service secret") {
			return map[string]any{"content": "The local service leaked."}
		}
		if !request.resultContains("private-redirect", "permission denied") {
			return map[string]any{"content": "The redirect failed for another reason."}
		}

		return map[string]any{"content": blockedReply}
	})

	h := newSessionFixture(t)
	commitInitialFile(h)
	allowFetch := func(requestID, url string) {
		t.Helper()
		approval := waitForPendingApproval(h, requestID, 1)
		if approval.Kind != "web fetch" || approval.Command != url ||
			!strings.Contains(approval.Rights, "follows up to 10 redirects, also to other hosts, without asking again") ||
			!strings.Contains(approval.Rights, "localhost and to literal loopback, private, link-local or reserved IP addresses are blocked") ||
			!strings.Contains(approval.Rights, "host names are not resolved") {
			t.Fatalf("web fetch approval = %+v", approval)
		}
		if code := approvalHTTP(h, filepath.Join(h.stateDir, "tui.sock"), approval.ID, "allow"); code != http.StatusOK {
			t.Fatalf("web fetch approval returned HTTP %d", code)
		}
	}

	// The user allows a public URL that redirects to a loopback service.
	// OpenCode checks the hop against the worker's deny rules and stops.
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--ask-approvals",
		"--task", "Follow the private redirect.")
	allowFetch(worker.RequestID, "http://docs.fixture.example/private")
	blocked := cliJSON[core.Request](h, "wait", worker.RequestID)
	if blocked.Status != "completed" || blocked.Reply != blockedReply {
		t.Fatalf("redirect to a local address = %+v", blocked)
	}
	if len(blocked.Approvals) != 1 || blocked.Approvals[0].State != "allowed" || blocked.Approvals[0].Result != "failed" {
		t.Fatalf("redirect to a local address decision = %+v", blocked.Approvals)
	}
	if fetches := localFetches.Load(); fetches != 0 {
		t.Fatalf("the local redirect target received %d fetches, want 0", fetches)
	}

	// A redirect to another public host is followed within the same
	// allowance, as the approval's rights state.
	public := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", "Follow the public redirect.")
	allowFetch(public.RequestID, "http://docs.fixture.example/moved")
	followed := cliJSON[core.Request](h, "wait", public.RequestID)
	if followed.Status != "completed" || followed.Reply != publicReply {
		t.Fatalf("redirect to a public host = %+v", followed)
	}
	if len(followed.Approvals) != 1 || followed.Approvals[0].State != "allowed" || followed.Approvals[0].Result != "completed" {
		t.Fatalf("redirect to a public host decision = %+v", followed.Approvals)
	}
	if fetches := mirrorFetches.Load(); fetches != 1 {
		t.Fatalf("the public redirect target received %d fetches, want 1", fetches)
	}
}
