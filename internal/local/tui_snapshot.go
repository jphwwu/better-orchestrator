package local

import (
	"encoding/json"
	"net/http"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

type outputSubscription struct {
	Key   core.TUIToolKey `json:"key"`
	Since string          `json:"since,omitempty"`
}

func serveSnapshot(service *core.Service, w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if view := query.Get("view"); view != "1" && view != "2" {
		writeJSON(w, http.StatusOK, service.SnapshotForRun(query.Get("run")))
		return
	}

	input := core.TUISnapshotQuery{
		Since: query.Get("since"), WorkerID: query.Get("worker"), DetailsSince: query.Get("details_since"),
	}
	for _, value := range query["output"] {
		var output outputSubscription
		if err := json.Unmarshal([]byte(value), &output); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if input.Outputs == nil {
			input.Outputs = make(map[core.TUIToolKey]string)
		}
		input.Outputs[output.Key] = output.Since
	}
	if update := service.TUISnapshot(input); update != nil {
		writeJSON(w, http.StatusOK, update)
	} else {
		w.WriteHeader(http.StatusNoContent)
	}
}
