package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

type Client struct {
	http  *http.Client
	actor role

	workerOwner core.WorkerOwner
}

func CoordinatorClient() (*Client, error) {
	client, err := newClient(coordinator)
	if err != nil {
		return nil, err
	}

	directory, _ := os.Getwd()
	client.workerOwner = currentConversation().owner(directory)

	return client, nil
}

func UserClient() (*Client, error) {
	return newClient(user)
}

// errUnreachable marks a failed connection to the service socket.
var errUnreachable = errors.New("could not reach the orchestrator socket")

func newClient(actor role) (*Client, error) {
	dir, err := StateDirectory()
	if err != nil {
		return nil, err
	}
	return clientForDirectory(dir, actor), nil
}

func clientForDirectory(dir string, actor role) *Client {
	path := socketPath(dir, actor)
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			if err := checkPrivate(dir, os.ModeDir, 0700); err != nil {
				if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
					return nil, fmt.Errorf("%w: %w", errUnreachable, err)
				}
				return nil, err
			}
			if err := checkPrivate(path, os.ModeSocket, 0600); err != nil {
				if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
					return nil, fmt.Errorf("%w: %w", errUnreachable, err)
				}
				return nil, err
			}
			dialer := net.Dialer{Timeout: 2 * time.Second}
			conn, err := dialer.DialContext(ctx, "unix", path)
			if err != nil {
				return nil, fmt.Errorf("%w: %w", errUnreachable, err)
			}
			return conn, nil
		},
	}
	return &Client{http: &http.Client{Transport: transport}, actor: actor}
}

func (c *Client) Start(ctx context.Context, input core.StartInput) (core.Receipt, error) {
	if input.Repository != "" {
		absolute, err := filepath.Abs(input.Repository)
		if err != nil {
			return core.Receipt{}, err
		}
		input.Repository = absolute
	}

	return c.submit(ctx, "/workers", input)
}

func (c *Client) Submit(ctx context.Context, input core.SubmitInput) (core.Receipt, error) {
	return c.submit(ctx, "/requests", input)
}

func (c *Client) submit(ctx context.Context, path string, input any) (core.Receipt, error) {
	body, err := json.Marshal(input)
	if err != nil {
		return core.Receipt{}, err
	}

	return call[core.Receipt](ctx, c, http.MethodPost, path, bytes.NewReader(body))
}

func (c *Client) Cancel(ctx context.Context, workerID string) (core.CancelResult, error) {
	return call[core.CancelResult](ctx, c, http.MethodPost, "/workers/"+url.PathEscape(workerID)+"/cancel", nil)
}

func (c *Client) ClaimWorker(ctx context.Context, id string) (core.WorkerIdentity, error) {
	return call[core.WorkerIdentity](ctx, c, http.MethodPost, "/workers/"+url.PathEscape(id)+"/claim", nil)
}

func (c *Client) RenameWorker(ctx context.Context, input core.RenameInput) (core.WorkerIdentity, error) {
	body, err := json.Marshal(input)
	if err != nil {
		return core.WorkerIdentity{}, err
	}

	return call[core.WorkerIdentity](ctx, c, http.MethodPost, "/workers/rename", bytes.NewReader(body))
}

// RenameConversation sets the label of the conversation ownerID. Only the
// TUI's client may; the coordinator socket has no such route.
func (c *Client) RenameConversation(ctx context.Context, ownerID, label string) (string, error) {
	body, err := json.Marshal(ConversationRename{OwnerID: ownerID, Label: label})
	if err != nil {
		return "", err
	}

	result, err := call[ConversationRename](ctx, c, http.MethodPost, "/conversations/rename", bytes.NewReader(body))
	return result.Label, err
}

// List lists the workers of the calling conversation, or of every
// conversation with all. A caller without a conversation sees every worker.
func (c *Client) List(ctx context.Context, all bool) (core.WorkerList, error) {
	path := "/workers"
	if all {
		path += "?all=true"
	}

	list, err := call[core.WorkerList](ctx, c, http.MethodGet, path, nil)
	// A service that is still running an older build returns long activities.
	return core.CompactWorkerList(list), err
}

func (c *Client) Snapshot(ctx context.Context) (core.Snapshot, error) {
	return call[core.Snapshot](ctx, c, http.MethodGet, "/snapshot", nil)
}

func (c *Client) Status(ctx context.Context, requestID string, includeToolGroups bool) (core.CoordinatorRequest, error) {
	path := "/status/" + url.PathEscape(requestID) + requestDetailsQuery(includeToolGroups)
	return c.requestResult(ctx, path, includeToolGroups)
}

func (c *Client) Wait(ctx context.Context, requestID string, includeToolGroups bool) (core.CoordinatorRequest, error) {
	path := "/wait/" + url.PathEscape(requestID) + requestDetailsQuery(includeToolGroups)
	return c.requestResult(ctx, path, includeToolGroups)
}

func (c *Client) requestResult(ctx context.Context, path string, includeToolGroups bool) (core.CoordinatorRequest, error) {
	raw, err := call[json.RawMessage](ctx, c, http.MethodGet, path, nil)
	if err != nil {
		return core.CoordinatorRequest{}, err
	}

	return decodeRequestResult(raw, includeToolGroups)
}

type WaitReplyResult struct {
	Status string `json:"status"`
	Reply  string `json:"reply,omitempty"`
	Error  string `json:"error,omitempty"`
}

func (c *Client) WaitReply(ctx context.Context, requestID string) (WaitReplyResult, error) {
	// Older daemons ignore reply_only. Request their original diagnostic as well.
	path := "/wait/" + url.PathEscape(requestID) + "?reply_only=true&include_tool_groups=true"
	return call[WaitReplyResult](ctx, c, http.MethodGet, path, nil)
}

func (c *Client) WaitAny(ctx context.Context, includeToolGroups bool) ([]core.CoordinatorRequest, error) {
	if c.workerOwner.OwnerID == "" {
		return nil, core.ErrNoConversation
	}
	if err := c.EnsureSharedService(ctx); err != nil {
		return nil, err
	}

	raw, err := call[[]json.RawMessage](ctx, c, http.MethodPost, "/deliveries/wait"+requestDetailsQuery(includeToolGroups), nil)
	if err != nil {
		return nil, err
	}

	results := make([]core.CoordinatorRequest, 0, len(raw))
	for _, response := range raw {
		result, err := decodeRequestResult(response, includeToolGroups)
		if err != nil {
			return nil, err
		}
		results = append(results, result)
	}

	return results, nil
}

func decodeRequestResult(raw json.RawMessage, includeToolGroups bool) (core.CoordinatorRequest, error) {
	var shape struct {
		StepSummary *json.RawMessage `json:"step_summary"`
	}
	if err := json.Unmarshal(raw, &shape); err != nil {
		return core.CoordinatorRequest{}, err
	}
	if shape.StepSummary != nil {
		var result core.CoordinatorRequest
		err := json.Unmarshal(raw, &result)
		return result, err
	}

	// A daemon that is still running the previous binary returns a full request.
	// Project that response locally since the original call may have delivered it.
	var legacy core.RequestStatus
	if err := json.Unmarshal(raw, &legacy); err != nil {
		return core.CoordinatorRequest{}, err
	}

	return legacy.CoordinatorResult(includeToolGroups), nil
}

func requestDetailsQuery(includeToolGroups bool) string {
	if includeToolGroups {
		return "?include_tool_groups=true"
	}

	return ""
}

func call[Response any](ctx context.Context, c *Client, method, path string, body io.Reader) (Response, error) {
	var result Response
	request, err := http.NewRequestWithContext(ctx, method, "http://orchestrator"+path, body)
	if err != nil {
		return result, err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if c.workerOwner.OwnerID != "" {
		request.Header.Set(workerOwnerHeader, c.workerOwner.OwnerID)
		if c.workerOwner.OwnerLabel != "" {
			request.Header.Set(workerOwnerLabelHeader, c.workerOwner.OwnerLabel)
		}
	}

	response, err := c.http.Do(request)
	if err != nil {
		if c.actor == coordinator && errors.Is(err, errUnreachable) && errors.Is(err, os.ErrPermission) {
			return result, fmt.Errorf("Better Orchestrator is not reachable from here. A worker's final reply goes back to the coordinating agent. %w", err)
		}
		return result, fmt.Errorf("connect to orchestrator (start it with 'better-orchestrator serve'): %w", err)
	}
	defer response.Body.Close()

	decoder := json.NewDecoder(response.Body)
	if response.StatusCode >= 400 {
		var problem struct {
			Error string `json:"error"`
		}
		if err := decoder.Decode(&problem); err != nil {
			return result, fmt.Errorf("orchestrator returned HTTP %d", response.StatusCode)
		}
		return result, errors.New(problem.Error)
	}
	if err := decoder.Decode(&result); err != nil {
		return result, err
	}
	return result, nil
}
