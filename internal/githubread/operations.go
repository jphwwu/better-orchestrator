package githubread

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const page = "(first:50, after:$after)"
const pageInfo = "pageInfo{hasNextPage endCursor}"
const summary = "number title url state"
const comments = "comments" + page + "{nodes{author{login} body url} " + pageInfo + "}"
const identity = "repository{nameWithOwner}"
const details = identity + " " + summary + " body " + comments
const projects = "projectItems" + page + "{nodes{id project{number title url} fieldValueByName(name:\"Status\"){... on ProjectV2ItemFieldSingleSelectValue{name}}} " + pageInfo + "}"
const related = page + "{nodes{repository{nameWithOwner} " + summary + "} " + pageInfo + "}"

var selections = map[string]string{
	"issue_view":    "issue(number:$number){" + details + "}",
	"pr_view":       "pullRequest(number:$number){" + details + "}",
	"issue_list":    "issues" + page + "{nodes{" + summary + "} " + pageInfo + "}",
	"pr_list":       "pullRequests" + page + "{nodes{" + summary + "} " + pageInfo + "}",
	"sub_issues":    "issue(number:$number){" + identity + " subIssues" + related + "}",
	"blocked_by":    "issue(number:$number){" + identity + " blockedBy" + related + "}",
	"blocking":      "issue(number:$number){" + identity + " blocking" + related + "}",
	"project_items": "issueOrPullRequest(number:$number){... on Issue{" + identity + " " + projects + "} ... on PullRequest{" + identity + " " + projects + "}}",
}

func (r input) query() (string, map[string]any, error) {
	selection, ok := selections[r.Operation]
	if !ok {
		return "", nil, errors.New(readRule)
	}
	owner, repo, _ := strings.Cut(r.Repository, "/")
	vars := map[string]any{"owner": owner, "repo": repo}
	if len(r.After) > 4096 {
		return "", nil, errors.New("GitHub page cursor too long")
	}
	if r.After != "" {
		vars["after"] = r.After
	}
	parameters := "$owner:String!,$repo:String!,$after:String"
	if strings.Contains(selection, "$number") {
		if r.Number <= 0 {
			return "", nil, fmt.Errorf("%s requires a positive issue or pull request number", r.Operation)
		}
		vars["number"] = r.Number
		parameters += ",$number:Int!"
	} else if r.Number != 0 {
		return "", nil, fmt.Errorf("%s takes no number", r.Operation)
	}
	return "query(" + parameters + "){repository(owner:$owner,name:$repo){nameWithOwner " + selection + "}}", vars, nil
}

// Relations can point outside the named repository. A node is visible only
// when GitHub identified its repository and that repository was named at start.
func filterRelated(repository map[string]any, field string, allowed []string) {
	issue, _ := repository["issue"].(map[string]any)
	connection, _ := issue[field].(map[string]any)
	if connection == nil {
		return
	}
	nodes, _ := connection["nodes"].([]any)
	connection["nodes"] = slices.DeleteFunc(nodes, func(node any) bool {
		item, _ := node.(map[string]any)
		repo, _ := item["repository"].(map[string]any)
		name, _ := repo["nameWithOwner"].(string)
		return !slices.ContainsFunc(allowed, func(allowed string) bool { return strings.EqualFold(name, allowed) })
	})
}

func Tool(repositories []string) map[string]any {
	return map[string]any{"name": ToolName, "description": "Read GitHub issues, comments, relationships, pull requests and project items in " + strings.Join(repositories, ", ") + ".", "inputSchema": inputSchema()}
}

func inputSchema() map[string]any {
	return map[string]any{"type": "object", "additionalProperties": false, "required": []string{"operation", "repository"}, "properties": map[string]any{
		"operation":  map[string]any{"type": "string", "enum": slices.Sorted(maps.Keys(selections))},
		"repository": map[string]string{"type": "string", "description": "An OWNER/REPO named at worker start."},
		"number":     map[string]any{"type": "integer", "minimum": 1, "description": "Issue or pull request number. Omit for list operations."},
		"after":      map[string]string{"type": "string", "description": "Optional endCursor from the preceding page."},
	}}
}
