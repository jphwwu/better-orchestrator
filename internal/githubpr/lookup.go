package githubpr

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"
)

type Status string

const (
	Observed        Status = "observed"
	NotObserved     Status = "not_observed"
	NoWorktree      Status = "no_worktree"
	NotGitHub       Status = "not_github"
	Missing         Status = "missing"
	Ambiguous       Status = "ambiguous"
	Unlinked        Status = "unlinked"
	Unauthenticated Status = "unauthenticated"
	RateLimited     Status = "rate_limited"
	Offline         Status = "offline"
	Unavailable     Status = "unavailable"
)

func (s Status) Description() string {
	switch s {
	case Observed:
		return "Observed"
	case NotObserved:
		return "Refresh to inspect GitHub"
	case NoWorktree:
		return "Assigned branch unavailable"
	case NotGitHub:
		return "GitHub remotes unavailable"
	case Missing:
		return "No matching pull request"
	case Ambiguous:
		return "Multiple matches or push destinations"
	case Unlinked:
		return "Pull request head repository or branch does not match the worker"
	case Unauthenticated:
		return "GitHub credentials unavailable or rejected"
	case RateLimited:
		return "GitHub rate limit reached"
	case Offline:
		return "GitHub unreachable"
	default:
		return "GitHub data unavailable"
	}
}

type Target struct {
	Base   string
	Head   string
	Branch string
	Number int
}

type Observation struct {
	Number            int       `json:"number"`
	Repository        string    `json:"repository"`
	URL               string    `json:"url"`
	State             string    `json:"state"`
	Draft             bool      `json:"draft"`
	Mergeable         string    `json:"mergeable"`
	Head              string    `json:"head"`
	ChecksState       string    `json:"checks_state"`
	Checks            []Check   `json:"checks,omitempty"`
	ReviewDecision    string    `json:"review_decision,omitempty"`
	UnresolvedThreads *int      `json:"unresolved_threads,omitempty"`
	Findings          []Finding `json:"findings,omitempty"`
	ObservedAt        time.Time `json:"observed_at"`
}

type Check struct {
	Name  string `json:"name"`
	State string `json:"state"`
	URL   string `json:"url,omitempty"`
}

type Finding struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Text string `json:"text"`
	URL  string `json:"url,omitempty"`
}

func newFinding(id, kind, text, rawURL string) Finding {
	// Bind the selection to the full content before display truncation.
	content := fmt.Sprintf("%q %q %q %q", id, kind, text, rawURL)
	return Finding{
		ID: fmt.Sprintf("%x", sha256.Sum256([]byte(content))), Kind: kind,
		Text: boundedText(text), URL: externalLink(rawURL),
	}
}

type Client struct {
	Query func(ctx context.Context, query string, variables map[string]any, result any) Status
}

type pageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

const maxPages = 20

func (c Client) Lookup(ctx context.Context, target Target) (Observation, Status) {
	owner, name, _ := strings.Cut(target.Base, "/")
	number := target.Number
	if number == 0 {
		var status Status
		number, status = c.discover(ctx, target)
		if status != Observed {
			return Observation{}, status
		}
	}

	variables := map[string]any{
		"owner": owner, "name": name, "number": number,
		"threads": true, "checks": true, "threadCursor": nil, "checkCursor": nil,
	}
	observation := Observation{ChecksState: "unavailable"}
	for range maxPages {
		var data struct {
			Repository *struct {
				PR *pullRequest `json:"pullRequest"`
			} `json:"repository"`
		}
		if status := c.Query(ctx, detailsQuery, variables, &data); status != Observed {
			return Observation{}, status
		}

		if data.Repository == nil || data.Repository.PR == nil {
			return Observation{}, Missing
		}

		pr := data.Repository.PR
		if !pr.matches(target) {
			return Observation{}, Unlinked
		}

		if !ValidHead(pr.Head) || (observation.Head != "" && pr.Head != observation.Head) {
			return Observation{}, Unavailable
		}

		observation.Number, observation.Repository = number, target.Base
		observation.URL = fmt.Sprintf("https://github.com/%s/pull/%d", target.Base, number)
		observation.State, observation.Draft, observation.Mergeable = pr.State, pr.Draft, pr.Mergeable
		observation.Head, observation.ReviewDecision = pr.Head, pr.ReviewDecision
		threads, checks := observation.addPage(pr)
		if !threads.HasNextPage && !checks.HasNextPage {
			observation.ObservedAt = time.Now().UTC()
			return observation, Observed
		}

		if !advance(variables, "threads", "threadCursor", threads) || !advance(variables, "checks", "checkCursor", checks) {
			return Observation{}, Unavailable
		}
	}

	return Observation{}, Unavailable
}

func advance(variables map[string]any, include, cursor string, page pageInfo) bool {
	if page.HasNextPage && (page.EndCursor == "" || page.EndCursor == variables[cursor]) {
		return false
	}

	variables[include], variables[cursor] = page.HasNextPage, page.EndCursor
	return true
}

func (c Client) discover(ctx context.Context, target Target) (int, Status) {
	owner, name, _ := strings.Cut(target.Base, "/")
	variables := map[string]any{"owner": owner, "name": name, "branch": target.Branch, "cursor": nil}
	var match int
	for range maxPages {
		var data struct {
			Repository *struct {
				PullRequests struct {
					Nodes    []pullRequest `json:"nodes"`
					PageInfo pageInfo      `json:"pageInfo"`
				} `json:"pullRequests"`
			} `json:"repository"`
		}
		if status := c.Query(ctx, discoveryQuery, variables, &data); status != Observed {
			return 0, status
		}

		if data.Repository == nil {
			return 0, Missing
		}

		results := data.Repository.PullRequests
		for _, pr := range results.Nodes {
			if !pr.matches(target) || pr.Number <= 0 {
				continue
			}

			if match != 0 && match != pr.Number {
				return 0, Ambiguous
			}

			match = pr.Number
		}

		if !results.PageInfo.HasNextPage {
			if match == 0 {
				return 0, Missing
			}
			return match, Observed
		}

		if results.PageInfo.EndCursor == "" || results.PageInfo.EndCursor == variables["cursor"] {
			break
		}
		variables["cursor"] = results.PageInfo.EndCursor
	}

	return 0, Unavailable
}

type pullRequest struct {
	Number         int    `json:"number"`
	State          string `json:"state"`
	Draft          bool   `json:"isDraft"`
	Mergeable      string `json:"mergeable"`
	Head           string `json:"headRefOid"`
	HeadBranch     string `json:"headRefName"`
	HeadRepository *struct {
		Name string `json:"nameWithOwner"`
	} `json:"headRepository"`
	ReviewDecision string `json:"reviewDecision"`
	Threads        *struct {
		Nodes []struct {
			ID       string `json:"id"`
			Resolved bool   `json:"isResolved"`
			Comments struct {
				Nodes []struct {
					Body string `json:"body"`
					URL  string `json:"url"`
				} `json:"nodes"`
			} `json:"comments"`
		} `json:"nodes"`
		PageInfo pageInfo `json:"pageInfo"`
	} `json:"reviewThreads"`
	Commits *struct {
		Nodes []struct {
			Commit struct {
				OID    string `json:"oid"`
				Rollup *struct {
					State    string `json:"state"`
					Contexts struct {
						Nodes    []checkContext `json:"nodes"`
						PageInfo pageInfo       `json:"pageInfo"`
					} `json:"contexts"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
}

func (pr pullRequest) matches(target Target) bool {
	return pr.HeadRepository != nil && strings.EqualFold(pr.HeadRepository.Name, target.Head) && pr.HeadBranch == target.Branch
}

func (o *Observation) addPage(pr *pullRequest) (threads, checks pageInfo) {
	if pr.Threads != nil {
		threads = pr.Threads.PageInfo
		if o.UnresolvedThreads == nil {
			o.UnresolvedThreads = new(int)
		}

		for _, thread := range pr.Threads.Nodes {
			if thread.Resolved {
				continue
			}

			(*o.UnresolvedThreads)++
			if comments := thread.Comments.Nodes; len(comments) > 0 && thread.ID != "" {
				o.Findings = append(o.Findings, newFinding(thread.ID, "review_thread", comments[0].Body, comments[0].URL))
			}
		}
	}

	if pr.Commits != nil {
		o.ChecksState = "none"
		for _, node := range pr.Commits.Nodes {
			if node.Commit.OID != pr.Head {
				o.ChecksState = "unavailable"
				continue
			}

			if rollup := node.Commit.Rollup; rollup != nil {
				o.ChecksState, checks = rollup.State, rollup.Contexts.PageInfo
				for _, item := range rollup.Contexts.Nodes {
					o.addCheck(item)
				}
			}
		}
	}

	return threads, checks
}

type checkContext struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	DetailsURL string `json:"detailsUrl"`
	Context    string `json:"context"`
	State      string `json:"state"`
	TargetURL  string `json:"targetUrl"`
}

func (o *Observation) addCheck(item checkContext) {
	name, address, state := item.Name, item.DetailsURL, item.Status
	if item.Context != "" {
		name, address, state = item.Context, item.TargetURL, item.State
	} else if item.Status == "COMPLETED" && item.Conclusion != "" {
		state = item.Conclusion
	}

	o.Checks = append(o.Checks, Check{Name: boundedText(name), State: state, URL: externalLink(address)})
	if item.ID != "" && IsFailure(state) {
		o.Findings = append(o.Findings, newFinding(item.ID, "failing_check", name, address))
	}
}

func IsFailure(state string) bool {
	switch state {
	case "FAILURE", "ERROR", "ACTION_REQUIRED", "TIMED_OUT", "STARTUP_FAILURE", "CANCELLED", "STALE":
		return true
	default:
		return false
	}
}

func externalLink(raw string) string {
	address, err := url.Parse(raw)
	if err != nil || (address.Scheme != "https" && address.Scheme != "http") || address.Hostname() == "" || address.User != nil ||
		strings.IndexFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0 {
		return ""
	}

	return raw
}

func boundedText(raw string) string {
	const maxBytes = 4096
	for i := range raw {
		if i >= maxBytes {
			return raw[:i] + "…"
		}
	}
	return raw
}

func ValidHead(head string) bool {
	if len(head) != 40 && len(head) != 64 {
		return false
	}

	return strings.IndexFunc(head, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f')
	}) < 0
}

const discoveryQuery = `query($owner: String!, $name: String!, $branch: String!, $cursor: String) {
  repository(owner: $owner, name: $name) {
    pullRequests(headRefName: $branch, first: 50, after: $cursor) {
      nodes { number headRefName headRepository { nameWithOwner } }
      pageInfo { hasNextPage endCursor }
    }
  }
}`

const detailsQuery = `query($owner: String!, $name: String!, $number: Int!, $threads: Boolean!, $checks: Boolean!, $threadCursor: String, $checkCursor: String) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      state isDraft mergeable headRefOid headRefName reviewDecision headRepository { nameWithOwner }
      reviewThreads(first: 50, after: $threadCursor) @include(if: $threads) {
        nodes { id isResolved comments(first: 1) { nodes { body url } } }
        pageInfo { hasNextPage endCursor }
      }
      commits(last: 1) @include(if: $checks) {
        nodes { commit { oid statusCheckRollup { state contexts(first: 50, after: $checkCursor) {
          nodes {
            ... on CheckRun { id name status conclusion detailsUrl }
            ... on StatusContext { id context state targetUrl }
          }
          pageInfo { hasNextPage endCursor }
        } } } }
      }
    }
  }
}`
