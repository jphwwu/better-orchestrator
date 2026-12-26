package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestQuestionRemainsInTUIAfterLosingAttentionReservationResponse(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	ctx, cancel := context.WithTimeout(h.context, eventDeadline)
	defer cancel()
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(h.stateDir, "tui.sock"))
	}}
	watchContext, closeWatch := context.WithCancel(ctx)
	defer closeWatch()
	watchRequest, err := http.NewRequestWithContext(watchContext, http.MethodGet, "http://orchestrator/attention?notify=1&display_ack=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	watch, err := (&http.Client{Transport: transport}).Do(watchRequest)
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Body.Close()
	if watch.StatusCode != http.StatusOK {
		t.Fatalf("attention watch returned HTTP %d", watch.StatusCode)
	}

	type reservationLoss struct {
		event core.WorkerAttention
		err   error
	}
	lost := make(chan reservationLoss, 1)
	go func() {
		var event core.WorkerAttention
		var line json.RawMessage
		err := json.NewDecoder(watch.Body).Decode(&line)
		if err == nil && bytes.Contains(line, []byte("What output format?")) {
			err = errors.New("attention stream disclosed the question text")
		}
		if err == nil {
			err = json.Unmarshal(line, &event)
		}
		if err == nil {
			err = loseReservationResponse(ctx, transport, event)
		}
		lost <- reservationLoss{event, err}
	}()

	receipt := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", pendingQuestionTask)
	loss := <-lost
	closeWatch()
	if !errors.Is(loss.err, errReservationResponseLost) || loss.event.Kind != core.AttentionQuestion || loss.event.WorkerID != receipt.WorkerID {
		t.Fatalf("lost response for %q on worker %q: %v", loss.event.Kind, loss.event.WorkerID, loss.err)
	}

	terminal := openTerminal(h)
	terminal.expect(ctx, t, "awaiting answer")
	terminal.typeKeys(t, "\x1bOR") // F3
	terminal.expect(ctx, t, "What output format?")
	terminal.expect(ctx, t, "Type your answer")
	status := cliJSON[core.RequestStatus](owner, "status", receipt.RequestID)
	if len(status.Questions) != 1 || status.Questions[0].State != "pending" {
		t.Fatalf("question after the lost reservation response = %+v", status.Questions)
	}

	cliJSON[struct{}](owner, "answer", receipt.RequestID, "--text", "Markdown")
	finished := cliJSON[core.RequestStatus](owner, "wait", receipt.RequestID)
	if finished.Status != "completed" || finished.Reply != "Received: Markdown" ||
		len(finished.Questions) != 1 || finished.Questions[0].ID != status.Questions[0].ID || finished.Questions[0].State != "answered" {
		t.Fatalf("request after answering the original question = %+v", finished)
	}
	output, err := owner.command("answer", receipt.RequestID, "--question", status.Questions[0].ID, "--text", "Markdown").CombinedOutput()
	if err == nil || !strings.Contains(string(output), "already answered") {
		t.Fatalf("second answer = %q, %v", output, err)
	}
}

var errReservationResponseLost = errors.New("fixture discarded the granted reservation response")

func loseReservationResponse(ctx context.Context, transport http.RoundTripper, event core.WorkerAttention) error {
	if !event.Notify || event.Offer == "" {
		return errors.New("service did not offer an acknowledged notification")
	}
	body, err := json.Marshal(map[string]string{"offer": event.Offer})
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://orchestrator/attention/"+event.ID+"/reserve", bytes.NewReader(body))
	if err != nil {
		return err
	}
	_, err = (&http.Client{Transport: dropReservationResponse{transport}}).Do(request)
	return err
}

type dropReservationResponse struct{ transport http.RoundTripper }

func (drop dropReservationResponse) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := drop.transport.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("reservation returned HTTP %d", response.StatusCode)
	}
	var reservation core.AttentionReservation
	if err := json.NewDecoder(response.Body).Decode(&reservation); err != nil {
		return nil, err
	}
	if reservation.Receipt == "" || reservation.Expires.IsZero() {
		return nil, errors.New("service did not grant the reservation")
	}
	return nil, errReservationResponseLost
}
