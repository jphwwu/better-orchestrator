package worker

import (
	"context"
	"time"
)

// The kinds of RuntimeRecord.
const (
	// RecordExport is a copy of the runtime's session that the service made
	// itself, with the runtime's own export command.
	RecordExport = "export"
	// RecordTranscript is a file the runtime keeps anyway.
	RecordTranscript = "transcript"
)

// RuntimeRecord points at a runtime's own record of a worker's conversation,
// the one thing a stall or a failure can be analysed with afterwards. The
// service never copies a runtime's credentials: an export holds the session
// only, and a transcript stays where the runtime wrote it.
type RuntimeRecord struct {
	Kind string `json:"kind"`
	// Path is the export or the transcript. It is empty when the runtime
	// could not provide one; Error then says why.
	Path string `json:"path,omitempty"`
	// LogDirectory is where the runtime logs for this worker, when it is
	// known. It may be gone with the worker's private profile.
	LogDirectory string    `json:"log_directory,omitempty"`
	Error        string    `json:"error,omitempty"`
	At           time.Time `json:"at,omitzero"`
}

// RecordKeeper is a session that can save or locate its runtime's own record
// of the conversation. The service calls it when a request is canceled, fails
// or is restarted, while the session's process and private profile still
// exist. directory and name say where a record that has to be copied goes;
// ctx is the service's, not the canceled request's. On failure the returned
// record still names the Kind, and the error says why there is no record.
type RecordKeeper interface {
	KeepRecord(ctx context.Context, directory, name string) (RuntimeRecord, error)
}
