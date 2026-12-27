package core

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Keep the key outside the writer record. A service predating keyed reviews
// can rewrite that record (even on acknowledgment) and drop unknown fields.
// The original input, before profile and model resolution, identifies a retry.
type reviewSubmission struct {
	Scope     string   `json:"scope"`
	Receipt   Receipt  `json:"receipt"`
	Reviewers []string `json:"reviewers"`
}

func (input ReviewRequestInput) submissionKey() (file, scope string, err error) {
	if input.SubmissionID == "" {
		return "", "", nil
	}
	data, err := json.Marshal(input)
	if err != nil {
		return "", "", err
	}
	return fmt.Sprintf("review-submission-%x.json", sha256.Sum256([]byte(input.SubmissionID))),
		fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%q %s", cmp.Or(input.WorkerOwner.OwnerID, input.BudgetOwnerID), data))), nil
}

func (s *Service) replayReviewLocked(file, scope string) (Receipt, bool, error) {
	if file == "" {
		return Receipt{}, false, nil
	}
	data, err := readPrivateFile(filepath.Join(s.stateDir, file), bundleFileLimit)
	if errors.Is(err, os.ErrNotExist) {
		return Receipt{}, false, nil
	}
	var saved reviewSubmission
	if err == nil {
		err = json.Unmarshal(data, &saved)
	}
	if err != nil {
		return Receipt{}, true, fmt.Errorf("read review submission: %w", err)
	}
	if saved.Scope != scope {
		return Receipt{}, true, errors.New("review submission ID is already associated with a different submission")
	}
	for _, id := range append(saved.Reviewers, saved.Receipt.RequestID) {
		if r := s.requests[id]; r == nil || s.setAside[r.request.WorkerID] {
			return Receipt{}, true, errors.New("review launch is uncertain; inspect the writer and its review history before requesting a new review")
		}
	}
	return saved.Receipt, true, nil
}

// Save before any paid reviewer can start. If a launch was interrupted,
// replay refuses missing requests instead of launching the panel again.
func (s *Service) saveReviewSubmissionLocked(file, scope string, receipt Receipt, reviewers []*workerRun) error {
	if file == "" {
		return nil
	}
	saved := reviewSubmission{Scope: scope, Receipt: receipt}
	for _, run := range reviewers {
		saved.Reviewers = append(saved.Reviewers, run.active.request.RequestID)
	}
	if err := s.writeState(file, saved); err != nil {
		return err
	}
	return syncHistoryDir(s.stateDir)
}
