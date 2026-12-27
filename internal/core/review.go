package core

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const (
	reviewPending    = "pending"
	reviewFindings   = "findings"
	reviewClean      = "clean"
	reviewIncomplete = "incomplete"
)

type ReviewerSpec struct {
	Runtime Runtime `json:"runtime" jsonschema:"Review runtime: codex, opencode, claude-code or copilot"`
	Model   string  `json:"model,omitempty" jsonschema:"Prefer a Codex family such as astra for its newest catalog version, or give a full ID to pin a version"`
	Effort  string  `json:"effort,omitempty"`
	Focus   string  `json:"focus,omitempty" jsonschema:"general (default), correctness, tests or security"`
}

type ReviewerOptions struct {
	VerifyFindings   *bool          `json:"verify_findings,omitempty" jsonschema:"Ask a separate verifier to try to refute findings against the same snapshot. Set false to disable a profile's verification. Completed verification makes only confirmed findings eligible for correction, while incomplete verification keeps all findings eligible."`
	Verifier         *VerifierSpec  `json:"verifier,omitempty" jsonschema:"Optional verifier settings. Defaults to the first reviewer's runtime."`
	Reviewers        []ReviewerSpec `json:"reviewers,omitempty" jsonschema:"Supply one to three independent reviewers in panel order to review the same snapshot in parallel, with optional model, effort and focus per reviewer. Use this list or the single-reviewer runtime, model and effort fields."`
	CorrectionRounds RoundLimit     `json:"correction_rounds,omitempty" jsonschema:"After the initial review (round zero), each correction round spends tokens on a writer follow-up and a fresh review. Omit for manual follow-up or set a positive maximum with no application cap (100 allows up to 100 corrections), which can end early on a clean review, no confirmed findings, cancellation, stale or incomplete evidence, unchanged code, failure, writer unavailability, ownership change, an intervening request or a restart."`
	Runtime          Runtime        `json:"runtime,omitempty" jsonschema:"Review runtime: codex, opencode, claude-code or copilot"`
	Model            string         `json:"model,omitempty" jsonschema:"Prefer a Codex family such as astra for its newest catalog version, or give a full ID to pin a version"`
	Effort           string         `json:"effort,omitempty" jsonschema:"Reviewer reasoning effort where supported"`
}

func (s *Service) validateReviewers(options ReviewerOptions, role string) error {
	if !options.requested() {
		return nil
	}
	if options.CorrectionRounds < 0 {
		return errors.New("correction rounds must be positive")
	}
	if options.CorrectionRounds > 0 && options.Reviewers == nil && options.Runtime == "" {
		return errors.New("correction rounds require at least one reviewer")
	}
	if options.Reviewers != nil {
		if len(options.Reviewers) < 1 || len(options.Reviewers) > 3 {
			return errors.New("a review panel requires one to three reviewers")
		}
		if options.Runtime != "" || options.Model != "" || options.Effort != "" {
			return errors.New("cannot combine reviewers with single-reviewer settings")
		}
	}
	for _, reviewer := range options.panel() {
		if err := s.validateReviewer(reviewer, role); err != nil {
			return err
		}
	}
	if options.Verifier != nil {
		if !options.verifiesFindings() {
			return errors.New("verifier settings require finding verification")
		}
		if err := s.validateReviewer(options.Verifier.reviewerSpec(), role); err != nil {
			return fmt.Errorf("verifier settings: %w", err)
		}
	}
	return nil
}

// MayReview includes a profile whose defaults only the service knows.
func (options ReviewerOptions) MayReview(profile string, noReview bool, task string) bool {
	return options.requested() || profile != "" && !noReview || len(reviewDocuments(task)) > 0
}

func (options ReviewerOptions) requested() bool {
	return options.verifiesFindings() || options.Verifier != nil || options.hasReviewerSettings() || options.CorrectionRounds != 0
}

func (options ReviewerOptions) verifiesFindings() bool {
	return options.VerifyFindings != nil && *options.VerifyFindings
}

func (options ReviewerOptions) hasReviewerSettings() bool {
	return options.Reviewers != nil || options.Runtime != "" || options.Model != "" || options.Effort != ""
}

var errNoReviewWithReviewer = errors.New("cannot combine no_review with reviewer options")

func (options ReviewerOptions) withDefaults(defaults ReviewerOptions) ReviewerOptions {
	switch panel := defaults.panel(); {
	case !options.hasReviewerSettings():
		options.Reviewers = defaults.Reviewers
		options.Runtime, options.Model, options.Effort = defaults.Runtime, defaults.Model, defaults.Effort
	case options.Reviewers == nil && options.Runtime == "" && defaults.hasReviewerSettings() && len(panel) == 1:
		// A model or effort alone overrides that field of the one saved reviewer.
		member := panel[0]
		member.Model = cmp.Or(options.Model, member.Model)
		member.Effort = cmp.Or(options.Effort, member.Effort)
		options.Reviewers = []ReviewerSpec{member}
		options.Model, options.Effort = "", ""
	}
	if options.CorrectionRounds == 0 {
		options.CorrectionRounds = defaults.CorrectionRounds
	}
	if options.VerifyFindings == nil {
		options.VerifyFindings = defaults.VerifyFindings
	}
	if options.Verifier == nil && options.verifiesFindings() {
		options.Verifier = defaults.Verifier
	}
	if options.VerifyFindings != nil && !*options.VerifyFindings {
		options.VerifyFindings = nil
	}

	return options
}

func (options ReviewerOptions) snapshot() ReviewerOptions {
	options.Reviewers = slices.Clone(options.Reviewers)
	if options.VerifyFindings != nil {
		verify := *options.VerifyFindings
		options.VerifyFindings = &verify
	}
	if options.Verifier != nil {
		verifier := *options.Verifier
		options.Verifier = &verifier
	}
	return options
}

func (options ReviewerOptions) panel() []ReviewerSpec {
	if options.Reviewers != nil {
		return options.Reviewers
	}
	return []ReviewerSpec{{Runtime: options.Runtime, Model: options.Model, Effort: options.Effort}}
}

func (s *Service) validateReviewer(options ReviewerSpec, role string) error {
	if role != writing || options.Runtime == "" {
		return errors.New("an independent review requires a writing request and a reviewer runtime")
	}

	switch options.Focus {
	case "", "general", "correctness", "tests", "security":
	default:
		return fmt.Errorf("unknown reviewer focus %q", options.Focus)
	}
	if options.Model != "" && strings.TrimSpace(options.Model) == "" {
		return errors.New("reviewer model must not be blank")
	}
	var effort *string
	if options.Effort != "" {
		effort = &options.Effort
	}
	_, err := s.startModelSettings(options.Runtime, options.Model, effort)
	return err
}

func (s *Service) needsReviewModelLookup(options ReviewerOptions) bool {
	needsLookup := func(spec ReviewerSpec) bool {
		return s.needsReviewerModelLookup(spec) || needsCodexFamily(spec.Runtime, spec.Model)
	}
	return slices.ContainsFunc(options.panel(), needsLookup) || options.Verifier != nil && needsLookup(options.Verifier.reviewerSpec())
}

func (options ReviewerOptions) resolveModelFamilies(resolve modelResolver) (ReviewerOptions, error) {
	options.Reviewers = slices.Clone(options.Reviewers)
	for index, reviewer := range options.panel() {
		settings, err := resolve(reviewer.Runtime, worker.ModelSettings{Model: reviewer.Model, Effort: reviewer.Effort})
		if err != nil {
			return options, fmt.Errorf("reviewer %d model settings: %w", index+1, err)
		}
		if options.Reviewers == nil {
			options.Model = settings.Model
		} else {
			options.Reviewers[index].Model = settings.Model
		}
	}
	if options.Verifier != nil {
		verifier := *options.Verifier
		settings, err := resolve(verifier.Runtime, worker.ModelSettings{Model: verifier.Model, Effort: verifier.Effort})
		if err != nil {
			return options, fmt.Errorf("verifier model settings: %w", err)
		}
		verifier.Model = settings.Model
		options.Verifier = &verifier
	}
	return options, nil
}

func (s *Service) needsReviewerModelLookup(options ReviewerSpec) bool {
	return options.Runtime != "" && (options.Model != "" || options.Effort != "") &&
		s.runtimeModelChecks(options.Runtime).AtStart
}

func (s *Service) validateReviewModel(ctx context.Context, options ReviewerOptions) error {
	for _, reviewer := range options.panel() {
		if err := s.validateReviewerModel(ctx, reviewer); err != nil {
			return err
		}
	}
	if options.Verifier != nil {
		return s.validateReviewerModel(ctx, options.Verifier.reviewerSpec())
	}
	return nil
}

func (s *Service) validateReviewerModel(ctx context.Context, options ReviewerSpec) error {
	if !s.needsReviewerModelLookup(options) {
		return nil
	}
	backend, err := s.backendFor(options.Runtime)
	if err != nil {
		return err
	}
	validator, ok := backend.(worker.ModelValidator)
	if !ok {
		return errors.New("reviewer runtime cannot validate its model settings")
	}

	// The reviewer runs in a fresh folder next to the other review
	// directories, not in the writer's repository, so it never sees the
	// repository's own OpenCode configuration. Validating in such a folder
	// accepts exactly the models the reviewer can start with, and needs no
	// change to how the reviewer is launched.
	dir, err := os.MkdirTemp(s.stateDir, ".review-model-")
	if err != nil {
		return fmt.Errorf("create the reviewer model check directory: %w", err)
	}
	defer os.RemoveAll(dir)
	checkout, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("resolve the reviewer model check directory: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, worker.StartupTimeout)
	defer cancel()
	if err := validator.ValidateModel(ctx, checkout, s.stateDirectories(), worker.ModelSettings{Model: options.Model, Effort: options.Effort}); err != nil {
		return fmt.Errorf("reviewer model settings: %w", err)
	}

	return nil
}

type ReviewerResult struct {
	Snapshot       string        `json:"snapshot,omitempty"`
	Coverage       []ReviewClaim `json:"coverage,omitempty"`
	CoverageDigest string        `json:"coverage_digest,omitempty"`
	Runtime        Runtime       `json:"runtime"`
	// Empty until the runtime reports its configured default model.
	Model     string          `json:"model"`
	Effort    string          `json:"effort,omitempty"`
	Focus     string          `json:"focus"`
	RequestID string          `json:"request_id"`
	WorkerID  string          `json:"worker_id"`
	Status    string          `json:"status"`
	Reason    string          `json:"reason,omitempty"`
	Findings  []ReviewFinding `json:"findings,omitempty"`
	// MalformedReplies are the reviewer's replies that held no verdict, cut to
	// malformedReplyLimit: the first one, and the one to the request to send
	// the verdict again.
	MalformedReplies []string `json:"malformed_replies,omitempty"`
}

// Review identifies the captured revision after the snapshot directories are gone.
// The singular links retain the first reviewer for existing clients.
type Review struct {
	sourceText         map[string]string
	Snapshot           string               `json:"snapshot,omitempty"`
	Sources            []ReviewSource       `json:"sources,omitempty"`
	Verification       *FindingVerification `json:"verification,omitempty"`
	Reviewers          []ReviewerResult     `json:"reviewers,omitempty"`
	WriterRequestID    string               `json:"writer_request_id"`
	ReviewerRequestID  string               `json:"reviewer_request_id"`
	ReviewerWorkerID   string               `json:"reviewer_worker_id"`
	BaseCommit         string               `json:"base_commit,omitempty"`
	Revision           RequestRevision      `json:"revision"`
	Status             string               `json:"status"`
	CaptureError       string               `json:"capture_error,omitempty"`
	Reason             string               `json:"reason,omitempty"`
	NotVerified        string               `json:"not_verified,omitempty"`
	BinaryFilesNotRead []ReviewBinaryFile   `json:"binary_files_not_read,omitempty"`
	Findings           []ReviewFinding      `json:"findings,omitempty"`
	Dismissals         []FindingDismissal   `json:"dismissals,omitempty"`
}

type ReviewFinding struct {
	ID                 string `json:"id,omitempty"`
	Verification       string `json:"verification,omitempty"`
	VerificationReason string `json:"verification_reason,omitempty"`
	ReviewerRequestID  string `json:"reviewer_request_id,omitempty"`
	File               string `json:"file,omitempty"`
	Line               int    `json:"line,omitempty"`
	Message            string `json:"message"`
}

func (r *Review) snapshot() *Review {
	if r == nil {
		return nil
	}
	review := *r
	review.Sources = slices.Clone(r.Sources)
	if r.Verification != nil {
		v := *r.Verification
		v.MalformedReplies = slices.Clone(v.MalformedReplies)
		review.Verification = &v
	}
	review.Findings = slices.Clone(r.Findings)
	review.Dismissals = slices.Clone(r.Dismissals)
	review.BinaryFilesNotRead = slices.Clone(r.BinaryFilesNotRead)
	review.Reviewers = slices.Clone(r.Reviewers)
	for i := range review.Reviewers {
		review.Reviewers[i].Coverage = slices.Clone(review.Reviewers[i].Coverage)
		review.Reviewers[i].Findings = slices.Clone(review.Reviewers[i].Findings)
		review.Reviewers[i].MalformedReplies = slices.Clone(review.Reviewers[i].MalformedReplies)
	}
	return &review
}

func snapshotReviews(history []Review) []Review {
	reviews := slices.Clone(history)
	for i := range reviews {
		reviews[i] = *reviews[i].snapshot()
	}
	return reviews
}

// MatchRevision compares a usable verdict against a newly inspected checkout.
// Callers acting on a verdict must recheck the checkout at the point of use.
func (r *Review) MatchRevision(current RequestRevision) string {
	if !r.hasVerdict() || r.CaptureError != "" {
		return "unverified"
	}

	return current.match(r.Revision)
}

// noteNotVerified records why findings that exist were not sent to a verifier.
// It is called where a panel settles without starting one.
func (r *Review) noteNotVerified(verificationRequested bool) {
	r.NotVerified = ""
	if len(r.Findings) == 0 {
		return
	}
	switch {
	case !verificationRequested:
		r.NotVerified = "not verified: verification is off"
	case r.Status == reviewIncomplete:
		r.NotVerified = "not verified: the review is incomplete (" + cmp.Or(r.Reason, r.CaptureError) + ")"
	default:
		r.NotVerified = "not verified: every finding is dismissed"
	}
}

func (r *Review) hasVerdict() bool {
	return r != nil && (r.Status == reviewClean || r.Status == reviewFindings || r.Status == cleanAfterVerification)
}

// Report labels even the plain-text reply with the exact revision and links.
func (r Review) Report() string {
	revision := r.Revision.Head
	if revision == "" || r.Revision.Unavailable {
		revision = "unavailable"
	} else if r.Revision.Changes != "" {
		revision += " + changes " + r.Revision.Changes
	}
	links := "Writer " + r.WriterRequestID
	if strings.HasPrefix(r.WriterRequestID, jointScopePrefix) {
		links = "Combined review scope " + r.WriterRequestID
	}
	if len(r.Reviewers) == 0 && r.ReviewerRequestID != "" {
		links += " · Reviewer " + r.ReviewerRequestID + " · focus general"
	}
	lines := []string{"Independent review · " + r.Status, "Reviewed revision " + revision, links}
	if v := r.Verification; v != nil {
		lines = append(lines, strings.TrimSpace("Finding verification · "+v.Status+" "+v.RequestID))
		if v.Reason != "" {
			lines = append(lines, v.Reason)
		}
		for _, reply := range v.MalformedReplies {
			lines = append(lines, "The verifier wrote:", reply)
		}
	}
	if r.CaptureError != "" {
		lines = append(lines, r.CaptureError)
	}
	if r.NotVerified != "" {
		lines = append(lines, r.NotVerified)
	}
	for _, file := range r.BinaryFilesNotRead {
		lines = append(lines, file.Report())
	}

	for _, member := range r.Reviewers {
		lines = append(lines, fmt.Sprintf("Reviewer %s · %s · model %s · focus %s · %s", member.RequestID, member.Runtime, cmp.Or(member.Model, "default"), member.Focus, member.Status))
		if member.Reason != "" && member.Reason != r.CaptureError {
			lines = append(lines, member.Reason)
		}
		for _, reply := range member.MalformedReplies {
			lines = append(lines, "The reviewer wrote:", reply)
		}
		lines = r.appendFindings(lines, member.Findings)
	}
	if len(r.Reviewers) == 0 {
		if reason := r.Reason; reason != "" {
			lines = append(lines, reason)
		}
		lines = r.appendFindings(lines, r.Findings)
	}
	return strings.Join(append(lines, r.CoverageLines()...), "\n")
}

func (r Review) appendFindings(lines []string, findings []ReviewFinding) []string {
	for _, finding := range findings {
		location := finding.File
		if finding.Line > 0 {
			location += fmt.Sprintf(":%d", finding.Line)
		}
		lines = append(lines, strings.TrimSpace(location+" "+finding.Message))
		if finding.Verification != "" {
			lines = append(lines, finding.Verification+" · "+finding.VerificationReason)
		}
		if dismissal, ok := r.Dismissal(finding.ID); ok {
			lines = append(lines, "dismissed by "+dismissal.Dismisser()+" · "+dismissal.Reason)
		}
	}
	return lines
}

func (s *Service) writeReviewSnapshot(ctx context.Context, w Worker, snapshot *reviewSnapshot) (writeErr error) {
	manifest := *snapshot
	manifest.Untracked = slices.Clone(snapshot.Untracked)
	path := s.reviewDirectory(w.ID)
	if err := os.Mkdir(path, 0700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(path, ".owned-by-"+w.ID), nil, 0600); err != nil {
		return errors.Join(err, os.Remove(path))
	}

	if _, err := gitOutput(ctx, path, "init", "--quiet", "--template="); err != nil {
		return err
	}

	indexFile, err := os.OpenFile(filepath.Join(path, snapshotIndexName), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { writeErr = errors.Join(writeErr, indexFile.Close()) }()
	indexBuffer := bufio.NewWriter(indexFile)
	index := snapshotIndex{directory: path, encoder: json.NewEncoder(indexBuffer)}
	index.encoder.SetEscapeHTML(false)

	// Use generated names so a writer-controlled file can never become a
	// Git config, runtime instruction, symlink or executable in the snapshot.
	for _, patch := range []struct {
		name    string
		changes *ChangeSet
	}{
		{"committed.patch", &manifest.Changes.Committed},
		{"staged.patch", &manifest.Changes.Staged},
		{"unstaged.patch", &manifest.Changes.Unstaged},
	} {
		if err := index.writeFile(ctx, patch.name, patch.changes.Patch, ""); err != nil {
			return err
		}
		patch.changes.Patch = ""
	}
	for i := range manifest.Untracked {
		if err := ctx.Err(); err != nil {
			return err
		}
		file := &manifest.Untracked[i]
		file.SnapshotFile = fmt.Sprintf("untracked-%d", i+1)
		if err := index.writeFile(ctx, file.SnapshotFile, file.Content, file.Path); err != nil {
			return err
		}
		file.Content = ""
	}
	for file, text := range snapshot.support {
		if err := os.WriteFile(filepath.Join(path, file), []byte(text), 0600); err != nil {
			return err
		}
	}
	if err := indexBuffer.Flush(); err != nil {
		return err
	}
	if snapshot.Diff != nil {
		if err := os.WriteFile(filepath.Join(path, "commits.txt"), []byte(snapshot.CommitLog), 0600); err != nil {
			return err
		}
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(path, "changes.json"), data, 0600)
}

func (s *Service) removeReviewSnapshot(w Worker) {
	if w.ReviewOf == "" {
		return
	}
	// A failed Mkdir can mean an unrelated directory already existed.
	// Never remove a path taken from the writer or a repository record.
	path := s.reviewDirectory(w.ID)
	marker, err := os.Lstat(filepath.Join(path, ".owned-by-"+w.ID))
	if err != nil || !marker.Mode().IsRegular() {
		return
	}
	if err := os.RemoveAll(path); err != nil {
		log.Printf("remove snapshot for %s: %v", w.ID, err)
	}
}

// stripVerdictFence removes one surrounding Markdown code fence, with or
// without a json tag, and the whitespace around it. Anything else, including
// text before or after the fence, is left for the strict decoder to reject.
func stripVerdictFence(reply string) string {
	text := strings.TrimSpace(reply)
	if !strings.HasPrefix(text, "```") || !strings.HasSuffix(text, "```") || len(text) < 6 {
		return reply
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(text, "```"), "```")
	if strings.Contains(inner, "```") {
		return reply
	}
	tag, body, found := strings.Cut(inner, "\n")
	if !found || (strings.TrimSpace(tag) != "" && !strings.EqualFold(strings.TrimSpace(tag), "json")) {
		return reply
	}
	return body
}

// recordReviewerOutcome reads the verdict of a finished reviewer or verifier.
// malformed is its first reply when the service had to ask again.
func (r *Request) recordReviewerOutcome(w Worker, ctx context.Context, malformed string) {
	if r.Review.verifies(r.RequestID) {
		r.Review = r.Review.snapshot()
		r.Review.readVerification(*r, ctx)
		v := r.Review.Verification
		v.Model = cmp.Or(w.EffectiveModel, v.Model)
		if malformed != "" && v.Status == reviewIncomplete {
			v.MalformedReplies = append([]string{malformed}, v.MalformedReplies...)
		}
		return
	}
	review := reviewOutcome(*r, ctx)
	member := &review.Reviewers[0]
	member.Model = cmp.Or(w.EffectiveModel, member.Model)
	if malformed != "" && review.Status == reviewIncomplete && (member.Reason == "" || isMalformedVerdict(member.Reason) || r.Status != completed) {
		member.MalformedReplies = append([]string{malformed}, member.MalformedReplies...)
	}
	r.Review = review
}

func reviewOutcome(request Request, ctx context.Context) *Review {
	review := request.Review.snapshot()
	review.readVerdict(request, ctx)
	review.sourceText = nil
	if len(review.Reviewers) == 1 {
		member := &review.Reviewers[0]
		member.Status, member.Findings = review.Status, review.Findings
		member.Reason = review.Reason
		if review.Status == reviewIncomplete {
			member.Reason = cmp.Or(review.Reason, review.CaptureError)
		}
		if isMalformedVerdict(review.Reason) {
			member.MalformedReplies = []string{malformedReplyExcerpt(request.Reply)}
		}
	}
	return review
}

const malformedVerdict = "Malformed reviewer verdict: "

func isMalformedVerdict(reason string) bool { return strings.HasPrefix(reason, malformedVerdict) }

// malformedReplyLimit bounds the text kept of a reply without a verdict.
const malformedReplyLimit = 8 << 10

func malformedReplyExcerpt(reply string) string {
	reply = strings.TrimSpace(reply)
	if reply == "" {
		return "(no text)"
	}
	if len(reply) <= malformedReplyLimit {
		return reply
	}
	return strings.ToValidUTF8(reply[:malformedReplyLimit], "") + "\n[cut]"
}

// lacksVerdict reports whether a completed reviewer or verifier sent a reply
// the service cannot read as its verdict.
func (r Request) lacksVerdict(reply string) bool {
	if r.Review == nil {
		return false
	}
	r.Status, r.Error, r.Reply = completed, "", reply
	if r.Review.verifies(r.RequestID) {
		_, err := verificationDecisions(verdictText(reply), r.Review.Findings)
		return err != nil && !errors.Is(err, errDuplicateField)
	}
	return isMalformedVerdict(reviewOutcome(r, nil).Reason)
}

// verdictAgainTask asks a reviewer or a verifier for its verdict once more.
const verdictAgainTask = "Better Orchestrator could not read your last reply as the verdict. " +
	"Send the verdict you reached as exactly one JSON object in the form the task describes: " +
	"no text before or after it, no Markdown and no further fields. Do not review again, " +
	"unless this conversation holds no review of yours: then do the task first. The task was:\n\n"

// verdictText is the part of a reply that has to be the verdict.
func verdictText(reply string) string {
	return stripVerdictFence(worker.WithoutRefusalNotes(reply))
}

func (review *Review) readVerdict(request Request, ctx context.Context) {
	review.Status = reviewIncomplete
	switch {
	case ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		review.Reason = "The independent review timed out."
	case request.Status != completed || request.Error != "":
		review.Reason = strings.TrimSpace(request.Status + " " + request.Error)
	default:
		var result struct {
			Snapshot string        `json:"snapshot"`
			Coverage []ReviewClaim `json:"coverage"`
			Verdict  string        `json:"verdict"`
			Reason   string        `json:"reason"`
			Findings []struct {
				File    string `json:"file"`
				Line    int    `json:"line"`
				Message string `json:"message"`
			} `json:"findings"`
		}
		reply := verdictText(request.Reply)
		if errors.Is(checkJSONFields(json.NewDecoder(strings.NewReader(reply)), false), errDuplicateField) {
			// Contradictory claims are incomplete evidence, not a request
			// to spend another turn reformatting the verdict.
			review.Reason = "Review contains a duplicate JSON field."
			break
		}
		decoder := json.NewDecoder(strings.NewReader(reply))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&result); err != nil || decoder.Decode(new(any)) != io.EOF {
			review.Reason = malformedVerdict + "expected one JSON object."
			break
		}

		var findings []ReviewFinding
		for _, finding := range result.Findings {
			if strings.TrimSpace(finding.Message) == "" || finding.Line < 0 || (finding.Line > 0 && strings.TrimSpace(finding.File) == "") {
				review.Reason = malformedVerdict + "invalid finding."
				return
			}
			id := fmt.Sprintf("%s-%d", request.RequestID, len(findings)+1)
			findings = append(findings, ReviewFinding{ID: id, ReviewerRequestID: request.RequestID, File: finding.File, Line: finding.Line, Message: finding.Message})
		}
		switch {
		case result.Verdict == reviewClean && len(result.Findings) == 0 && result.Reason == "":
			if review.CaptureError == "" {
				review.Status = reviewClean
			}
		case result.Verdict == reviewFindings && len(result.Findings) > 0:
			review.Findings = findings
			if review.CaptureError == "" {
				review.Status = reviewFindings
			}
		case result.Verdict == reviewIncomplete && strings.TrimSpace(result.Reason) != "":
			review.Reason = result.Reason
			review.Findings = findings
		default:
			review.Reason = malformedVerdict + "expected clean, findings, or incomplete with a reason."
		}
		if review.Snapshot != "" && len(review.Reviewers) == 1 && !isMalformedVerdict(review.Reason) {
			if problem := review.checkCoverage(result.Snapshot, result.Coverage); problem != "" && review.Status != reviewIncomplete {
				review.Status, review.Reason = reviewIncomplete, problem
			}
		}
	}
}

func (r *Review) verificationTask(originalTask string) (string, error) {
	findings, err := json.Marshal(r.Findings)
	if err != nil {
		return "", err
	}
	return "Try to refute each finding against the reviewed snapshot. " +
		snapshotNavigation +
		"The manifest lists changed binary files by path, size and type. Their contents are unavailable. " +
		"Confirm a finding only if the problem is real and applies to this code. Reply with exactly one JSON object. " +
		"Its findings array must contain one entry per supplied id, with status (confirmed or refuted) and a one-line reason.\n\nOriginal task:\n" +
		originalTask + "\n\nFindings:\n" + string(findings), nil
}

type findingDecision struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

func verificationDecisions(reply string, findings []ReviewFinding) (map[string]findingDecision, error) {
	if errors.Is(checkJSONFields(json.NewDecoder(strings.NewReader(reply)), false), errDuplicateField) {
		return nil, errDuplicateField
	}
	var result struct {
		Findings []findingDecision `json:"findings"`
	}
	decoder := json.NewDecoder(strings.NewReader(reply))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&result); err != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("malformed verifier reply: expected one JSON object")
	}
	decisions := make(map[string]findingDecision, len(result.Findings))
	for _, entry := range result.Findings {
		entry.Reason = strings.TrimSpace(entry.Reason)
		if entry.Status != "confirmed" && entry.Status != "refuted" || entry.Reason == "" || strings.ContainsAny(entry.Reason, "\r\n") {
			return nil, fmt.Errorf("invalid verification status or reason for %q", entry.ID)
		}
		if _, exists := decisions[entry.ID]; exists {
			return nil, fmt.Errorf("duplicate finding ID %q", entry.ID)
		}
		decisions[entry.ID] = entry
	}
	for _, finding := range findings {
		if _, ok := decisions[finding.ID]; !ok {
			return nil, fmt.Errorf("missing finding ID %q", finding.ID)
		}
	}
	if len(decisions) != len(findings) {
		return nil, errors.New("unknown finding ID in verifier reply")
	}
	return decisions, nil
}

func (r *Review) readVerification(request Request, ctx context.Context) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		r.verificationIncomplete("The verifier timed out.")
		return
	}
	if request.Status != completed || request.Error != "" {
		r.verificationIncomplete(strings.TrimSpace(request.Status + " " + request.Error))
		return
	}
	decisions, err := verificationDecisions(verdictText(request.Reply), r.Findings)
	if err != nil {
		r.verificationIncomplete(err.Error())
		r.Verification.MalformedReplies = []string{malformedReplyExcerpt(request.Reply)}
		return
	}

	completePanel := r.CaptureError == ""
	for i := range r.Reviewers {
		member := &r.Reviewers[i]
		if member.Status != reviewFindings && member.Status != reviewClean {
			completePanel = false
		}
		for i := range member.Findings {
			finding := &member.Findings[i]
			entry := decisions[finding.ID]
			finding.Verification, finding.VerificationReason = entry.Status, entry.Reason
		}
	}
	r.summarize()
	r.Verification.Status = completed
	if completePanel && r.allFindingsRefuted() {
		r.Status = cleanAfterVerification
	}
}

func (r *Review) allFindingsRefuted() bool {
	return len(r.Findings) > 0 && !slices.ContainsFunc(r.Findings, func(f ReviewFinding) bool {
		return f.Verification != "refuted"
	})
}

// restoreReviews finishes the reviews recovery interrupted. A writer whose
// reviews cannot be restored is set aside like any inconsistent worker.
func (s *Service) restoreReviews() {
	for _, writer := range s.workers {
		if s.setAside[writer.worker.ID] {
			continue
		}
		if err := s.restoreWriterReviews(writer.worker); err != nil {
			s.setWorkerAside(writer, err)
		}
	}
}

func (s *Service) restoreWriterReviews(writer Worker) error {
	for _, id := range writer.RequestIDs {
		// A joint reviewer owns its result. Its synthetic scope has no
		// parent request whose panel could restore this member.
		if strings.HasPrefix(writer.ReviewOf, jointScopePrefix) {
			member := ReviewerResult{WorkerID: writer.ID, RequestID: id}
			if err := s.restoreReviewer(writer.ReviewOf, &member); err != nil {
				return err
			}
			continue
		}
		parent := &s.requests[id].request
		for i := range parent.ReviewHistory {
			if err := s.restoreReview(parent, &parent.ReviewHistory[i]); err != nil {
				return err
			}
		}
		if err := s.restoreReview(parent, parent.Review); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) restoreReview(parent *Request, review *Review) error {
	id := parent.RequestID
	if review == nil || review.WriterRequestID != id {
		return nil
	}

	before := review.snapshot()
	for i := range review.Reviewers {
		if err := s.restoreReviewer(id, &review.Reviewers[i]); err != nil {
			return err
		}
	}
	review.summarize()
	if err := s.restoreVerification(review); err != nil {
		return err
	}
	if reflect.DeepEqual(before, review) {
		return nil
	}
	return s.checkpoint(parent)
}

func (s *requestState) restoreLegacyReviewer(r *Review, options ReviewerOptions, workers map[string]*workerRun) {
	if r == nil || len(r.Reviewers) != 0 || r.ReviewerRequestID == "" {
		return
	}
	w := s.failedStarts[r.ReviewerWorkerID]
	if run := workers[r.ReviewerWorkerID]; run != nil {
		w = run.worker
	}
	spec := ReviewerSpec{Runtime: options.Runtime.orDefault(), Model: options.Model, Effort: options.Effort}
	if w.ID != "" {
		spec = ReviewerSpec{Runtime: w.Runtime.orDefault(), Model: cmp.Or(w.EffectiveModel, w.Model), Effort: w.Effort}
	}
	for i := range r.Findings {
		r.Findings[i].ReviewerRequestID = r.ReviewerRequestID
	}
	r.Reviewers = []ReviewerResult{{Runtime: spec.Runtime, Model: spec.Model, Effort: spec.Effort, Focus: "general", RequestID: r.ReviewerRequestID, WorkerID: r.ReviewerWorkerID,
		Status: r.Status, Reason: cmp.Or(r.Reason, r.CaptureError), Findings: r.Findings}}
}

// reviewerLinkError checks the link between a writer's review member and the
// reviewer's own request, without changing either.
func (s *Service) reviewerLinkError(writerID string, member ReviewerResult) error {
	child := s.requests[member.RequestID]
	if child == nil {
		return nil
	}

	r := child.request
	if r.Review == nil || r.Review.WriterRequestID != writerID || r.Review.ReviewerRequestID != r.RequestID ||
		r.Review.ReviewerWorkerID != r.WorkerID || member.WorkerID != r.WorkerID {
		return fmt.Errorf("invalid independent review link for %s", writerID)
	}
	w := s.failedStarts[r.WorkerID]
	if run, err := s.workerLocked(r.WorkerID); err == nil {
		w = run.worker
	}
	if w.ReviewOf != writerID || w.Role != readOnly {
		return fmt.Errorf("invalid reviewer for %s", writerID)
	}
	if len(r.Review.Reviewers) != 1 || r.Review.Reviewers[0].RequestID != r.RequestID || r.Review.Reviewers[0].WorkerID != r.WorkerID {
		return fmt.Errorf("invalid reviewer entry for %s", r.RequestID)
	}
	return nil
}

func (s *Service) restoreReviewer(writerID string, member *ReviewerResult) error {
	child := s.requests[member.RequestID]
	if child == nil {
		if member.Status == reviewPending {
			member.Status, member.Reason = reviewIncomplete, "Review startup was interrupted."
		}
		return nil
	}
	if err := s.reviewerLinkError(writerID, *member); err != nil {
		return err
	}

	r := &child.request
	// A reviewer that was set aside keeps its records and its snapshot.
	if s.setAside[r.WorkerID] {
		return nil
	}
	w := s.failedStarts[r.WorkerID]
	closed := false
	if run, err := s.workerLocked(r.WorkerID); err == nil {
		closed = s.closeRecoveredWorker(&run.worker)
		w = run.worker
	}
	if !s.historyCheck {
		s.removeReviewSnapshot(w)
	}

	before := r.Review.snapshot()
	if r.Review.Status == reviewPending {
		r.Review = reviewOutcome(*r, nil)
	}
	*member = r.Review.Reviewers[0]
	if !closed && reflect.DeepEqual(before, r.Review) {
		return nil
	}
	return s.writeRecord(w, *r)
}
