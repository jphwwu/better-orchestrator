package githubread

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestProjectListSuppliesSelectorsForLinkedProjects(t *testing.T) {
	fakeGH(t, `cat > "$HOME/query"
echo '{"data":{"repository":{"nameWithOwner":"Org/Repo","projectsV2":{"edges":[{"cursor":"C1","node":{"id":"P1","title":"First"}},{"cursor":"C2","node":{"id":"P2","title":"Second"}}],"pageInfo":{"endCursor":"C2","hasNextPage":true}}}}}'`)
	t.Setenv("HOME", t.TempDir())
	out, err := Read(t.Context(), []string{"org/repo"}, json.RawMessage(`{"operation":"project_list","repository":"Org/Repo","after":"previous"}`))
	if err != nil {
		t.Fatal(err)
	}
	var response struct {
		ProjectsV2 struct {
			Edges []struct {
				Node struct {
					ID           string
					ProjectAfter string `json:"project_after"`
				}
			}
			PageInfo struct{ EndCursor string }
		}
	}
	if err := json.Unmarshal([]byte(out), &response); err != nil {
		t.Fatal(err)
	}
	projects := response.ProjectsV2
	if len(projects.Edges) != 2 || projects.Edges[0].Node.ProjectAfter != "previous" || projects.Edges[1].Node.ProjectAfter != "C1" || projects.PageInfo.EndCursor != "C2" {
		t.Fatal(out)
	}
	payload := readQuery(t)
	if !strings.Contains(payload.Query, "projectsV2(first:50, after:$after)") || payload.Variables["after"] != "previous" {
		t.Fatal(payload)
	}
}

func TestProjectItemListRequiresLinkedProjectAndRequestedContentRepository(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	fakeGH(t, `cat > "$HOME/query"
echo '{"data":{"repository":{"nameWithOwner":"Org/Repo","projectsV2":{"nodes":[{"id":"P2","items":{"nodes":[{"content":{"repository":{"nameWithOwner":"ORG/REPO"},"number":3,"title":"Visible","state":"OPEN","url":"url"},"status":{"name":"Todo"}},{"content":{"repository":{"nameWithOwner":"Org/Other"},"title":"private"}},{"content":null,"status":{"name":"draft status"}}],"pageInfo":{"endCursor":"next","hasNextPage":true}}}]}}}}'`)
	for _, id := range []string{"P2", "wrong"} {
		raw := json.RawMessage(`{"operation":"project_item_list","repository":"org/repo","project_id":"` + id + `","project_after":"C1","after":"item-cursor"}`)
		out, err := Read(t.Context(), []string{"org/repo", "Org/Other"}, raw)
		if id == "wrong" {
			if err == nil || out != "" {
				t.Fatal("returned items of a different project")
			}
			continue
		}
		if err != nil || !strings.Contains(out, "Visible") || !strings.Contains(out, "Todo") || !strings.Contains(out, "next") || strings.Contains(out, "private") || strings.Contains(out, "draft status") {
			t.Fatalf("%s, %v", out, err)
		}
		payload := readQuery(t)
		for _, field := range []string{"projectsV2(first:1, after:$projectAfter)", "items(first:50, after:$after, query:$itemQuery)", "... on Issue", "... on PullRequest", "fieldValueByName", summary} {
			if !strings.Contains(payload.Query, field) {
				t.Errorf("query missing %s", field)
			}
		}
		if payload.Variables["after"] != "item-cursor" || payload.Variables["projectAfter"] != "C1" || payload.Variables["itemQuery"] != "repo:org/repo" {
			t.Fatal(payload)
		}
	}
}

type queryPayload struct {
	Query     string
	Variables map[string]any
}

func readQuery(t *testing.T) queryPayload {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), "query"))
	if err != nil {
		t.Fatal(err)
	}
	var payload queryPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

func TestIssueAndPullRequestListsOnlyReturnRequestedRepositoryNodes(t *testing.T) {
	for operation, field := range map[string]string{"issue_list": "issues", "pr_list": "pullRequests"} {
		t.Run(operation, func(t *testing.T) {
			fakeGH(t, `echo '{"data":{"repository":{"nameWithOwner":"org/repo","`+field+`":{"nodes":[{"repository":{"nameWithOwner":"Org/Repo"},"title":"visible"},{"repository":{"nameWithOwner":"Org/Other"},"title":"foreign"},{"title":"unidentified"}],"pageInfo":{"hasNextPage":true,"endCursor":"next"}}}}}'`)
			raw, _ := json.Marshal(input{Operation: operation, Repository: "org/repo"})
			out, err := Read(t.Context(), []string{"org/repo", "org/other"}, raw)
			if err != nil || !strings.Contains(out, "visible") || !strings.Contains(out, "next") || strings.Contains(out, "foreign") || strings.Contains(out, "unidentified") {
				t.Fatalf("%s, %v", out, err)
			}
		})
	}
}

func TestIssueAndPullRequestListFiltersUseVariables(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	fakeGH(t, `cat > "$HOME/query"
echo '{"data":{"repository":{"nameWithOwner":"org/repo"}}}'`)
	for _, op := range []string{"issue_list", "pr_list"} {
		for _, state := range []string{"open", "closed", "merged", "all", "invalid"} {
			raw, _ := json.Marshal(map[string]any{"operation": op, "repository": "org/repo", "state": state, "labels": []string{"needs review", "quote\"label"}})
			_, err := Read(t.Context(), []string{"org/repo"}, raw)
			if state == "invalid" || op == "issue_list" && state == "merged" {
				if err == nil {
					t.Errorf("%s accepted %s", op, state)
				}
				continue
			}
			if err != nil {
				t.Errorf("%s %s: %v", op, state, err)
				continue
			}
			payload := readQuery(t)
			if !strings.Contains(payload.Query, "labels:$labels") || !strings.Contains(payload.Query, "states:$states") || strings.Contains(payload.Query, "needs review") || !reflect.DeepEqual(payload.Variables["labels"], []any{"needs review", "quote\"label"}) {
				t.Fatal(payload)
			}
			var want any
			if state != "all" {
				want = []any{strings.ToUpper(state)}
			}
			if !reflect.DeepEqual(payload.Variables["states"], want) {
				t.Errorf("states = %v, want %v", payload.Variables["states"], want)
			}
		}
	}
}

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
