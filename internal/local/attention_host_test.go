package local

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestTUIRecordsItsHostAppWithTheAttentionWatch(t *testing.T) {
	hosts := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hosts <- requestHostApp(r)
	}))
	defer server.Close()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
	}}
	client := &Client{actor: user, http: &http.Client{Transport: transport}}

	_ = client.WatchAttention(t.Context(), core.AttentionWatchOptions{ClaimNotifications: true, HostApp: "com.anthropic.claudefordesktop"}, func(core.WorkerAttention) {})
	_ = client.WatchAttention(t.Context(), core.AttentionWatchOptions{ClaimNotifications: true}, func(core.WorkerAttention) {})

	if host := <-hosts; host != "com.anthropic.claudefordesktop" {
		t.Fatalf("service heard host %q, want the Claude desktop app", host)
	}
	if host := <-hosts; host != "" {
		t.Fatalf("a TUI without a host app sent %q", host)
	}
}

func TestOnlyABundleIDPassesAsHostApp(t *testing.T) {
	for host, want := range map[string]string{
		"com.apple.Terminal":     "com.apple.Terminal",
		"com.googlecode.iterm2":  "com.googlecode.iterm2",
		"":                       "",
		"--title":                "",
		"com.example app":        "",
		"com.example/../../x":    "",
		"com.example\nmalicious": "",
	} {
		request := httptest.NewRequest(http.MethodGet, "/attention", nil)
		request.URL.RawQuery = "host=" + url.QueryEscape(host)
		if got := requestHostApp(request); got != want {
			t.Errorf("requestHostApp(%q) = %q, want %q", host, got, want)
		}
	}
}
