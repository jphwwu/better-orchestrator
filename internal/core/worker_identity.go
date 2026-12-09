package core

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
)

// WorkerIdentity contains the descriptive labels of a worker. Its role
// separately determines which permissions it has.
type WorkerIdentity struct {
	Name     string `json:"name,omitempty"`
	Kind     string `json:"kind,omitempty"`
	RunLabel string `json:"run_label,omitempty"`
}

// WorkerOwner identifies the conversation that receives the worker's deliveries.
type WorkerOwner struct {
	OwnerID    string `json:"owner_id,omitempty"`
	OwnerLabel string `json:"owner_label,omitempty"`
	// OwnerLabelSet marks a label that was chosen explicitly. A label that
	// only names the caller's directory never replaces such a label.
	OwnerLabelSet bool `json:"owner_label_set,omitempty"`
}

type RenameInput struct {
	WorkerID string  `json:"worker_id" jsonschema:"ID of the worker to update"`
	Name     *string `json:"name,omitempty" jsonschema:"New display name. An empty string restores the repository directory name."`
	RunLabel *string `json:"run_label,omitempty" jsonschema:"New run label. An empty string clears the label."`
}

func (s *Service) RenameWorker(input RenameInput) (WorkerIdentity, error) {
	if input.Name == nil && input.RunLabel == nil {
		return WorkerIdentity{}, errors.New("name or run label must be provided")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.context.Err(); err != nil {
		return WorkerIdentity{}, err
	}

	run, err := s.workerLocked(input.WorkerID)
	if err != nil {
		return WorkerIdentity{}, err
	}

	worker := run.worker
	if input.Name != nil {
		worker.Name = workerName(*input.Name)
	}

	if input.RunLabel != nil {
		worker.RunLabel = workerLabel(*input.RunLabel)
	}

	if worker.WorkerIdentity == run.worker.WorkerIdentity {
		return worker.displayIdentity(), nil
	}

	latest := s.requests[worker.LatestRequestID].request
	if err := s.persist(worker, latest); err != nil {
		return WorkerIdentity{}, fmt.Errorf("record worker labels: %w", err)
	}

	run.worker = worker

	return worker.displayIdentity(), nil
}

func (w Worker) DisplayName() string {
	if w.Name != "" {
		return w.Name
	}

	return workerName(filepath.Base(w.Repository))
}

func (w Worker) displayIdentity() WorkerIdentity {
	identity := w.WorkerIdentity
	identity.Name = w.DisplayName()
	return identity
}

func (owner WorkerOwner) normalized() WorkerOwner {
	owner.OwnerLabel = NormalizeOwnerLabel(owner.OwnerID, owner.OwnerLabel)
	return owner
}

// NormalizeOwnerLabel makes the conversation's directory name safe for display
// and gives existing owner IDs a short label when no directory was sent.
func NormalizeOwnerLabel(id, label string) string {
	if id == "" {
		return ""
	}

	if label = ownerLabel(label); label != "" {
		return label
	}

	const fallbackLength = 8
	runes := []rune(workerLabel(id))
	return string(runes[:min(len(runes), fallbackLength)])
}

// maxOwnerLabelLength limits a conversation label in runes.
const maxOwnerLabelLength = 60

func ownerLabel(value string) string {
	label := []rune(workerLabel(value))
	return strings.TrimSpace(string(label[:min(maxOwnerLabelLength, len(label))]))
}

func workerName(value string) string {
	const maxNameLength = 40
	name := []rune(workerLabel(value))
	return strings.TrimSpace(string(name[:min(maxNameLength, len(name))]))
}

func workerLabel(value string) string {
	value = strings.Map(func(character rune) rune {
		switch {
		case unicode.IsSpace(character):
			return ' '
		case unicode.IsControl(character), unicode.Is(unicode.Bidi_Control, character):
			return -1
		default:
			return character
		}
	}, ansi.Strip(value))

	return strings.Join(strings.Fields(value), " ")
}
