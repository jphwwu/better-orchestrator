package core

import (
	"sync"
	"testing"
	"time"
)

// startAskingWorker starts a worker that asks the user twice once ask is
// closed, and collects what the service hands its attention notifier.
func startAskingWorker(t *testing.T) (service *Service, ask chan struct{}, notified chan WorkerAttention) {
	t.Helper()
	backend := &attentionTestBackend{ask: make(chan struct{}), asked: make(chan struct{}), answered: make(chan struct{}, 2)}
	service = newAttentionTestService(t, backend)
	notified = make(chan WorkerAttention, 4)
	service.SetWorkerAttentionNotifier(func(event WorkerAttention) { notified <- event })

	if _, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Name: "Publisher", Task: "Publish the changes."}); err != nil {
		t.Fatal(err)
	}

	return service, backend.ask, notified
}

// shortClaimWindow closes the claim window after a few milliseconds.
func shortClaimWindow(t *testing.T) {
	t.Helper()
	previous := attentionClaimWindow
	attentionClaimWindow = 50 * time.Millisecond
	t.Cleanup(func() { attentionClaimWindow = previous })
}

func receiveNotice(t *testing.T, name string, events <-chan WorkerAttention) WorkerAttention {
	t.Helper()
	select {
	case notice := <-events:
		return notice
	case <-time.After(10 * time.Second):
		t.Fatalf("the %s TUI never heard of the waiting worker", name)
		return WorkerAttention{}
	}
}

func receiveDesktopEvent(t *testing.T, notified <-chan WorkerAttention) WorkerAttention {
	t.Helper()
	select {
	case event := <-notified:
		return event
	// The notifier hears an unclaimed event after the claim window (2 s). The
	// window is the behavior; the wait is only an upper bound for a slow machine.
	case <-time.After(30 * time.Second):
		t.Fatal("the service stopped telling its notifier about the waiting worker")
		return WorkerAttention{}
	}
}

// expectNoDesktopEvent fails when the notifier hears of an event a second time.
func expectNoDesktopEvent(t *testing.T, notified <-chan WorkerAttention) {
	t.Helper()
	select {
	case event := <-notified:
		t.Fatalf("the notifier heard of an event twice: %+v", event)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestDesktopNotifiesOnceWhenTheTUINeverClaims(t *testing.T) {
	shortClaimWindow(t)
	service, ask, notified := startAskingWorker(t)
	// The TUI hears each notice but exits before it claims it.
	events, stopWatching := service.WatchAttention(AttentionWatchOptions{ClaimNotifications: true})
	defer stopWatching()

	close(ask)
	for range 2 {
		if notice := receiveNotice(t, "claiming", events); !notice.Notify || notice.ID == "" {
			t.Fatalf("the only claiming TUI was not asked to notify: %+v", notice)
		}
		if event := receiveDesktopEvent(t, notified); event.ShownByTUI {
			t.Fatalf("an unclaimed notice was marked as shown by the TUI: %+v", event)
		}
	}
	expectNoDesktopEvent(t, notified)
}

func TestClaimInTimeLeavesTheNotificationToTheTUI(t *testing.T) {
	t.Parallel()
	service, ask, notified := startAskingWorker(t)
	events, stopWatching := service.WatchAttention(AttentionWatchOptions{ClaimNotifications: true})
	defer stopWatching()

	close(ask)
	for range 2 {
		notice := receiveNotice(t, "claiming", events)
		if !service.ClaimAttention(notice.ID) {
			t.Fatalf("the service refused a claim inside the window: %+v", notice)
		}
		// The notifier still hears the event, for its sound, but marked shown.
		if event := receiveDesktopEvent(t, notified); !event.ShownByTUI || event.ID != notice.ID {
			t.Fatalf("the desktop would show a second notice for %+v", event)
		}
	}
	expectNoDesktopEvent(t, notified)
}

func TestClaimAfterTheWindowIsRefused(t *testing.T) {
	shortClaimWindow(t)
	service, ask, notified := startAskingWorker(t)
	events, stopWatching := service.WatchAttention(AttentionWatchOptions{ClaimNotifications: true})
	defer stopWatching()

	close(ask)
	for range 2 {
		notice := receiveNotice(t, "late", events)
		if event := receiveDesktopEvent(t, notified); event.ShownByTUI {
			t.Fatalf("an unclaimed notice was marked as shown by the TUI: %+v", event)
		}
		if service.ClaimAttention(notice.ID) {
			t.Fatalf("the service granted a claim after its own notification: %+v", notice)
		}
	}
	expectNoDesktopEvent(t, notified)
}

func TestOnlyOneClaimPerEventSucceeds(t *testing.T) {
	t.Parallel()
	service, ask, notified := startAskingWorker(t)
	events, stopWatching := service.WatchAttention(AttentionWatchOptions{ClaimNotifications: true})
	defer stopWatching()

	close(ask)
	notice := receiveNotice(t, "claiming", events)
	var granted sync.WaitGroup
	results := make(chan bool, 8)
	for range 8 {
		granted.Go(func() { results <- service.ClaimAttention(notice.ID) })
	}
	granted.Wait()
	close(results)

	yes := 0
	for result := range results {
		if result {
			yes++
		}
	}
	if yes != 1 {
		t.Fatalf("%d claims of one event were granted, want 1", yes)
	}
	if event := receiveDesktopEvent(t, notified); !event.ShownByTUI {
		t.Fatalf("the desktop would show a claimed notice: %+v", event)
	}
}

func TestUnknownClaimIsRefused(t *testing.T) {
	t.Parallel()
	service, _, _ := startAskingWorker(t)
	if service.ClaimAttention("attention_unknown") || service.ClaimAttention("") {
		t.Fatal("the service granted a claim for an event it never announced")
	}
}

func TestOnlyTheNewestClaimingTUINotifies(t *testing.T) {
	t.Parallel()
	service, ask, notified := startAskingWorker(t)
	older, stopOlder := service.WatchAttention(AttentionWatchOptions{ClaimNotifications: true})
	defer stopOlder()
	newer, stopNewer := service.WatchAttention(AttentionWatchOptions{ClaimNotifications: true})
	defer stopNewer()
	// A TUI in a terminal without clickable notifications still hears the
	// event to move its selection, but leaves the notice to the desktop.
	silent, stopSilent := service.WatchAttention(AttentionWatchOptions{ClaimNotifications: false})
	defer stopSilent()

	close(ask)
	for range 2 {
		olderNotice := receiveNotice(t, "older", older)
		newerNotice := receiveNotice(t, "newer", newer)
		silentNotice := receiveNotice(t, "silent", silent)
		if olderNotice.Notify || !newerNotice.Notify || silentNotice.Notify {
			t.Fatalf("want only the newest claiming TUI to notify: older %+v, newer %+v, silent %+v", olderNotice, newerNotice, silentNotice)
		}
		if !service.ClaimAttention(newerNotice.ID) {
			t.Fatalf("the newest claiming TUI could not claim its notice: %+v", newerNotice)
		}

		if event := receiveDesktopEvent(t, notified); !event.ShownByTUI {
			t.Fatalf("the desktop would show a second notice for %+v", event)
		}
	}
}

func TestDesktopNotifiesWhenOnlyNonClaimingTUIsWatch(t *testing.T) {
	t.Parallel()
	service, ask, notified := startAskingWorker(t)
	events, stopWatching := service.WatchAttention(AttentionWatchOptions{ClaimNotifications: false})
	defer stopWatching()

	close(ask)
	for range 2 {
		notice := receiveNotice(t, "non-claiming", events)
		if notice.Notify {
			t.Fatalf("a non-claiming TUI was asked to notify: %+v", notice)
		}
		if event := receiveDesktopEvent(t, notified); event.ShownByTUI {
			t.Fatalf("a non-claiming TUI suppressed the desktop notice: %+v", event)
		}
		if service.ClaimAttention(notice.ID) {
			t.Fatalf("a notice nobody was asked to show could be claimed: %+v", notice)
		}
	}
}
