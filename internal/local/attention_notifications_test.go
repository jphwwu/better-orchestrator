package local

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestWorkerAttentionNotificationsUseLivePreferencesAndSafeLabels(t *testing.T) {
	root := t.TempDir()
	t.Setenv(stateDirectoryEnv, root)
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, tuiSettingsFile), []byte(`{"context_warning_threshold":80}`), 0600); err != nil {
		t.Fatal(err)
	}

	var notices []string
	notify := workerAttentionNotifier(t.Context(), "shared", func(_ context.Context, notification Notification) error {
		notices = append(notices, notification.Title+" / "+notification.Body)
		return nil
	})
	notice := core.WorkerAttention{Kind: core.AttentionApproval, WorkerID: "worker_one", WorkerName: "Rock \" \\ Roll\x00", OwnerLabel: "Release\nplanning"}
	notify(notice)

	settings, err := ReadTUISettings()
	if err != nil {
		t.Fatal(err)
	}
	disabled := settings
	disabled.DesktopNotificationsDisabled = true
	if _, err := UpdateTUISettings(settings, disabled); err != nil {
		t.Fatal(err)
	}
	notify(notice)

	reloaded, err := ReadTUISettings()
	if err != nil || !reloaded.DesktopNotificationsDisabled {
		t.Fatalf("reloaded settings = %+v, %v; want notifications disabled", reloaded, err)
	}
	if _, err := UpdateTUISettings(reloaded, settings); err != nil {
		t.Fatal(err)
	}
	notify(core.WorkerAttention{Kind: core.AttentionQuestion, WorkerName: "Publisher"})
	// A connected TUI raises this one through its terminal.
	notify(core.WorkerAttention{Kind: core.AttentionApproval, WorkerName: "Reviewer", ShownByTUI: true})

	want := []string{
		"Better Orchestrator / Rock \" \\ Roll in Release planning needs approval.",
		"Better Orchestrator / Publisher in shared has a question.",
	}
	if !slices.Equal(notices, want) {
		t.Fatalf("notifications = %q, want %q", notices, want)
	}
}

func TestWorkerAttentionNotificationCarriesTitleTextAndClickTarget(t *testing.T) {
	t.Setenv(stateDirectoryEnv, filepath.Join(t.TempDir(), "no-settings"))
	var shown []Notification
	notify := workerAttentionNotifier(t.Context(), "shared", func(_ context.Context, notification Notification) error {
		shown = append(shown, notification)
		return nil
	})

	notify(core.WorkerAttention{Kind: core.AttentionApproval, WorkerName: "Rock", TUIOpen: true, HostApp: "com.anthropic.claudefordesktop"})
	notify(core.WorkerAttention{Kind: core.AttentionQuestion, WorkerName: "Publisher"})

	want := []Notification{
		{Title: "Better Orchestrator", Body: "Rock in shared needs approval.", HostApp: "com.anthropic.claudefordesktop", TUIOpen: true},
		{Title: "Better Orchestrator", Body: "Publisher in shared has a question."},
	}
	// The age of an event decides whether a late fallback is dropped.
	for i := range shown {
		if time.Since(shown[i].Created) > time.Minute || shown[i].Created.IsZero() {
			t.Fatalf("notification %d was created at %v, want just now", i, shown[i].Created)
		}
		shown[i].Created = time.Time{}
	}
	if !slices.Equal(shown, want) {
		t.Fatalf("notifications = %+v, want %+v", shown, want)
	}
}

func TestNotificationDisplayFailureIsLoggedOnce(t *testing.T) {
	t.Setenv(stateDirectoryEnv, filepath.Join(t.TempDir(), "no-settings"))
	var output bytes.Buffer
	writer := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(writer) })

	attempts := 0
	notify := workerAttentionNotifier(t.Context(), "shared", func(context.Context, Notification) error {
		attempts++
		return errors.New("no GUI session")
	})
	for range 2 {
		notify(core.WorkerAttention{Kind: core.AttentionQuestion, WorkerName: "Publisher"})
	}

	if attempts != 2 || strings.Count(output.String(), "no GUI session") != 1 {
		t.Fatalf("got %d attempts and log %q; want independent attempts and one warning", attempts, output.String())
	}
}

func TestConversationPresenceLastsForTheUserSocketRequest(t *testing.T) {
	state := t.TempDir()
	record := `{"worker":{"id":"worker_old","role":"read-only"},"request":{"worker_id":"worker_old","request_id":"request_old","status":"completed"}}`
	if err := os.WriteFile(filepath.Join(state, "request_old.json"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	service, err := core.NewService(t.Context(), state, "", "")
	if err != nil {
		t.Fatal(err)
	}
	const path = "/workers/worker_old/conversation-view"
	coordinatorResponse := httptest.NewRecorder()
	serverFor(service, coordinator).Handler.ServeHTTP(coordinatorResponse, httptest.NewRequest(http.MethodPost, path, nil))
	if coordinatorResponse.Code != http.StatusNotFound {
		t.Fatalf("coordinator socket accepted conversation presence: %d", coordinatorResponse.Code)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, path, nil)
	response := &presenceResponse{ResponseRecorder: httptest.NewRecorder(), ready: make(chan struct{})}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		serverFor(service, user).Handler.ServeHTTP(response, request)
	}()

	select {
	case <-response.ready:
	case <-finished:
		t.Fatalf("presence request ended before registering: %d %s", response.Code, response.Body)
	case <-time.After(time.Second):
		t.Fatal("presence request never registered")
	}

	select {
	case <-finished:
		t.Fatal("presence request ended while the conversation was visible")
	default:
	}

	cancel()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("presence request did not end after disconnect")
	}
}

type presenceResponse struct {
	*httptest.ResponseRecorder
	ready chan struct{}
}

func (r *presenceResponse) Flush() {
	r.ResponseRecorder.Flush()
	close(r.ready)
}

func TestTUIHearsAttentionWhileItsNotificationsAreOn(t *testing.T) {
	root := t.TempDir()
	t.Setenv(stateDirectoryEnv, root)
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}

	events := make(chan core.WorkerAttention, 3)
	claims := make(chan bool, 1)
	readyForEvent := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims <- claimsAttentionNotifications(r)
		ctx := attentionStreamTestContext{Context: r.Context(), readyForEvent: readyForEvent}
		streamAttention(w, r.WithContext(ctx), events)
	}))
	defer server.Close()
	defer server.CloseClientConnections()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
	}}
	client := &Client{actor: user, http: &http.Client{Transport: transport}}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	heard := make(chan core.WorkerAttention, 3)
	watching := make(chan error, 1)
	go func() {
		watching <- client.WatchAttention(ctx, core.AttentionWatchOptions{ClaimNotifications: true}, func(event core.WorkerAttention) {
			select {
			case heard <- event:
			case <-ctx.Done():
			}
		})
	}()
	select {
	case claimed := <-claims:
		if !claimed {
			t.Fatal("a TUI that shows notifications did not claim them")
		}
	case <-time.After(time.Second):
		t.Fatal("the TUI did not open an attention stream")
	}

	waitForStreamReady := func(phase string) {
		t.Helper()
		select {
		case <-readyForEvent:
		case <-time.After(time.Second):
			t.Fatalf("attention stream was not ready %s", phase)
		}
	}

	settings, err := ReadTUISettings()
	if err != nil {
		t.Fatal(err)
	}
	want := core.WorkerAttention{ID: "attention_one", Kind: core.AttentionApproval, WorkerID: "worker_one", WorkerName: "Publisher", OwnerLabel: "Release", Notify: true}
	waitForStreamReady("before the first event")
	events <- want
	if got := receiveAttention(t, heard); got != want {
		t.Fatalf("TUI heard %+v, want %+v", got, want)
	}

	silenced := settings
	silenced.DesktopNotificationsDisabled = true
	if _, err := UpdateTUISettings(settings, silenced); err != nil {
		t.Fatal(err)
	}
	waitForStreamReady("before the muted event")
	events <- core.WorkerAttention{Kind: core.AttentionQuestion, WorkerID: "worker_silenced"}
	waitForStreamReady("after the muted event")
	if _, err := UpdateTUISettings(silenced, settings); err != nil {
		t.Fatal(err)
	}
	events <- core.WorkerAttention{Kind: core.AttentionQuestion, WorkerID: "worker_two"}
	if got := receiveAttention(t, heard); got.WorkerID != "worker_two" {
		t.Fatalf("with notifications off the TUI still heard %+v", got)
	}

	cancel()
	select {
	case <-watching:
	case <-time.After(time.Second):
		t.Fatal("watching attention did not stop with its context")
	}
}

type attentionStreamTestContext struct {
	context.Context
	readyForEvent chan<- struct{}
}

func (c attentionStreamTestContext) Done() <-chan struct{} {
	done := c.Context.Done()
	// The stream checks Done before receiving each event, after handling the previous one.
	select {
	case c.readyForEvent <- struct{}{}:
	case <-done:
	}
	return done
}

func receiveAttention(t *testing.T, heard <-chan core.WorkerAttention) core.WorkerAttention {
	t.Helper()
	select {
	case event := <-heard:
		return event
	case <-time.After(3 * time.Second):
		t.Fatal("the TUI heard nothing")
		return core.WorkerAttention{}
	}
}

func TestOnlyTheTUIWatchesAttention(t *testing.T) {
	service, err := core.NewService(t.Context(), t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	serverFor(service, coordinator).Handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/attention", nil))
	if response.Code == http.StatusOK {
		t.Fatal("the coordinator socket accepted an attention watch")
	}
}

func TestTUIClaimsAttentionOverItsSocketOnly(t *testing.T) {
	service, err := core.NewService(t.Context(), t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	const path = "/attention/attention_unknown/claim"
	coordinatorResponse := httptest.NewRecorder()
	serverFor(service, coordinator).Handler.ServeHTTP(coordinatorResponse, httptest.NewRequest(http.MethodPost, path, nil))
	if coordinatorResponse.Code < 400 {
		t.Fatalf("the coordinator socket accepted an attention claim: %d", coordinatorResponse.Code)
	}

	server := httptest.NewServer(serverFor(service, user).Handler)
	defer server.Close()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
	}}
	client := &Client{actor: user, http: &http.Client{Transport: transport}}

	granted, err := client.ClaimAttention(t.Context(), "attention_unknown")
	if err != nil || granted {
		t.Fatalf("claim of an event the service never announced = %v, %v; want refused", granted, err)
	}
}

func TestTUIInAnUnsupportedTerminalDoesNotClaimNotifications(t *testing.T) {
	claims := make(chan bool, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims <- claimsAttentionNotifications(r)
	}))
	defer server.Close()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
	}}
	client := &Client{actor: user, http: &http.Client{Transport: transport}}

	_ = client.WatchAttention(t.Context(), core.AttentionWatchOptions{ClaimNotifications: false}, func(core.WorkerAttention) {})
	if <-claims {
		t.Fatal("a TUI whose terminal shows no notifications claimed them")
	}
}

func TestMacNotificationKeepsLabelsOutOfTheScript(t *testing.T) {
	title, body := "Better Orchestrator", "Rock \"\\\nRoll"
	args := macNotificationCommand(t.Context(), title, body).Args
	if len(args) < 3 || !slices.Equal(args[len(args)-3:], []string{"--", title, body}) {
		t.Fatalf("notification arguments = %q, want labels after --", args)
	}
	if strings.Contains(strings.Join(args[:len(args)-3], "\n"), body) {
		t.Fatalf("notification body appears in the script: %q", args)
	}
}
