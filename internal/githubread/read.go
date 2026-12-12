// Package githubread runs the worker's fixed GitHub queries in the service.
package githubread

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

const ToolName = "github_read"
const readRule = "github_read accepts only its structured read operations. Raw gh commands, HTTP methods, GraphQL queries and mutations are refused."

var repositoryName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]*/[a-zA-Z0-9_.-]+$`)

// Validate checks a start or profile grant without contacting GitHub.
func Validate(repositories []string) error {
	for _, repository := range repositories {
		_, name, _ := strings.Cut(repository, "/")
		if !repositoryName.MatchString(repository) || name == "." || name == ".." {
			return errors.New("github_read requires each repository as OWNER/REPO on github.com")
		}
	}
	return nil
}

func granted(repositories []string, name string) bool {
	return slices.ContainsFunc(repositories, func(repo string) bool { return strings.EqualFold(repo, name) })
}

type input struct {
	Operation    string   `json:"operation"`
	Repository   string   `json:"repository"`
	After        string   `json:"after,omitempty"`
	Number       int      `json:"number,omitempty"`
	State        string   `json:"state,omitempty"`
	Labels       []string `json:"labels,omitempty"`
	ProjectID    string   `json:"project_id,omitempty"`
	ProjectAfter string   `json:"project_after,omitempty"`
}

// Read checks the worker grant before selecting and running a service-owned query.
func Read(ctx context.Context, repositories []string, raw json.RawMessage, workerDirectories ...string) (string, error) {
	var request input
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if !json.Valid(raw) || decoder.Decode(&request) != nil {
		return "", errors.New(readRule)
	}
	if Validate([]string{request.Repository}) != nil || !granted(repositories, request.Repository) {
		return "", errors.New("github_read refuses repositories outside the worker's start allowlist")
	}
	query, variables, err := request.query()
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return "", err
	}
	config, err := sandbox.GitHubConfigEnv()
	if err != nil {
		return "", err
	}
	output, err := runGH(ctx, payload, workerDirectories, config)
	if err != nil {
		return "", err
	}
	return request.repositoryResult(output, repositories, config)
}

func runGH(ctx context.Context, payload []byte, workerDirectories []string, config map[string]string) ([]byte, error) {
	binary := os.Getenv("BETTER_ORCHESTRATOR_GH")
	if binary == "" {
		binary = "gh"
	} else if !filepath.IsAbs(binary) {
		return nil, errors.New("BETTER_ORCHESTRATOR_GH must name an absolute host executable")
	}
	path, err := exec.LookPath(binary)
	if err == nil {
		path, err = filepath.EvalSymlinks(path)
	}
	if err != nil || !filepath.IsAbs(path) {
		return nil, errors.New("GitHub read requires gh on the service host")
	}
	for _, dir := range workerDirectories {
		if dir != "" && !sandbox.OutsideWritableRoots(path, dir) {
			return nil, errors.New("gh must be installed outside the worker checkout and runtime directories")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "api", "graphql", "--hostname", "github.com", "--input", "-")
	cmd.Dir = "/"
	cmd.WaitDelay = time.Second
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "GH_NO_EXTENSION_UPDATE_NOTIFIER=1"}
	for name, path := range config {
		cmd.Env = append(cmd.Env, name+"="+path)
	}
	for _, name := range []string{"HOME", "GH_TOKEN", "GITHUB_TOKEN", "HTTPS_PROXY", "NO_PROXY", "SSL_CERT_FILE"} {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	// gh diagnostics can include credentials. Return only data from a successful query.
	var output boundedOutput
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("GitHub read failed; check the service's gh installation, login and repository access")
	}
	return output.buffer.Bytes(), nil
}

func (r input) repositoryResult(output []byte, repositories []string, config map[string]string) (string, error) {
	var response struct {
		Data   struct{ Repository map[string]any }
		Errors []json.RawMessage
	}
	if json.Unmarshal(output, &response) != nil || len(response.Errors) > 0 {
		return "", errors.New("GitHub did not return the requested data")
	}
	canonical, _ := response.Data.Repository["nameWithOwner"].(string)
	if !strings.EqualFold(canonical, r.Repository) {
		return "", errors.New("GitHub did not confirm the requested repository name")
	}
	for _, key := range []string{"issue", "pullRequest", "issueOrPullRequest"} {
		if item, ok := response.Data.Repository[key].(map[string]any); ok {
			if !strings.EqualFold(itemRepository(item), r.Repository) {
				return "", errors.New("GitHub did not confirm the requested item's repository")
			}
		}
	}
	delete(response.Data.Repository, "nameWithOwner")
	for _, field := range []string{"issues", "pullRequests"} {
		filterRepositoryNodes(response.Data.Repository, field, []string{r.Repository})
	}
	issue, _ := response.Data.Repository["issue"].(map[string]any)
	for _, field := range []string{"subIssues", "blockedBy", "blocking"} {
		filterRepositoryNodes(issue, field, repositories)
	}
	if err := r.filterProjects(response.Data.Repository); err != nil {
		return "", err
	}
	data, err := json.Marshal(response.Data.Repository)
	if err != nil {
		return "", err
	}
	for _, secret := range []string{os.Getenv("GH_TOKEN"), os.Getenv("GITHUB_TOKEN"), config["GH_CONFIG_DIR"]} {
		if secret != "" {
			// Marshal the secret with the same escaping as the result, excluding quotes.
			encoded, _ := json.Marshal(secret)
			if bytes.Contains(data, encoded[1:len(encoded)-1]) {
				return "", errors.New("GitHub response contained service credentials or configuration")
			}
		}
	}
	return string(data), nil
}

type boundedOutput struct{ buffer bytes.Buffer }

func (b *boundedOutput) Write(p []byte) (int, error) {
	if b.buffer.Len()+len(p) > 4<<20 {
		return 0, errors.New("GitHub response exceeds 4 MiB")
	}
	return b.buffer.Write(p)
}
