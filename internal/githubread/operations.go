package githubread

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const page = "(first:50, after:$after)"
const filteredPage = "(first:50, after:$after, states:$states, labels:$labels)"
const pageInfo = "pageInfo{hasNextPage endCursor}"
const summary = "number title url state"
const comments = "comments" + page + "{nodes{author{login} body url} " + pageInfo + "}"
const identity = "repository{nameWithOwner}"
const details = identity + " " + summary + " body " + comments
const projectStatus = `fieldValueByName(name:"Status"){... on ProjectV2ItemFieldSingleSelectValue{name}}`
const projects = "projectItems" + page + "{nodes{id project{number title url} " + projectStatus + "} " + pageInfo + "}"
const projectContent = "content{... on Issue{" + identity + " " + summary + "} ... on PullRequest{" + identity + " " + summary + "}}"

// A project can span many repositories. GitHub filters before it pages, so
// the requested repository's items are not scattered over empty pages.
const projectItemPage = "items(first:50, after:$after, query:$itemQuery){nodes{status:" + projectStatus + " " + projectContent + "} " + pageInfo + "}"
const related = page + "{nodes{repository{nameWithOwner} " + summary + "} " + pageInfo + "}"

var selections = map[string]string{
	"issue_view":        "issue(number:$number){" + details + "}",
	"pr_view":           "pullRequest(number:$number){" + details + "}",
	"issue_list":        "issues" + filteredPage + "{nodes{" + identity + " " + summary + "} " + pageInfo + "}",
	"pr_list":           "pullRequests" + filteredPage + "{nodes{" + identity + " " + summary + "} " + pageInfo + "}",
	"sub_issues":        "issue(number:$number){" + identity + " subIssues" + related + "}",
	"blocked_by":        "issue(number:$number){" + identity + " blockedBy" + related + "}",
	"blocking":          "issue(number:$number){" + identity + " blocking" + related + "}",
	"project_list":      "projectsV2" + page + "{edges{cursor node{id number title url}} " + pageInfo + "}",
	"project_item_list": "projectsV2(first:1, after:$projectAfter){nodes{id " + projectItemPage + "}}",
	"project_items":     "issueOrPullRequest(number:$number){... on Issue{" + identity + " " + projects + "} ... on PullRequest{" + identity + " " + projects + "}}",
}

func (r input) query() (string, map[string]any, error) {
	selection, ok := selections[r.Operation]
	if !ok {
		return "", nil, errors.New(readRule)
	}
	owner, repo, _ := strings.Cut(r.Repository, "/")
	vars := map[string]any{"owner": owner, "repo": repo}
	if len(r.After) > 4096 || len(r.ProjectAfter) > 4096 {
		return "", nil, errors.New("GitHub page cursor too long")
	}
	if r.After != "" {
		vars["after"] = r.After
	}
	parameters := "$owner:String!,$repo:String!,$after:String"
	switch r.Operation {
	case "issue_list", "pr_list":
		stateType := "IssueState"
		if r.Operation == "pr_list" {
			stateType = "PullRequestState"
		}
		parameters += ",$states:[" + stateType + "!],$labels:[String!]"
		switch r.State {
		case "", "all":
		case "open", "closed", "merged":
			if r.State == "merged" && r.Operation != "pr_list" {
				return "", nil, errors.New("merged is a pull request state")
			}
			vars["states"] = []string{strings.ToUpper(r.State)}
		default:
			return "", nil, errors.New("unknown GitHub list state")
		}
		if len(r.Labels) != 0 {
			vars["labels"] = r.Labels
		}
	default:
		if r.State != "" || r.Labels != nil {
			return "", nil, errors.New("state and labels apply only to issue_list and pr_list")
		}
	}
	if r.Operation == "project_item_list" {
		if r.ProjectID == "" {
			return "", nil, errors.New("project_item_list requires a project_id from project_list")
		}
		parameters += ",$projectAfter:String,$itemQuery:String"
		vars["itemQuery"] = "repo:" + r.Repository
		if r.ProjectAfter != "" {
			vars["projectAfter"] = r.ProjectAfter
		}
	} else if r.ProjectAfter != "" || r.ProjectID != "" {
		return "", nil, errors.New("project_id and project_after apply only to project_item_list")
	}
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

func itemRepository(node any) string {
	item, _ := node.(map[string]any)
	repo, _ := item["repository"].(map[string]any)
	name, _ := repo["nameWithOwner"].(string)
	return name
}

// A node is visible only when GitHub identified its repository.
func filterRepositoryNodes(parent map[string]any, field string, allowed []string) {
	connection, _ := parent[field].(map[string]any)
	if connection == nil {
		return
	}
	nodes, _ := connection["nodes"].([]any)
	connection["nodes"] = slices.DeleteFunc(nodes, func(node any) bool {
		return !granted(allowed, itemRepository(node))
	})
}

// Select a project through the repository's own connection, so a change
// between calls cannot make an unlinked project readable. Item and project
// cursors paginate separate connections.
func (r input) filterProjects(repository map[string]any) error {
	projects, _ := repository["projectsV2"].(map[string]any)
	switch r.Operation {
	case "project_list":
		previous := r.After
		edges, ok := projects["edges"].([]any)
		if !ok {
			return errors.New("GitHub did not return linked projects")
		}
		for _, raw := range edges {
			edge, _ := raw.(map[string]any)
			node, _ := edge["node"].(map[string]any)
			cursor, _ := edge["cursor"].(string)
			if node == nil || cursor == "" {
				return errors.New("GitHub returned an incomplete project edge")
			}
			node["project_after"] = previous
			previous = cursor
		}
	case "project_item_list":
		nodes, _ := projects["nodes"].([]any)
		if len(nodes) != 1 {
			return errors.New("project not found in the repository; refresh project_list")
		}
		project, _ := nodes[0].(map[string]any)
		if project["id"] != r.ProjectID {
			return errors.New("linked project changed; refresh project_list")
		}
		items, _ := project["items"].(map[string]any)
		entries, ok := items["nodes"].([]any)
		if !ok {
			return errors.New("GitHub did not return the project's items")
		}
		items["nodes"] = slices.DeleteFunc(entries, func(raw any) bool {
			item, _ := raw.(map[string]any)
			return !strings.EqualFold(itemRepository(item["content"]), r.Repository)
		})
	}
	return nil
}

func Tool(repositories []string) map[string]any {
	return map[string]any{"name": ToolName, "description": "Read GitHub issues, comments, relationships, pull requests and project items in " + strings.Join(repositories, ", ") + ".", "inputSchema": inputSchema()}
}

func inputSchema() map[string]any {
	return map[string]any{"type": "object", "additionalProperties": false, "required": []string{"operation", "repository"}, "properties": map[string]any{
		"operation":     map[string]any{"type": "string", "enum": slices.Sorted(maps.Keys(selections))},
		"repository":    map[string]string{"type": "string", "description": "An OWNER/REPO named at worker start."},
		"number":        map[string]any{"type": "integer", "minimum": 1, "description": "Issue or pull request number. Omit for list operations."},
		"state":         map[string]any{"type": "string", "enum": []string{"open", "closed", "all", "merged"}, "description": "issue_list and pr_list only. merged applies only to pull requests."},
		"labels":        map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "Optional label names for issue_list and pr_list."},
		"project_id":    map[string]string{"type": "string", "description": "For project_item_list, copy id from the project_list node."},
		"project_after": map[string]string{"type": "string", "description": "For project_item_list, copy project_after from the same project_list node."},
		"after":         map[string]string{"type": "string", "description": "Optional endCursor from the preceding page."},
	}}
}
