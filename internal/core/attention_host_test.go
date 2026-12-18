package core

import "testing"

func TestDesktopNoticeNamesTheHostAppOfTheNewestTUI(t *testing.T) {
	t.Parallel()
	service, ask, notified := startAskingWorker(t)
	older, stopOlder := service.WatchAttention(AttentionWatchOptions{HostApp: "com.apple.Terminal"})
	defer stopOlder()
	newer, stopNewer := service.WatchAttention(AttentionWatchOptions{HostApp: "com.anthropic.claudefordesktop"})
	defer stopNewer()

	close(ask)
	receiveNotice(t, "older", older)
	receiveNotice(t, "newer", newer)
	if event := receiveDesktopEvent(t, notified); !event.TUIOpen || event.HostApp != "com.anthropic.claudefordesktop" {
		t.Fatalf("desktop notice = %+v, want the newest TUI's host app", event)
	}
}

func TestDesktopNoticeSkipsNewerTUIsWithoutAHostApp(t *testing.T) {
	t.Parallel()
	service, ask, notified := startAskingWorker(t)
	older, stopOlder := service.WatchAttention(AttentionWatchOptions{HostApp: "com.apple.Terminal"})
	defer stopOlder()
	newer, stopNewer := service.WatchAttention(AttentionWatchOptions{})
	defer stopNewer()

	close(ask)
	receiveNotice(t, "older", older)
	receiveNotice(t, "newer", newer)
	if event := receiveDesktopEvent(t, notified); !event.TUIOpen || event.HostApp != "com.apple.Terminal" {
		t.Fatalf("desktop notice = %+v, want the newest known host app", event)
	}
}

func TestDesktopNoticeOfATUIWithAnUnknownHostHasNoHostApp(t *testing.T) {
	t.Parallel()
	service, ask, notified := startAskingWorker(t)
	events, stopWatching := service.WatchAttention(AttentionWatchOptions{ClaimNotifications: false})
	defer stopWatching()

	close(ask)
	receiveNotice(t, "only", events)
	if event := receiveDesktopEvent(t, notified); !event.TUIOpen || event.HostApp != "" {
		t.Fatalf("desktop notice = %+v, want an open TUI without a host app", event)
	}
}

func TestDesktopNoticeKnowsWhenNoTUIIsOpen(t *testing.T) {
	t.Parallel()
	_, ask, notified := startAskingWorker(t)

	close(ask)
	if event := receiveDesktopEvent(t, notified); event.TUIOpen || event.HostApp != "" {
		t.Fatalf("desktop notice = %+v, want no TUI and no host app", event)
	}
}

func TestTUIsNeverHearTheHostApp(t *testing.T) {
	t.Parallel()
	service, ask, _ := startAskingWorker(t)
	events, stopWatching := service.WatchAttention(AttentionWatchOptions{HostApp: "com.apple.Terminal"})
	defer stopWatching()

	close(ask)
	if notice := receiveNotice(t, "only", events); notice.TUIOpen || notice.HostApp != "" {
		t.Fatalf("a TUI heard %+v, want the routing facts to stay in the service", notice)
	}
}
