package githubpr

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const (
	fixtureHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	otherHead   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	forkMatch   = `{"number":7,"headRefName":"worker/topic","headRepository":{"nameWithOwner":"Fork/Project"}}`
	otherFork   = `{"number":8,"headRefName":"worker/topic","headRepository":{"nameWithOwner":"other/project"}}`
)

const firstDetails = `{"repository":{"pullRequest":{
  "state":"OPEN","isDraft":true,"mergeable":"CONFLICTING","headRefOid":"` + fixtureHead + `",
  "headRefName":"worker/topic","headRepository":{"nameWithOwner":"fork/project"},"reviewDecision":"CHANGES_REQUESTED",
  "reviewThreads":{"nodes":[
    {"id":"thread_1","isResolved":false,"comments":{"nodes":[{"body":"Fix the format.","url":"https://github.com/base/project/pull/7#discussion_r1"}]}},
    {"id":"thread_resolved","isResolved":true,"comments":{"nodes":[{"body":"Resolved."}]}}
  ],"pageInfo":{"hasNextPage":true,"endCursor":"thread_page"}},
  "commits":{"nodes":[{"commit":{"oid":"` + fixtureHead + `","statusCheckRollup":{"state":"PENDING","contexts":{
    "nodes":[
      {"id":"check_failure","name":"build","status":"COMPLETED","conclusion":"FAILURE","detailsUrl":"https://github.com/base/project/actions/runs/19"},
      {"id":"check_pending","name":"lint","status":"IN_PROGRESS"}
    ],"pageInfo":{"hasNextPage":false}
  }}}}]}
}}}`

const secondDetails = `{"repository":{"pullRequest":{
  "state":"OPEN","isDraft":true,"mergeable":"CONFLICTING","headRefOid":"` + fixtureHead + `",
  "headRefName":"worker/topic","headRepository":{"nameWithOwner":"fork/project"},"reviewDecision":"CHANGES_REQUESTED",
  "reviewThreads":{"nodes":[{"id":"thread_2","isResolved":false,"comments":{"nodes":[{"body":"Fix the test.","url":"javascript:alert(1)"}]}}],
  "pageInfo":{"hasNextPage":false}}
}}}`

func TestGitHubLookupMatchesForkAndReadsChecksAndThreads(t *testing.T) {
	target := Target{Base: "base/project", Head: "fork/project", Branch: "worker/topic"}
	calls := 0
	client := Client{Query: func(_ context.Context, query string, vars map[string]any, result any) Status {
		calls++
		switch calls {
		case 1:
			if query != discoveryQuery || vars["owner"] != "base" || vars["name"] != "project" || vars["branch"] != "worker/topic" {
				t.Fatalf("unexpected discovery query or variables: %s %+v", query, vars)
			}
			return decodeFixture(t, discoveryFixture(otherFork, "fork_page"), result)
		case 2:
			if vars["cursor"] != "fork_page" {
				t.Fatalf("unexpected discovery cursor: %+v", vars)
			}
			return decodeFixture(t, discoveryFixture(forkMatch, ""), result)
		case 3:
			if query != detailsQuery || vars["number"] != 7 || vars["checks"] != true {
				t.Fatalf("unexpected detail query or variables: %s %+v", query, vars)
			}
			return decodeFixture(t, firstDetails, result)
		case 4:
			if vars["threadCursor"] != "thread_page" || vars["checks"] != false {
				t.Fatalf("unexpected detail cursor: %+v", vars)
			}
			return decodeFixture(t, secondDetails, result)
		default:
			t.Fatalf("unexpected call %d", calls)
			return Unavailable
		}
	}}

	got, status := client.Lookup(t.Context(), target)
	if status != Observed || got.URL != "https://github.com/base/project/pull/7" || got.Head != fixtureHead ||
		got.State != "OPEN" || !got.Draft || got.Mergeable != "CONFLICTING" || got.ReviewDecision != "CHANGES_REQUESTED" ||
		got.ObservedAt.IsZero() {
		t.Fatalf("observation = %+v, status %q", got, status)
	}
	if got.ChecksState != "PENDING" || len(got.Checks) != 2 || got.Checks[0].State != "FAILURE" ||
		got.Checks[0].URL != "https://github.com/base/project/actions/runs/19" || got.Checks[1].State != "IN_PROGRESS" {
		t.Fatalf("check rollup and links = %+v", got)
	}
	if got.UnresolvedThreads == nil || *got.UnresolvedThreads != 2 || len(got.Findings) != 3 ||
		got.Findings[0].Kind != "review_thread" || got.Findings[1].Kind != "failing_check" ||
		got.Findings[2].Kind != "review_thread" || got.Findings[2].URL != "" {
		t.Fatalf("review threads and selectable findings = %+v", got)
	}
}

func TestFindingIDChangesWhenTheFullCommentChanges(t *testing.T) {
	prefix := strings.Repeat("x", 4096)
	first := newFinding("thread", "review_thread", prefix+"original", "")
	same := newFinding("thread", "review_thread", prefix+"original", "")
	edited := newFinding("thread", "review_thread", prefix+"edited", "")

	if first.Text != edited.Text || first.ID == "" || first.ID != same.ID || first.ID == edited.ID {
		t.Fatal("finding ID must identify the full comment, including text beyond the display limit")
	}
}

func TestGitHubLookupRefusesAmbiguousMissingAndUnlinkedPRs(t *testing.T) {
	for _, tt := range []struct {
		name    string
		number  int
		fixture string
		want    Status
	}{
		{"wrong fork", 0, discoveryFixture(otherFork, ""), Missing},
		{"reused branch", 0, discoveryFixture(forkMatch+","+strings.Replace(forkMatch, `"number":7`, `"number":9`, 1), ""), Ambiguous},
		{"explicit PR on another fork", 8, `{"repository":{"pullRequest":` + otherFork + `}}`, Unlinked},
		{"explicit PR missing", 7, `{"repository":{"pullRequest":null}}`, Missing},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := Client{Query: func(_ context.Context, _ string, _ map[string]any, result any) Status {
				return decodeFixture(t, tt.fixture, result)
			}}

			_, got := client.Lookup(t.Context(), Target{Base: "base/project", Head: "fork/project", Branch: "worker/topic", Number: tt.number})
			if got != tt.want {
				t.Fatalf("status = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGitHubLookupDiscardsPagesFromDifferentHeads(t *testing.T) {
	client := Client{Query: func(_ context.Context, _ string, vars map[string]any, result any) Status {
		if vars["threadCursor"] == nil {
			return decodeFixture(t, firstDetails, result)
		}
		return decodeFixture(t, strings.Replace(secondDetails, fixtureHead, otherHead, 1), result)
	}}

	got, status := client.Lookup(t.Context(), Target{Base: "base/project", Head: "fork/project", Branch: "worker/topic", Number: 7})
	if status != Unavailable || !got.ObservedAt.IsZero() || len(got.Findings) > 0 {
		t.Fatalf("mixed-head observation: %+v, %q", got, status)
	}
}

func TestGitHubCLIFailureClassification(t *testing.T) {
	for _, tt := range []struct {
		name, output, diagnostic string
		want                     Status
	}{
		{"offline", "", "gh: error connecting to api.github.com\n dial tcp: network is unreachable", Offline},
		{"no login", "", "To get started with GitHub CLI, please run: gh auth login", Unauthenticated},
		{"expired login", "HTTP/2.0 401 Unauthorized\r\n\r\n{}", "gh: HTTP 401", Unauthenticated},
		{"primary rate limit", "HTTP/2.0 403 Forbidden\r\nX-RateLimit-Remaining: 0\r\n\r\n{}", "", RateLimited},
		{"secondary rate limit", "HTTP/2.0 403 Forbidden\r\nRetry-After: 30\r\n\r\n{}", "", RateLimited},
		{"GraphQL rate limit", "HTTP/2.0 200 OK\n\n" + `{"errors":[{"type":"RATE_LIMITED"}]}`, "", RateLimited},
		{"permissions", "HTTP/2.0 403 Forbidden\r\n\r\n{}", "fixture-secret", Unavailable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var data any
			got := decodeCLIResponse([]byte(tt.output), tt.diagnostic, errors.New("exit status 1"), &data)
			if got != tt.want {
				t.Fatalf("status = %q, want %q", got, tt.want)
			}
		})
	}
}

func discoveryFixture(nodes, cursor string) string {
	page := `{"hasNextPage":false}`
	if cursor != "" {
		page = `{"hasNextPage":true,"endCursor":"` + cursor + `"}`
	}
	return `{"repository":{"pullRequests":{"nodes":[` + nodes + `],"pageInfo":` + page + `}}}`
}

func decodeFixture(t *testing.T, value string, result any) Status {
	t.Helper()
	if err := json.Unmarshal([]byte(value), result); err != nil {
		t.Fatal(err)
	}
	return Observed
}
