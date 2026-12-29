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
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

type Client struct {
	http  *http.Client
	actor role

	workerOwner    core.WorkerOwner
	privateSession bool

	// restartable lets a call that finds the shared service gone start it
	// again; see RestartServiceOnLoss.
	restartable bool
}

// RestartServiceOnLoss makes the client's calls survive a restart of the
// shared service: a call that finds the service unreachable starts it from
// this binary and tries once more.
func (c *Client) RestartServiceOnLoss() { c.restartable = true }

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
	return clientForSocket(dir, actor, SocketIdentity{})
}

// SocketIdentity distinguishes successive listeners at the same path.
type SocketIdentity struct {
	device, inode uint64
	modified      time.Time
}

func socketIdentity(path string) (SocketIdentity, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return SocketIdentity{}, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	return SocketIdentity{uint64(stat.Dev), uint64(stat.Ino), info.ModTime()}, nil
}

// DiscoveredClient binds every TUI request, including deferred actions, to
// the socket which supplied this session's list.
func DiscoveredClient(session SessionInfo) (*Client, SocketIdentity, error) {
	identity, err := socketIdentity(socketPath(session.StateDir, user))
	if err != nil {
		return nil, SocketIdentity{}, err
	}
	client := clientForSocket(session.StateDir, user, identity)
	client.privateSession = !session.Shared
	return client, identity, nil
}

// SocketProcess is the birth identity recorded for a discovered user socket.
// A zero value means the registration could not be tied to that socket.
type SocketProcess struct {
	owner socketOwner
}

// DiscoveredSocketProcess reads the existing registration for this listener.
// A stale, missing or unreadable registration is no evidence about it.
func DiscoveredSocketProcess(session SessionInfo, socket SocketIdentity) SocketProcess {
	owner, err := readSocketOwner(filepath.Join(session.StateDir, "."+string(user)+".socket-owner"))
	if err != nil || owner.Boot == "" || owner.Process.PID <= 1 || owner.Process.Started <= 0 ||
		owner.Device != socket.device || owner.Inode != socket.inode || !owner.Modified.Equal(socket.modified) {
		return SocketProcess{}
	}
	return SocketProcess{owner: owner}
}

// Ended reports whether the registered process is known to have ended, even
// if the service removed its socket and registration during shutdown.
func (p SocketProcess) Ended() bool {
	return p != (SocketProcess{}) && checkFormerSocketOwner(p.owner) == nil
}

func clientForSocket(dir string, actor role, expected SocketIdentity) *Client {
	path := socketPath(dir, actor)
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			if err := checkPrivate(dir, os.ModeDir, 0700); err != nil {
				if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
					return nil, fmt.Errorf("%w: %w", errUnreachable, err)
				}
				return nil, fmt.Errorf("%w: %w", errNotSent, err)
			}
			if err := checkPrivate(path, os.ModeSocket, 0600); err != nil {
				if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
					return nil, fmt.Errorf("%w: %w", errUnreachable, err)
				}
				return nil, fmt.Errorf("%w: %w", errNotSent, err)
			}
			dialer := net.Dialer{Timeout: 2 * time.Second}
			conn, err := dialer.DialContext(ctx, "unix", path)
			if err != nil {
				return nil, fmt.Errorf("%w: %w", errUnreachable, err)
			}
			// Check after connecting and before the transport writes a request.
			if expected != (SocketIdentity{}) {
				if current, err := socketIdentity(path); err != nil || current != expected {
					_ = conn.Close()
					return nil, fmt.Errorf("%w: session socket changed", errNotSent)
				}
			}
			return conn, nil
		},
	}
	return &Client{http: &http.Client{Transport: transport}, actor: actor}
}

func (c *Client) Start(ctx context.Context, input core.StartInput) (core.StartReceipt, error) {
	if input.Repository != "" {
		absolute, err := filepath.Abs(input.Repository)
		if err != nil {
			return core.StartReceipt{}, err
		}
		input.Repository = absolute
	}

	path := "/workers"
	switch {
	case input.Reviewer.MayReview(input.Profile, input.NoReview, input.Task):
		path = "/v5/workers"
	case input.RequiredCases != nil:
		path = "/v4/workers"
	case input.RunBudget != nil:
		path = "/v3/workers"
	case input.ProjectOnly:
		path = "/v2/workers"
	}
	body, err := json.Marshal(input)
	if err != nil {
		return core.StartReceipt{}, err
	}
	return call[core.StartReceipt](ctx, c, http.MethodPost, path, bytes.NewReader(body))
}

func (c *Client) WaitForWorktree(ctx context.Context, workerID string) (core.ReadyWorktree, error) {
	return call[core.ReadyWorktree](ctx, c, http.MethodGet, "/workers/"+url.PathEscape(workerID)+"/wait-worktree", nil)
}

// Keep the precondition on the existing user submit route. Its strict
// decoder makes an older service refuse before applying any delivery.
type userSubmission struct {
	core.SubmitInput
	Expected *core.MessageTarget `json:"if_target,omitempty"`
}

func (c *Client) Submit(ctx context.Context, input core.SubmitInput) (core.Receipt, error) {
	path := "/requests"
	if input.Reviewer.MayReview(input.Profile, input.NoReview, input.Task) {
		path = "/v3/requests"
	}
	var body any = input
	if c.actor == user && input.MessageTarget != nil {
		body = userSubmission{SubmitInput: input, Expected: input.MessageTarget}
	}
	receipt, err := c.submit(ctx, path, body)
	if c.actor == user && input.Delivery == core.DeliveryNow && input.SubmissionID != "" {
		var response httpResponseError
		if errors.As(err, &response) && response.status == http.StatusBadRequest &&
			response.message == "only the coordinating agent can supply a submission ID" {
			return receipt, errOlderService
		}
	}
	return receipt, err
}

func (c *Client) submit(ctx context.Context, path string, input any) (core.Receipt, error) {
	body, err := json.Marshal(input)
	if err != nil {
		return core.Receipt{}, err
	}

	return call[core.Receipt](ctx, c, http.MethodPost, path, bytes.NewReader(body))
}

func (c *Client) Cancel(ctx context.Context, workerID string, options core.CancelOptions) (core.CancelResult, error) {
	body, err := json.Marshal(options)
	if err != nil {
		return core.CancelResult{}, err
	}

	return call[core.CancelResult](ctx, c, http.MethodPost, "/workers/"+url.PathEscape(workerID)+"/cancel", bytes.NewReader(body))
}

// The TUI's original status and restart routes never delivered results.
// Coordinator requests need proof of the new contract before any effect.
func (c *Client) deliveryPath(path string) string {
	if c.actor == user {
		return path
	}
	return "/v2" + path
}

// Restart restarts a running request with another model. A missing request
// keeps its own error; an older service without the route says so.
func (c *Client) Restart(ctx context.Context, input core.RestartInput) (core.RestartResult, error) {
	id := input.RequestID
	input.RequestID = ""
	body, err := json.Marshal(input)
	if err != nil {
		return core.RestartResult{}, err
	}

	return call[core.RestartResult](ctx, c, http.MethodPost, c.deliveryPath("/requests/"+url.PathEscape(id)+"/restart"), bytes.NewReader(body))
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

// ListWorkerCosts requires a service that can reconcile explicit assignments.
// An old list route could silently ignore the selection.
func (c *Client) ListWorkerCosts(ctx context.Context, all bool, changes []string) (core.WorkerList, error) {
	query := url.Values{"change": changes}
	if all {
		query.Set("all", "true")
	}
	return call[core.WorkerList](ctx, c, http.MethodGet, "/v2/workers/costs?"+query.Encode(), nil)
}

// ListClosedWorkers returns the closed workers visible to this conversation.
func (c *Client) ListClosedWorkers(ctx context.Context, all bool, label string) (core.WorkerList, error) {
	query := url.Values{}
	if all {
		query.Set("all", "true")
	}
	if label != "" {
		query.Set("run", label)
	}
	return call[core.WorkerList](ctx, c, http.MethodGet, "/workers/closed?"+query.Encode(), nil)
}

func (c *Client) Snapshot(ctx context.Context) (core.Snapshot, error) {
	return call[core.Snapshot](ctx, c, http.MethodGet, "/snapshot", nil)
}

// SnapshotForRun includes closed workers of label in the TUI snapshot.
func (c *Client) SnapshotForRun(ctx context.Context, label string) (core.Snapshot, error) {
	if label == "" {
		return c.Snapshot(ctx)
	}
	query := url.Values{"run": {label}}
	return call[core.Snapshot](ctx, c, http.MethodGet, "/snapshot?"+query.Encode(), nil)
}

func (c *Client) Status(ctx context.Context, requestID string, includeToolGroups bool) (core.CoordinatorRequest, error) {
	path := c.deliveryPath("/status/"+url.PathEscape(requestID)) + requestDetailsQuery(includeToolGroups)
	result, err := c.requestResult(ctx, path, includeToolGroups)
	if err == nil && result.CredentialSources == nil {
		result.CredentialSources = core.UnreportedCredentialSources()
	}
	return result, err
}

// Wait waits on one request with result and question acknowledgments.
func (c *Client) Wait(ctx context.Context, requestID string, includeToolGroups bool) (core.CoordinatorRequest, error) {
	path := "/v2/wait/" + url.PathEscape(requestID) + waitEventsQuery(includeToolGroups)
	return c.requestResult(ctx, path, includeToolGroups)
}

func (c *Client) requestResult(ctx context.Context, path string, includeToolGroups bool) (core.CoordinatorRequest, error) {
	raw, err := call[json.RawMessage](ctx, c, http.MethodGet, path, nil)
	if err != nil {
		return core.CoordinatorRequest{}, err
	}

	return decodeRequestResult(raw, includeToolGroups, false)
}

func (c *Client) AckDelivery(ctx context.Context, ack core.DeliveryAck) (core.DeliveryAck, error) {
	body, err := json.Marshal(ack)
	if err != nil {
		return core.DeliveryAck{}, err
	}
	return call[core.DeliveryAck](ctx, c, http.MethodPost, "/v2/deliveries/ack", bytes.NewReader(body))
}

// WaitAnyResult is one delivery bundle.
type WaitAnyResult struct {
	BundleID string
	Repeat   bool
	Results  []core.CoordinatorRequest
}

// WaitAny waits for the conversation's next delivery bundle, after
// confirming the bundle or wait whose ID ack names. A positive debounce holds
// finished requests that close together for one return.
func (c *Client) WaitAny(ctx context.Context, includeToolGroups bool, ack string, debounce time.Duration) (WaitAnyResult, error) {
	if c.workerOwner.OwnerID == "" {
		return WaitAnyResult{}, core.ErrNoConversation
	}
	if err := c.EnsureSharedService(ctx); err != nil {
		return WaitAnyResult{}, err
	}

	query := url.Values{"progress_checks": {"true"}}
	if includeToolGroups {
		query.Set("include_tool_groups", "true")
	}
	if debounce > 0 {
		query.Set("debounce_seconds", strconv.Itoa(int(debounce/time.Second)))
	}
	confirmQuery(query, ack)
	raw, err := call[json.RawMessage](ctx, c, http.MethodPost, "/v2/deliveries/wait?"+query.Encode(), nil)
	if err != nil {
		return WaitAnyResult{}, err
	}

	var bundle struct {
		BundleID string            `json:"bundle_id"`
		Repeat   bool              `json:"repeat"`
		Results  []json.RawMessage `json:"results"`
	}
	if err := json.Unmarshal(raw, &bundle); err != nil || bundle.BundleID == "" {
		return WaitAnyResult{}, errOlderService
	}
	result := WaitAnyResult{BundleID: bundle.BundleID, Repeat: bundle.Repeat, Results: make([]core.CoordinatorRequest, 0, len(bundle.Results))}
	for _, response := range bundle.Results {
		request, err := decodeRequestResult(response, includeToolGroups, true)
		if err != nil {
			return WaitAnyResult{}, err
		}
		result.Results = append(result.Results, request)
	}

	return result, nil
}

// confirmQuery declares that this client confirms what a wait returns and
// passes the ack, if any.
func confirmQuery(query url.Values, ack string) {
	query.Set("confirm", "true")
	if ack != "" {
		query.Set("ack", ack)
	}
}

func decodeRequestResult(raw json.RawMessage, includeToolGroups, bundled bool) (core.CoordinatorRequest, error) {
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

	// A full request can be projected locally without another service call.
	var legacy core.RequestStatus
	if err := json.Unmarshal(raw, &legacy); err != nil {
		return core.CoordinatorRequest{}, err
	}

	if bundled {
		return legacy.CoordinatorBundleResult(includeToolGroups), nil
	}
	return legacy.CoordinatorResult(includeToolGroups), nil
}

func waitEventsQuery(includeToolGroups bool) string {
	query := "?confirm=true"
	if includeToolGroups {
		query += "&include_tool_groups=true"
	}
	return query
}

func requestDetailsQuery(includeToolGroups bool) string {
	if includeToolGroups {
		return "?include_tool_groups=true"
	}

	return ""
}

// transportError is a failed exchange with the service socket, as opposed to
// an HTTP error answer of a live service. The call never reached the service
// when unreachable is set.
type transportError struct {
	cause       error
	unreachable bool
	// notSent marks a refused dial that is no sign of a stopped service, such
	// as a state directory with unsafe permissions.
	notSent bool
}

// errNotSent marks a connection the client refused to open for a reason
// other than a missing service.
var errNotSent = errors.New("the orchestrator socket cannot be used")

func (e *transportError) Error() string {
	switch {
	case e.unreachable:
		return fmt.Sprintf("connect to orchestrator (start it with 'better-orchestrator serve'): %v", e.cause)
	case e.notSent:
		return fmt.Sprintf("connect to orchestrator: %v", e.cause)
	}

	return fmt.Sprintf("the orchestrator closed the connection during the call (the service may be stopping): %v", e.cause)
}

func (e *transportError) Unwrap() error { return e.cause }

// call sends one request. A restartable client that finds the service gone
// starts it and sends the request once more, but only when that cannot run
// it twice: the service never received it (unreachable), or it only reads
// (GET). A call a service may have executed before it vanished is not
// repeated, and a wait cut off by the loss tells the agent to wait again.
func call[Response any](ctx context.Context, c *Client, method, path string, body io.Reader) (Response, error) {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = io.ReadAll(body); err != nil {
			var none Response
			return none, err
		}
	}
	send := func() (Response, error) {
		var reader io.Reader
		if payload != nil {
			reader = bytes.NewReader(payload)
		}
		return callOnce[Response](ctx, c, method, path, reader)
	}

	result, err := send()
	var lost *transportError
	if err == nil || ctx.Err() != nil || !errors.As(err, &lost) {
		return result, err
	}
	if !lost.unreachable && !lost.notSent && confirmingWaitAny(path) {
		// The service records a bundle before it returns it and remembers a
		// confirmed ID, so the next wait with the same ack is safe, whether
		// or not this client starts the service again.
		return result, errors.New("service restarted; waiting again is safe: run wait --any again with the same --ack, " +
			"and a bundle the service had issued comes back with the same ID, marked repeat")
	}
	if !lost.unreachable && !lost.notSent {
		switch {
		case path == "/v2/deliveries/ack":
			return result, errors.New("confirmation response lost; retry the same ack ID")
		case strings.HasPrefix(path, "/v2/requests/") && strings.HasSuffix(path, "/restart"):
			return result, errors.New("restart response lost; wait on the old request ID and check restarted_as after the handover")
		}
	}
	if !c.restartable {
		return result, err
	}

	switch {
	case lost.notSent:
		return result, err
	case !lost.unreachable && (strings.HasPrefix(path, "/v2/wait/") || strings.HasPrefix(path, "/v2/waits?")):
		// The service stopped under a running wait. Starting it now would not
		// give this wait its result, so the agent waits again.
		return result, errors.New("service restarted; call wait_for_reply again")
	case !lost.unreachable && path == runWaitPath:
		return result, errors.New("service restarted; call wait_for_run again")
	case !lost.unreachable && method != http.MethodGet:
		// The service may have run the call before it stopped. Bring it back
		// for the check the message asks for, but do not send the call again.
		_ = c.EnsureSharedService(ctx)
		return result, errors.New("the service stopped during this call and may or may not have run it; check list_workers before sending it again")
	}

	if startErr := c.EnsureSharedService(ctx); startErr != nil {
		return result, startErr
	}

	return send()
}

// confirmingWaitAny reports whether path is a wait --any of a client that
// confirms its bundles.
func confirmingWaitAny(path string) bool {
	route, query, found := strings.Cut(path, "?")
	if route != "/v2/deliveries/wait" || !found {
		return false
	}
	values, err := url.ParseQuery(query)
	return err == nil && values.Get("confirm") == "true"
}

type httpResponseError struct {
	status  int
	message string
}

// IsSendNowRefusal reports whether the service explicitly refused a
// submission or the client could not open the socket to deliver it.
func IsSendNowRefusal(err error) bool {
	if errors.Is(err, errOlderService) || errors.Is(err, errUnreachable) || errors.Is(err, errNotSent) {
		return true
	}
	var response httpResponseError
	return errors.As(err, &response) && response.message != "" &&
		(response.status == http.StatusBadRequest || response.status == http.StatusNotFound) &&
		!strings.HasPrefix(response.message, core.ErrSendNowUnknown.Error())
}

func (e httpResponseError) Error() string {
	if e.message != "" {
		return e.message
	}
	return fmt.Sprintf("orchestrator returned HTTP %d", e.status)
}

// updateSharedServiceHint is the one hint every client method answers with
// when the shared service predates a route or a field this build sends.
const updateSharedServiceHint = "the shared service runs an older build; update the service: better-orchestrator update"

// errOlderService is the hint as one error, so that a method with its own
// fallback (ServiceIdentity) recognizes the answer.
var errOlderService = errors.New(updateSharedServiceHint)

// olderServiceAnswer applies the shared rule to an error response.
// A bare 404 or 405, an error answer whose body
// carries no message, means the shared service predates the route, and
// becomes the hint to update it. Any other answer stays: a real "not found"
// of a current route, such as an unknown worker or request, carries a
// message and keeps it.
func olderServiceAnswer(err error) error {
	var response httpResponseError
	if errors.As(err, &response) && response.message == "" &&
		(response.status == http.StatusNotFound || response.status == http.StatusMethodNotAllowed) {
		return errOlderService
	}
	return err
}

func readResponseError(response *http.Response) error {
	var problem struct {
		Error string `json:"error"`
	}
	message := ""
	if err := json.NewDecoder(response.Body).Decode(&problem); err == nil {
		message = problem.Error
	}
	if response.StatusCode == http.StatusBadRequest && newerFieldRefused(message) {
		return errOlderService
	}
	return olderServiceAnswer(httpResponseError{status: response.StatusCode, message: message})
}

func callOnce[Response any](ctx context.Context, c *Client, method, path string, body io.Reader) (Response, error) {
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
		if c.workerOwner.OwnerSource != "" {
			request.Header.Set(workerOwnerSourceHeader, c.workerOwner.OwnerSource)
		}
		if c.workerOwner.OwnerLabel != "" {
			request.Header.Set(workerOwnerLabelHeader, c.workerOwner.OwnerLabel)
		}
	}

	response, err := c.http.Do(request)
	if err != nil {
		if c.actor == coordinator && errors.Is(err, errUnreachable) && errors.Is(err, os.ErrPermission) {
			return result, fmt.Errorf("Better Orchestrator is not reachable from here. A worker's final reply goes back to the coordinating agent. %w", err)
		}
		if ctx.Err() != nil {
			return result, fmt.Errorf("connect to orchestrator (start it with 'better-orchestrator serve'): %w", err)
		}
		unreachable := errors.Is(err, errUnreachable)
		return result, &transportError{cause: err, unreachable: unreachable, notSent: !unreachable && errors.Is(err, errNotSent)}
	}
	defer response.Body.Close()

	if response.StatusCode >= 400 {
		return result, readResponseError(response)
	}
	if response.StatusCode == http.StatusNoContent {
		return result, nil
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		// The service may already have applied the operation when the
		// connection ends during its successful response. Use the same
		// recovery guidance as for losing the response before its headers.
		if strings.HasPrefix(path, "/v2/") && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)) {
			return result, &transportError{cause: err}
		}
		return result, err
	}
	return result, nil
}

// newerValueRefusals are the refusals of an older service that knows a field
// but not a value this build sends: a service with delivery interrupt but
// without now.
var newerValueRefusals = []string{`unknown delivery "now"`}

// newerFieldRefused reports a refusal of a field or value this build knows
// and an older service does not.
func newerFieldRefused(message string) bool {
	for _, refusal := range strings.Split(message, `json: unknown field "`)[1:] {
		field, _, found := strings.Cut(refusal, `"`)
		if found && (field == "delivery" || field == "if_target" || core.StartOptionNeedsServiceUpdate(field)) {
			return true
		}
	}
	for _, refusal := range newerValueRefusals {
		if strings.Contains(message, refusal) {
			return true
		}
	}
	return false
}
