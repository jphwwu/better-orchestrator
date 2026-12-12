package githubread

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadSupportsRelatedIssuesPullRequestsAndProjectItems(t *testing.T) {
	for _, tc := range []struct {
		operation, field string
		number           int
	}{
		{"sub_issues", "subIssues", 29}, {"blocked_by", "blockedBy", 29}, {"blocking", "blocking", 29},
		{"pr_view", "pullRequest", 3}, {"issue_list", "issues", 0}, {"pr_list", "pullRequests", 0}, {"project_items", "projectItems", 29},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			foreign := ""
			if tc.operation == "sub_issues" || tc.operation == "blocked_by" || tc.operation == "blocking" {
				foreign = `,{"repository":{"nameWithOwner":"Org/Other"},"title":"private"}`
			}
			fakeGH(t, `query=$(cat)
case "$query" in *'`+tc.field+`('* ) ;; *) exit 1 ;; esac
echo '{"data":{"repository":{"nameWithOwner":"Org/Repo","issue":{"repository":{"nameWithOwner":"Org/Repo"},"`+tc.field+`":{"nodes":[{"repository":{"nameWithOwner":"Org/Repo"},"title":"visible"}`+foreign+`]}}}}}'`)
			raw, _ := json.Marshal(input{Operation: tc.operation, Repository: "Org/Repo", Number: tc.number})
			out, err := Read(t.Context(), []string{"org/repo"}, raw)
			if err != nil || !strings.Contains(out, "visible") || strings.Contains(out, "private") {
				t.Fatalf("reply %q, error %v", out, err)
			}
		})
	}
}

func TestReadRefusesRawInputsAndOtherRepositoriesBeforeRunningGH(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	fakeGH(t, `echo ran > "$HOME/gh-ran"`)
	for _, tc := range []struct{ raw, rule string }{
		{`{"operation":"issue_view","number":1,"repository":"a/other"}`, "allowlist"},
		{`{"operation":"gh issue create","repository":"a/b"}`, "structured read"},
		{`{"operation":"issue_view","repository":"a/b","number":1,"command":"gh api -X POST"}`, "structured read"},
		{`{"operation":"issue_view","repository":"a/b","number":1,"query":"mutation { x }"}`, "structured read"},
	} {
		if _, err := Read(t.Context(), []string{"a/b"}, json.RawMessage(tc.raw)); err == nil || !strings.Contains(err.Error(), tc.rule) {
			t.Errorf("%s: %v", tc.raw, err)
		}
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("HOME"), "gh-ran")); !os.IsNotExist(err) {
		t.Fatal("a refused request ran gh")
	}
}
