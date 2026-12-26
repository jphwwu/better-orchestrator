package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func registerAttention(mux *http.ServeMux, service *core.Service, actor role) {
	if actor == user {
		mux.HandleFunc("POST /workers/{workerID}/conversation-view", func(w http.ResponseWriter, r *http.Request) {
			release, err := service.WatchWorkerConversation(r.PathValue("workerID"))
			if err != nil {
				writeError(w, http.StatusNotFound, err)
				return
			}
			defer release()

			// A live connection represents a visible conversation. Closing it
			// releases the view even when the TUI exits without a final message.
			if err := http.NewResponseController(w).Flush(); err != nil {
				return
			}
			<-r.Context().Done()
		})

		// A TUI holds this connection while it runs. When its terminal shows
		// notifications it claims them, and the service leaves the
		// notification to the terminal, where a click leads back.
		mux.HandleFunc("GET /attention", func(w http.ResponseWriter, r *http.Request) {
			events, stop := service.WatchAttention(core.AttentionWatchOptions{ClaimNotifications: claimsAttentionNotifications(r), HostApp: requestHostApp(r),
				DisplayAck: r.URL.Query().Get(attentionDisplayAckParameter) == "1", Kinds: requestAttentionKinds(r)})
			defer stop()
			streamAttention(w, r, events)
		})

		// The TUI asked to notify claims an event here before it writes the
		// notification to its terminal, and writes it only when granted.
		mux.HandleFunc("POST /attention/{id}/claim", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, attentionClaim{Granted: service.ClaimAttention(r.PathValue("id"))})
		})
		mux.HandleFunc("POST /attention/{id}/reserve", func(w http.ResponseWriter, r *http.Request) {
			var offer attentionOffer
			if _, err := decodeRequestBody(w, r, &offer, true); err != nil {
				writeError(w, http.StatusBadRequest, err)
				return
			}
			writeJSON(w, http.StatusOK, service.ReserveAttention(r.PathValue("id"), offer.Offer))
		})
		mux.HandleFunc("POST /attention/{id}/displayed", func(w http.ResponseWriter, r *http.Request) {
			var display attentionDisplay
			if _, err := decodeRequestBody(w, r, &display, true); err != nil {
				writeError(w, http.StatusBadRequest, err)
				return
			}
			service.ReportAttentionDisplayed(r.PathValue("id"), display.Receipt)
			w.WriteHeader(http.StatusNoContent)
		})
	}

	mux.HandleFunc("POST /questions/{id}/answer", func(w http.ResponseWriter, r *http.Request) {
		if actor == coordinator {
			answerCoordinatorQuestion(w, r, service)
			return
		}

		var answers worker.QuestionAnswers
		if _, err := decodeRequestBody(w, r, &answers, false); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}

		if err := service.AnswerQuestion(r.PathValue("id"), answers); err != nil {
			writeError(w, http.StatusConflict, err)
			return
		}

		writeJSON(w, http.StatusOK, struct{}{})
	})

	mux.HandleFunc("POST /questions/{id}/decline", func(w http.ResponseWriter, r *http.Request) {
		if actor != user {
			writeError(w, http.StatusForbidden, errors.New("only the TUI can decline worker questions"))
			return
		}

		if err := service.DeclineQuestion(r.PathValue("id")); err != nil {
			writeError(w, http.StatusConflict, err)
			return
		}

		writeJSON(w, http.StatusOK, struct{}{})
	})

	if actor == user {
		mux.HandleFunc("POST /workers/{workerID}/requests/{requestID}/questions/{id}/{decision}", func(w http.ResponseWriter, r *http.Request) {
			decision := r.PathValue("decision")
			var answers worker.QuestionAnswers
			switch decision {
			case "answer":
				if _, err := decodeRequestBody(w, r, &answers, false); err != nil {
					writeError(w, http.StatusBadRequest, err)
					return
				}
			case "decline":
			default:
				writeError(w, http.StatusBadRequest, errors.New("choose answer or decline"))
				return
			}
			if err := service.DecideQuestionForRequest(r.PathValue("workerID"), r.PathValue("requestID"), r.PathValue("id"), answers, decision == "decline"); err != nil {
				writeError(w, http.StatusConflict, err)
				return
			}
			writeJSON(w, http.StatusOK, struct{}{})
		})
	}

	mux.HandleFunc("POST /requests/{id}/read", func(w http.ResponseWriter, r *http.Request) {
		if actor != user {
			writeError(w, http.StatusForbidden, errors.New("only the TUI can mark results as read"))
			return
		}

		if err := service.MarkResultRead(r.PathValue("id")); err != nil {
			writeError(w, http.StatusConflict, err)
			return
		}

		writeJSON(w, http.StatusOK, struct{}{})
	})
}

// attentionClaimParameter marks a watch whose TUI shows notifications.
const attentionClaimParameter = "notify"

// attentionDisplayAckParameter opts into the acknowledged handoff.
const attentionDisplayAckParameter = "display_ack"

// attentionHostParameter carries the bundle ID of the app that hosts the TUI.
const attentionHostParameter = "host"

// attentionKindsParameter lists the attention kinds a TUI knows beyond
// approvals and questions, separated by commas.
const attentionKindsParameter = "kinds"

// requestAttentionKinds returns the known kinds a TUI announced.
func requestAttentionKinds(r *http.Request) []core.AttentionKind {
	var kinds []core.AttentionKind
	for kind := range strings.SplitSeq(r.URL.Query().Get(attentionKindsParameter), ",") {
		if core.AttentionKind(kind) == core.AttentionStalled {
			kinds = append(kinds, core.AttentionStalled)
		}
	}
	return kinds
}

var bundleIdentifierPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,254}$`)

// requestHostApp is the bundle ID a TUI recorded for its host app, empty when
// it sent none or something that is no bundle ID. The ID later reaches a
// helper's command line, so only the characters of a bundle ID pass.
func requestHostApp(r *http.Request) string {
	host := r.URL.Query().Get(attentionHostParameter)
	if !bundleIdentifierPattern.MatchString(host) {
		return ""
	}
	return host
}

// claimsAttentionNotifications reports whether the watching TUI raises
// notifications through its terminal.
func claimsAttentionNotifications(r *http.Request) bool {
	return r.URL.Query().Get(attentionClaimParameter) == "1"
}

// attentionClaim answers a TUI's claim of an attention event.
type attentionClaim struct {
	Granted bool `json:"granted"`
}

type attentionOffer struct {
	Offer string `json:"offer"`
}

type attentionDisplay struct {
	Receipt string `json:"receipt"`
}

// streamAttention writes each event as one JSON line until the TUI
// disconnects. A handoff that expires without a display report or legacy
// claim falls back to the service's own notification. The
// notification preference is read for every event, so "notifications off"
// silences the TUI as well as the desktop.
func streamAttention(w http.ResponseWriter, r *http.Request, events <-chan core.WorkerAttention) {
	controller := http.NewResponseController(w)
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	if err := controller.Flush(); err != nil {
		return
	}

	encoder := json.NewEncoder(w)
	for {
		select {
		case <-r.Context().Done():
			return
		case event := <-events:
			settings, err := ReadTUISettings()
			if err != nil || settings.DesktopNotificationsDisabled {
				continue
			}
			if err := encoder.Encode(event); err != nil {
				return
			}
			if err := controller.Flush(); err != nil {
				return
			}
		}
	}
}

// ClaimAttention takes a notification under the legacy protocol.
func (c *Client) ClaimAttention(ctx context.Context, id string) (bool, error) {
	claim, err := call[attentionClaim](ctx, c, http.MethodPost, "/attention/"+url.PathEscape(id)+"/claim", nil)
	return claim.Granted, err
}

// ReserveAttention asks for the display receipt for a selected offer.
func (c *Client) ReserveAttention(ctx context.Context, id, offer string) (core.AttentionReservation, error) {
	body, err := json.Marshal(attentionOffer{Offer: offer})
	if err != nil {
		return core.AttentionReservation{}, err
	}
	return call[core.AttentionReservation](ctx, c, http.MethodPost, "/attention/"+url.PathEscape(id)+"/reserve", bytes.NewReader(body))
}

// ReportAttentionDisplayed reports a successful terminal write.
func (c *Client) ReportAttentionDisplayed(ctx context.Context, id, receipt string) error {
	body, err := json.Marshal(attentionDisplay{Receipt: receipt})
	if err != nil {
		return err
	}
	_, err = call[struct{}](ctx, c, http.MethodPost, "/attention/"+url.PathEscape(id)+"/displayed", bytes.NewReader(body))
	return err
}

// WatchAttention tells the service that a TUI is open and hands notice every
// worker that starts waiting for the user, until ctx ends or the connection
// closes. With ClaimNotifications set the TUI may raise the notifications
// itself: the events it should show arrive with Notify set, and it shows one
// only after a reservation or legacy claim succeeds. HostApp names the app
// that hosts the TUI, so the service's own notification brings that app to
// the front on a click.
func (c *Client) WatchAttention(ctx context.Context, options core.AttentionWatchOptions, notice func(core.WorkerAttention)) error {
	query := url.Values{}
	if options.ClaimNotifications {
		query.Set(attentionClaimParameter, "1")
		if options.DisplayAck {
			query.Set(attentionDisplayAckParameter, "1")
		}
	}
	if options.HostApp != "" {
		query.Set(attentionHostParameter, options.HostApp)
	}
	if len(options.Kinds) != 0 {
		kinds := make([]string, 0, len(options.Kinds))
		for _, kind := range options.Kinds {
			kinds = append(kinds, string(kind))
		}
		query.Set(attentionKindsParameter, strings.Join(kinds, ","))
	}
	address := "http://orchestrator/attention"
	if len(query) > 0 {
		address += "?" + query.Encode()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}

	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return readResponseError(response)
	}

	decoder := json.NewDecoder(response.Body)
	for {
		var event core.WorkerAttention
		if err := decoder.Decode(&event); err != nil {
			if errors.Is(err, io.EOF) || ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		notice(event)
	}
}

func answerCoordinatorQuestion(w http.ResponseWriter, r *http.Request, service *core.Service) {
	var input core.AnswerQuestionInput
	if _, err := decodeRequestBody(w, r, &input, true); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	err := service.AnswerOwnedQuestion(input, requestWorkerOwner(r))
	switch {
	case errors.Is(err, core.ErrQuestionNotFound), errors.Is(err, core.ErrRequestNotFound):
		writeError(w, http.StatusNotFound, err)
	case errors.Is(err, core.ErrQuestionAnswerRefused):
		writeError(w, http.StatusForbidden, err)
	case err != nil:
		writeError(w, http.StatusConflict, err)
	default:
		writeJSON(w, http.StatusOK, struct{}{})
	}
}

const oldQuestionAnswerError = "only the TUI can answer worker questions"

func (c *Client) AnswerCoordinatorQuestion(ctx context.Context, input core.AnswerQuestionInput) error {
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}

	// Use the existing answer route so an older service returns its known
	// refusal. The request ID and optional question ID travel in the body.
	id := input.QuestionID
	if id == "" {
		id = "pending"
	}

	_, err = call[struct{}](ctx, c, http.MethodPost, "/questions/"+url.PathEscape(id)+"/answer", bytes.NewReader(body))
	if err != nil && err.Error() == oldQuestionAnswerError {
		return errOlderService
	}
	return err
}

func (c *Client) AnswerQuestion(ctx context.Context, id string, answers worker.QuestionAnswers) error {
	body, err := json.Marshal(answers)
	if err != nil {
		return err
	}

	_, err = call[struct{}](ctx, c, http.MethodPost, "/questions/"+url.PathEscape(id)+"/answer", bytes.NewReader(body))
	return err
}

func (c *Client) DeclineQuestion(ctx context.Context, id string) error {
	_, err := call[struct{}](ctx, c, http.MethodPost, "/questions/"+url.PathEscape(id)+"/decline", nil)
	return err
}

func (c *Client) AnswerQuestionForRequest(ctx context.Context, workerID, requestID, id string, answers worker.QuestionAnswers) error {
	body, err := json.Marshal(answers)
	if err != nil {
		return err
	}
	return c.decideForRequest(ctx, workerID, requestID, "questions", id, "answer", bytes.NewReader(body))
}

func (c *Client) DeclineQuestionForRequest(ctx context.Context, workerID, requestID, id string) error {
	return c.decideForRequest(ctx, workerID, requestID, "questions", id, "decline", nil)
}

func (c *Client) MarkResultRead(ctx context.Context, id string) error {
	_, err := call[struct{}](ctx, c, http.MethodPost, "/requests/"+url.PathEscape(id)+"/read", nil)
	return err
}

// WatchWorkerConversation tells the service what the TUI shows until ctx ends
// or the connection closes.
func (c *Client) WatchWorkerConversation(ctx context.Context, workerID string) error {
	path := "/workers/" + url.PathEscape(workerID) + "/conversation-view"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://orchestrator"+path, nil)
	if err != nil {
		return err
	}

	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return readResponseError(response)
	}

	_, err = io.Copy(io.Discard, response.Body)
	return err
}
