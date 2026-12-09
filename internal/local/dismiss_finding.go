package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// dismissFinding lets the user dismiss any finding and a coordinating agent
// only one on its own or an unowned worker, as with cancel.
func dismissFinding(w http.ResponseWriter, r *http.Request, service *core.Service, actor role) {
	var input core.DismissFindingInput
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	var dismissal core.FindingDismissal
	var err error
	if actor == user {
		dismissal, err = service.DismissFinding(input)
	} else {
		dismissal, err = service.DismissOwnedFinding(input, requestWorkerOwner(r))
	}
	switch {
	case errors.Is(err, core.ErrFindingNotFound), errors.Is(err, core.ErrRequestNotFound):
		writeError(w, http.StatusNotFound, err)
	case errors.Is(err, core.ErrFindingDismissRefused):
		writeError(w, http.StatusForbidden, err)
	case errors.Is(err, core.ErrInvalidDismissal):
		writeError(w, http.StatusBadRequest, err)
	case err != nil:
		writeError(w, http.StatusConflict, err)
	default:
		writeJSON(w, http.StatusOK, dismissal)
	}
}

func (c *Client) DismissFinding(ctx context.Context, input core.DismissFindingInput) (core.FindingDismissal, error) {
	body, err := json.Marshal(input)
	if err != nil {
		return core.FindingDismissal{}, err
	}

	dismissal, err := call[core.FindingDismissal](ctx, c, http.MethodPost, "/findings/dismiss", bytes.NewReader(body))
	// An older service has no such route and answers with a plain 404 page.
	var response httpResponseError
	if errors.As(err, &response) && response.status == http.StatusNotFound && response.message == "" {
		return dismissal, errors.New(updateSharedServiceHint)
	}
	return dismissal, err
}
