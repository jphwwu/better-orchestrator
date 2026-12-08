package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Command grants let a writing worker run a class of commands without
// asking. Two sources exist:
//
//   - Allow for this worker: the user allows the displayed pattern in the
//     approval review. The grant lives in memory on the request it was given
//     in, so it ends when that request ends (completed, failed, canceled,
//     the worker closed) and a service restart never brings it back.
//   - The repository's trusted commands, read from the worktree's base
//     commit. The user confirms the list once per repository and runtime;
//     the confirmation names the list's exact content, so a changed list
//     asks again. A confirmation covers only the runtime whose rights the
//     review showed: Codex runs a covered command without network, OpenCode
//     and Claude Code with it.
//
// Only commands a backend parsed as sandbox.Invocation can be covered; that
// parse refuses everything that can leave the worktree.

// TrustedCommandsOffer shows a repository's trusted commands in a review
// whose command they cover, for the user to confirm.
type TrustedCommandsOffer struct {
	Repository string `json:"repository"`
	// Runtime is the runtime whose workers a confirmation covers.
	Runtime  Runtime  `json:"runtime"`
	Path     string   `json:"path"`
	Digest   string   `json:"digest"`
	Patterns []string `json:"patterns"`
	Ignored  []string `json:"ignored,omitempty"`
}

type trustedCommandsConfirmation struct {
	Repository  string    `json:"repository"`
	Runtime     Runtime   `json:"runtime"`
	Digest      string    `json:"digest"`
	ConfirmedAt time.Time `json:"confirmed_at"`
}

type trustedCommandsRecord struct {
	Confirmations []trustedCommandsConfirmation `json:"confirmations"`
}

// SetTrustedCommandsFile places the record of confirmed repository lists,
// normally in the state root that all sessions share.
func (s *Service) SetTrustedCommandsFile(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trustedCommandsFile = path
}

func (s *Service) trustedCommandsPath() string {
	if s.trustedCommandsFile != "" {
		return s.trustedCommandsFile
	}
	return filepath.Join(s.stateDir, "trusted-commands.json")
}

func (s *Service) readTrustedCommands() (trustedCommandsRecord, error) {
	var record trustedCommandsRecord
	data, err := os.ReadFile(s.trustedCommandsPath())
	if errors.Is(err, os.ErrNotExist) {
		return record, nil
	}
	if err != nil {
		return record, err
	}
	return record, json.Unmarshal(data, &record)
}

// trustedCommandsConfirmed reports whether the user confirmed this exact
// list for the repository and runtime. An unreadable record counts as
// unconfirmed.
func (s *Service) trustedCommandsConfirmed(repository string, runtime Runtime, digest string) bool {
	if repository == "" || digest == "" || runtime == "" {
		return false
	}
	record, err := s.readTrustedCommands()
	if err != nil {
		return false
	}
	return slices.ContainsFunc(record.Confirmations, func(c trustedCommandsConfirmation) bool {
		return c.Repository == repository && c.Runtime == runtime && c.Digest == digest
	})
}

func (s *Service) confirmTrustedCommands(repository string, runtime Runtime, digest string) error {
	record, err := s.readTrustedCommands()
	if err != nil {
		return fmt.Errorf("read the confirmed trusted commands: %w", err)
	}
	// Workers of one repository can start from commits with different lists;
	// each confirmed content stays confirmed.
	record.Confirmations = slices.DeleteFunc(record.Confirmations, func(c trustedCommandsConfirmation) bool {
		return c.Repository == repository && c.Runtime == runtime && c.Digest == digest
	})
	record.Confirmations = append(record.Confirmations, trustedCommandsConfirmation{
		Repository: repository, Runtime: runtime, Digest: digest, ConfirmedAt: time.Now().UTC(),
	})

	path := s.trustedCommandsPath()
	file, err := os.CreateTemp(filepath.Dir(path), ".trusted-commands-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err := json.NewEncoder(file).Encode(record); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// listedPattern returns the pattern of the request's trusted commands that
// covers the invocation.
func listedPattern(list worker.TrustedCommands, invocation sandbox.Invocation) (sandbox.Pattern, bool) {
	for _, pattern := range list.Patterns {
		if pattern.Matches(invocation) {
			return pattern, true
		}
	}
	return sandbox.Pattern{}, false
}

// coveringGrant returns why the request may run the invocation without
// asking, or "" when it must ask.
func (s *Service) coveringGrant(run *workerRun, request *requestRun, invocation sandbox.Invocation) string {
	for _, grant := range request.grants {
		if grant.Matches(invocation) {
			return fmt.Sprintf("Allowed for this worker until its request ends: `%s`", grant)
		}
	}
	if pattern, found := listedPattern(request.trusted, invocation); found &&
		s.trustedCommandsConfirmed(run.worker.Repository, run.worker.Runtime.orDefault(), request.trusted.Digest) {
		return fmt.Sprintf("Allowed by the repository's trusted commands (%s): `%s`", worker.TrustedCommandsPath, pattern)
	}
	return ""
}

func (s *Service) trustedCommandsOffer(run *workerRun, request *requestRun, invocation sandbox.Invocation) *TrustedCommandsOffer {
	if _, found := listedPattern(request.trusted, invocation); !found {
		return nil
	}
	offer := &TrustedCommandsOffer{
		Repository: run.worker.Repository, Runtime: run.worker.Runtime.orDefault(), Path: worker.TrustedCommandsPath,
		Digest:  request.trusted.Digest,
		Ignored: slices.Clone(request.trusted.Ignored),
	}
	for _, pattern := range request.trusted.Patterns {
		offer.Patterns = append(offer.Patterns, pattern.String())
	}
	return offer
}
