package local

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestAttentionReservationRoutesAreLimitedToTheTUI(t *testing.T) {
	service, err := core.NewService(t.Context(), t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, actor := range []role{user, coordinator} {
		client := &Client{actor: actor, http: &http.Client{Transport: handlerTransport{serverFor(service, actor).Handler}}}
		reservation, reserveErr := client.ReserveAttention(t.Context(), "unknown", "offer")
		reportErr := client.ReportAttentionDisplayed(t.Context(), "unknown", "receipt")
		if reservation.Receipt != "" || (reserveErr == nil) != (actor == user) || (reportErr == nil) != (actor == user) {
			t.Fatalf("%s unknown reservation = %+v, %v, display report = %v", actor, reservation, reserveErr, reportErr)
		}
	}
}

func TestAttentionWatchAndClaimRemainCompatibleWithAnOlderService(t *testing.T) {
	claimed := 0
	client := &Client{actor: user, http: &http.Client{Transport: handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /attention":
			if query := r.URL.Query(); query.Get("notify") != "1" || query.Get("display_ack") != "1" {
				t.Fatalf("watch capabilities = %v", query)
			}
			// The old service ignores display_ack and has no offer field.
			_, _ = w.Write([]byte("{\"id\":\"old\",\"kind\":\"question\",\"worker_id\":\"publisher\",\"notify\":true}\n"))
		case "POST /attention/old/claim":
			claimed++
			_ = json.NewEncoder(w).Encode(attentionClaim{Granted: true})
		default:
			t.Fatalf("unexpected route on the older service: %s %s", r.Method, r.URL.Path)
		}
	})}}}
	options := core.AttentionWatchOptions{ClaimNotifications: true, DisplayAck: true}
	err := client.WatchAttention(t.Context(), options, func(event core.WorkerAttention) {
		if !event.Notify || event.Offer != "" {
			t.Fatalf("older service event = %+v", event)
		}
		if granted, err := client.ClaimAttention(t.Context(), event.ID); err != nil || !granted {
			t.Fatalf("legacy claim = %v, %v", granted, err)
		}
	})
	if err != nil || claimed != 1 {
		t.Fatalf("watch ended with %v after %d claims", err, claimed)
	}
}
