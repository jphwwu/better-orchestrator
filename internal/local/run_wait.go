package local

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// The defaults this build's clients send; the service's own debounce
// default stays 0, so an older client does not suddenly wait.
const (
	// DefaultDebounceSeconds bundles closely spaced finished requests of
	// wait --any and wait_for_run into one return.
	DefaultDebounceSeconds = 20
	// DefaultRunWaitTimeoutSeconds ends a wait until quiescence that a
	// confirmed stall or an unanswered question would hold until its
	// request ends.
	DefaultRunWaitTimeoutSeconds = 1800
)

// runWaitPath is the route of a wait for a run. It is its own route, so an
// older service answers it with a bare 404 instead of running a plain wait.
const runWaitPath = "/runs/wait"

// registerRunWait serves the coordinating agent's waits for a run.
func registerRunWait(mux *http.ServeMux, service *core.Service, actor role) {
	if actor != coordinator {
		return
	}
	mux.HandleFunc("POST "+runWaitPath, func(w http.ResponseWriter, r *http.Request) {
		var input core.RunWaitInput
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if err := input.Validate(); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}

		bundle, err := service.WaitRun(r.Context(), r.Header.Get(workerOwnerHeader), false, input)
		writeRequest(w, bundle, err)
	})
}

// debounceQuery reads the debounce of a wait for any reply in seconds. A
// client that sends none, as an older one, gets no debounce.
func debounceQuery(r *http.Request) (time.Duration, error) {
	value := r.URL.Query().Get("debounce_seconds")
	if value == "" {
		return 0, nil
	}
	seconds, err := strconv.Atoi(value)
	if err != nil || seconds < 0 || seconds > core.MaxRunDebounceSeconds {
		return 0, fmt.Errorf("debounce_seconds must be between 0 and %d", core.MaxRunDebounceSeconds)
	}
	return time.Duration(seconds) * time.Second, nil
}

// WaitRun waits for a run of the conversation's workers in the shared
// service. An older service has no such route: the call says to update it.
func (c *Client) WaitRun(ctx context.Context, input core.RunWaitInput) (core.RunBundle, error) {
	if c.workerOwner.OwnerID == "" {
		return core.RunBundle{}, core.ErrNoConversation
	}
	if err := input.Validate(); err != nil {
		return core.RunBundle{}, err
	}
	if err := c.EnsureSharedService(ctx); err != nil {
		return core.RunBundle{}, err
	}

	body, err := json.Marshal(input)
	if err != nil {
		return core.RunBundle{}, err
	}
	bundle, err := call[core.RunBundle](ctx, c, http.MethodPost, runWaitPath, bytes.NewReader(body))
	return bundle, olderServiceAnswer(err)
}
