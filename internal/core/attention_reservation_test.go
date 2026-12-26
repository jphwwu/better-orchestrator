package core

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestAttentionReservationFallsBackWithoutDisplayReport(t *testing.T) {
	for _, name := range []string{"read late", "disconnect before claim", "lose claim response", "lose display report"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				notified := make(chan WorkerAttention, 2)
				service := &Service{notifyAttention: func(event WorkerAttention) { notified <- event }}
				events, stop := service.WatchAttention(AttentionWatchOptions{ClaimNotifications: true, DisplayAck: true})
				defer stop()
				announceTestAttention(service, func() bool { return true })
				if name == "read late" {
					time.Sleep(attentionClaimWindow)
				}
				notice := <-events
				var reservation AttentionReservation
				if name == "lose claim response" || name == "lose display report" {
					reservation = service.ReserveAttention(notice.ID, notice.Offer)
					if reservation.Receipt == "" {
						t.Fatal("the service did not reserve the offer")
					}
					synctest.Wait()
					requireNoAttentionDisplay(t, notified)
				}
				if name != "lose display report" {
					stop()
				}
				if event := <-notified; event.ID != notice.ID || event.ShownByTUI {
					t.Fatalf("fallback = %+v, want the original event for the desktop", event)
				}
				if late := service.ReserveAttention(notice.ID, notice.Offer); late.Receipt != "" {
					t.Fatal("an offer remained reservable after fallback")
				}
				service.ReportAttentionDisplayed(notice.ID, reservation.Receipt)
				synctest.Wait()
				requireNoAttentionDisplay(t, notified)
			})
		})
	}
}

func TestAttentionDisplayReportsBelongToTheirReservations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		notified := make(chan WorkerAttention, 2)
		service := &Service{notifyAttention: func(event WorkerAttention) { notified <- event }}
		legacy, stopLegacy := service.WatchAttention(AttentionWatchOptions{ClaimNotifications: true})
		defer stopLegacy()
		modern, stopModern := service.WatchAttention(AttentionWatchOptions{ClaimNotifications: true, DisplayAck: true})
		defer stopModern()

		announceTestAttention(service, func() bool { return true })
		offer, observer := <-modern, <-legacy
		if !offer.Notify || offer.Offer == "" || observer.Notify || observer.Offer != "" || observer.ID != offer.ID {
			t.Fatalf("modern event = %+v, legacy event = %+v", offer, observer)
		}
		if service.ClaimAttention(observer.ID) || service.ReserveAttention(observer.ID, observer.Offer).Receipt != "" {
			t.Fatal("the legacy peer could take the modern peer's reservation")
		}
		service.ReportAttentionDisplayed(offer.ID, offer.Offer)
		reservation := service.ReserveAttention(offer.ID, offer.Offer)
		if reservation.Receipt == "" || service.ReserveAttention(offer.ID, offer.Offer).Receipt != "" {
			t.Fatal("the offer must grant exactly one reservation")
		}
		service.ReportAttentionDisplayed(offer.ID, "")
		service.ReportAttentionDisplayed(offer.ID, offer.Offer)
		synctest.Wait()
		requireNoAttentionDisplay(t, notified)

		service.ReportAttentionDisplayed(offer.ID, reservation.Receipt)
		service.ReportAttentionDisplayed(offer.ID, reservation.Receipt)
		if event := <-notified; event.ID != offer.ID || !event.ShownByTUI {
			t.Fatalf("display report produced %+v", event)
		}

		stopModern()
		announceTestAttention(service, func() bool { return true })
		legacyOffer := <-legacy
		if !legacyOffer.Notify || legacyOffer.Offer != "" {
			t.Fatalf("legacy-only handoff changed: %+v", legacyOffer)
		}
		service.ReportAttentionDisplayed(legacyOffer.ID, reservation.Receipt)
		if !service.ClaimAttention(legacyOffer.ID) {
			t.Fatal("the legacy client could not use its claim protocol")
		}
		if event := <-notified; event.ID != legacyOffer.ID || !event.ShownByTUI {
			t.Fatalf("legacy claim produced %+v", event)
		}
		time.Sleep(attentionClaimWindow)
		synctest.Wait()
		requireNoAttentionDisplay(t, notified)
	})
}

func TestClosedAttentionSkipsFallbackAndLateDisplayReport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		notified := make(chan WorkerAttention, 2)
		service := &Service{notifyAttention: func(event WorkerAttention) { notified <- event }}
		watch, stop := service.WatchAttention(AttentionWatchOptions{ClaimNotifications: true, DisplayAck: true})
		defer stop()

		pending := true
		announceTestAttention(service, func() bool { return pending })
		notice := <-watch
		reservation := service.ReserveAttention(notice.ID, notice.Offer)
		if reservation.Receipt == "" {
			t.Fatal("the service did not reserve the offer")
		}

		service.mu.Lock()
		pending = false
		service.mu.Unlock()
		service.ReportAttentionDisplayed(notice.ID, reservation.Receipt)
		time.Sleep(attentionClaimWindow)
		synctest.Wait()
		requireNoAttentionDisplay(t, notified)
	})
}

func TestExpiredAttentionReportCannotCompleteAnotherTUIsHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		notified := make(chan WorkerAttention, 2)
		service := &Service{notifyAttention: func(event WorkerAttention) { notified <- event }}
		options := AttentionWatchOptions{ClaimNotifications: true, DisplayAck: true}
		first, stopFirst := service.WatchAttention(options)
		defer stopFirst()
		announceTestAttention(service, func() bool { return true })
		firstOffer := <-first
		expired := service.ReserveAttention(firstOffer.ID, firstOffer.Offer)
		if expired.Receipt == "" {
			t.Fatal("the first TUI could not reserve its offer")
		}
		if event := <-notified; event.ID != firstOffer.ID || event.ShownByTUI {
			t.Fatalf("fallback after the first TUI stopped responding: %+v", event)
		}

		second, stopSecond := service.WatchAttention(options)
		defer stopSecond()
		announceTestAttention(service, func() bool { return true })
		secondOffer, observer := <-second, <-first
		if observer.Notify || observer.Offer != "" {
			t.Fatal("the first TUI received the second TUI's offer")
		}
		valid := service.ReserveAttention(secondOffer.ID, secondOffer.Offer)
		if valid.Receipt == "" {
			t.Fatal("the second TUI could not reserve its offer")
		}
		service.ReportAttentionDisplayed(firstOffer.ID, expired.Receipt)
		service.ReportAttentionDisplayed(secondOffer.ID, expired.Receipt)
		synctest.Wait()
		requireNoAttentionDisplay(t, notified)
		service.ReportAttentionDisplayed(secondOffer.ID, valid.Receipt)
		if event := <-notified; event.ID != secondOffer.ID || !event.ShownByTUI {
			t.Fatalf("report from the second TUI produced %+v", event)
		}
	})
}

func TestAttentionReservationDoesNotSurviveServiceRecovery(t *testing.T) {
	backend := &attentionTestBackend{ask: make(chan struct{}), asked: make(chan struct{}), answered: make(chan struct{}, 2)}
	service := newAttentionTestService(t, backend)
	watch, stop := service.WatchAttention(AttentionWatchOptions{ClaimNotifications: true, DisplayAck: true})
	defer stop()
	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Task: "Publish the changes."})
	if err != nil {
		t.Fatal(err)
	}

	close(backend.ask)
	reservations := make(map[string]AttentionReservation)
	for range 2 {
		event := receiveNotice(t, "modern", watch)
		reservation := service.ReserveAttention(event.ID, event.Offer)
		if reservation.Receipt == "" {
			t.Fatal("the service did not reserve the offer")
		}
		reservations[event.ID] = reservation
	}
	before, err := service.Status(receipt.RequestID)
	if err != nil || len(before.Questions) != 1 || before.Questions[0].State != "pending" ||
		len(before.Approvals) != 1 || before.Approvals[0].State != "pending" {
		t.Fatalf("status while the reservations are open = %+v, %v", before, err)
	}

	restored := restartService(t, copyReviewRecords(t, service.stateDir))
	for id, reservation := range reservations {
		restored.ReportAttentionDisplayed(id, reservation.Receipt)
	}
	after, err := restored.Status(receipt.RequestID)
	if err != nil || after.Status != interrupted ||
		len(after.Questions) != 1 || after.Questions[0].State != "expired" || after.Questions[0].ID != before.Questions[0].ID ||
		len(after.Approvals) != 1 || after.Approvals[0].State != "expired" || after.Approvals[0].ID != before.Approvals[0].ID {
		t.Fatalf("recovered status after late reports = %+v, %v", after, err)
	}
}

func announceTestAttention(service *Service, pending func() bool) {
	service.mu.Lock()
	defer service.mu.Unlock()
	service.announceAttentionLocked(Worker{ID: "publisher"}, AttentionQuestion, pending)
}

func requireNoAttentionDisplay(t *testing.T, events <-chan WorkerAttention) {
	t.Helper()
	select {
	case event := <-events:
		t.Fatalf("unexpected notification: %+v", event)
	default:
	}
}
