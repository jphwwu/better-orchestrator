package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/processgroup"
	"golang.org/x/sys/unix"
)

const (
	offlineSoakDuration = "BO_OFFLINE_WRITER_SOAK_DURATION"
	offlineSoakBudget   = "BO_OFFLINE_WRITER_SOAK_MAX_MIB"
	offlineSoakTarget   = 8 * time.Hour
	offlineSoakCadence  = 30 * time.Second
	offlineSoakCheck    = "test -s shared.txt"
)

// The smoke uses the same held turns, Git and delivery oracles, and cleanup
// as the soak. Seatbelt is required only for the mixed-runtime variant.
func TestOfflineWriterSoakSmoke(t *testing.T) {
	t.Run("codex", func(t *testing.T) {
		runOfflineSoakRound(t, true, []int{1}, 0, 0)
	})
	t.Run("mixed", func(t *testing.T) {
		if runtime.GOOS != "darwin" {
			t.Skip("fake Copilot CLI writers require Seatbelt")
		}
		runOfflineSoakRound(t, true, []int{2}, 0, 0)
	})
}

// Specify a duration and a separately approved scratch-space cap to opt in.
// The duration is split evenly over both repository layouts and four levels
// in each layout. A successful offline run does not establish native evidence.
func TestOfflineWriterSoak(t *testing.T) {
	value := os.Getenv(offlineSoakDuration)
	if value == "" {
		t.Skipf("set %s and %s to opt in", offlineSoakDuration, offlineSoakBudget)
	}
	t.Log("Native eight-hour acceptance: not demonstrated by offline fixtures.")
	duration, err := time.ParseDuration(value)
	if err != nil || duration <= 0 || duration > offlineSoakTarget {
		t.Fatalf("%s must be a positive duration up to %s, got %q", offlineSoakDuration, offlineSoakTarget, value)
	}
	if deadline, ok := t.Deadline(); ok && time.Until(deadline) <= duration {
		t.Skipf("offline soak not demonstrated: test deadline leaves less than the requested %s", duration)
	}
	mib, err := strconv.ParseUint(os.Getenv(offlineSoakBudget), 10, 43)
	if err != nil || mib == 0 || runtime.GOOS != "darwin" {
		t.Skipf("offline soak not demonstrated: requires a positive %s and macOS Seatbelt", offlineSoakBudget)
	}
	budget := mib << 20
	levels := []int{1, 2, 4, 8}
	var elapsed time.Duration
	for _, sameRepo := range []bool{true, false} {
		name := "separate"
		if sameRepo {
			name = "shared"
		}
		var measured time.Duration
		if !t.Run(name, func(t *testing.T) {
			measured = runOfflineSoakRound(t, sameRepo, levels, duration/8, budget)
		}) {
			return
		}
		if measured == 0 { // The subtest lacked capacity.
			t.Skip("offline soak not demonstrated: a repository round did not run")
		}
		elapsed += measured
	}
	if duration < offlineSoakTarget || elapsed < offlineSoakTarget {
		t.Skipf("offline soak incomplete: requested %s, observed %s across both layouts", duration, elapsed)
	}
	t.Logf("Offline soak completed across both layouts in %s", elapsed)
}

type soakWriter struct {
	owner             int
	runtime, repo     string
	start, checkpoint testReceipt
	checkpointArgs    []string
	tree              core.Worktree
	head, contents    string
}

type offlineSoak struct {
	h         *harness
	owners    [2]*harness
	log       string
	root      string
	budget    uint64
	ids       map[string]bool
	acks      map[string]bool
	confirmed map[string]bool
}

func runOfflineSoakRound(t *testing.T, sameRepo bool, levels []int, dwell time.Duration, budget uint64) time.Duration {
	t.Helper()
	capacity(t, "/tmp", budget)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("LC_ALL", "C")
	t.Setenv("COPILOT_HOME", filepath.Join(home, "copilot-config"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_COUNT", "0")
	t.Setenv("GIT_TEMPLATE_DIR", t.TempDir())
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_CONFIG_PARAMETERS"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("BETTER_ORCHESTRATOR_CLAUDE_CODE", "/nonexistent/claude")
	t.Setenv("BETTER_ORCHESTRATOR_OPENCODE", "/nonexistent/opencode")
	if dwell > 0 {
		// The lifetime is part of the opted-in workload. Each CLI operation
		// and each checkpoint still gets the ordinary fixture deadline.
		longHarness(t, time.Duration(len(levels))*dwell)
	}
	var log string
	if slices.Max(levels) > 1 {
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		copilottest.Install(t, executable)
		log = filepath.Join(home, "copilot.log")
		copilottest.Set(t, copilottest.LogVariable, log)
	}
	h := newSessionFixture(t)
	run := &offlineSoak{
		h: h, owners: [2]*harness{inClaudeConversation(h, deliveryOwnerSession), inCodexThread(h, deliveryOtherSession)},
		log: log, root: filepath.Dir(h.stateDir), budget: budget,
		ids: make(map[string]bool), acks: make(map[string]bool), confirmed: make(map[string]bool),
	}
	// The product retains committed worktrees on close. The fixture owns its
	// root and removes it afterwards. Copilot can leave their parents sealed.
	t.Cleanup(func() {
		parents, _ := filepath.Glob(filepath.Join(h.stateDir, "worktrees", "*"))
		for _, path := range parents {
			if err := os.Chmod(path, 0o700); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Error(err)
			}
		}
	})
	start := time.Now()
	if log != "" {
		run.copilotFaults()
	}
	for _, count := range levels {
		run.measure()
		writers := run.writers(sameRepo, count)
		phaseStart := time.Now()
		for cycle := 1; ; cycle++ {
			run.measure()
			run.checkpoint(writers, cycle)
			if cycle == 1 && sameRepo && count > 1 {
				run.conflict(writers)
			}
			if cycle >= 2 && time.Since(phaseStart) >= dwell {
				break
			}
			if cycle >= 2 {
				select {
				case <-time.After(min(offlineSoakCadence, dwell-time.Since(phaseStart))):
				case <-h.context.Done():
					t.Fatal("offline soak interrupted before the phase completed")
				}
			}
		}
		run.close(writers)
		run.measure()
		t.Logf("offline checkpoint series: shared_repo=%t, writers=%d, elapsed=%s, confirmed results=%d",
			sameRepo, count, time.Since(phaseStart), len(run.confirmed))
	}
	return time.Since(start)
}

func capacity(t *testing.T, path string, budget uint64) {
	t.Helper()
	if budget == 0 {
		return
	}
	var stats unix.Statfs_t
	if err := unix.Statfs(path, &stats); err != nil {
		t.Fatalf("read scratch capacity: %v", err)
	}
	if uint64(stats.Bavail)*uint64(stats.Bsize) < budget {
		t.Skipf("offline soak not demonstrated: less than %d bytes free at %s", budget, path)
	}
}

func (s *offlineSoak) measure() {
	t := s.h.t
	t.Helper()
	if s.budget == 0 {
		return
	}
	var bytes uint64
	for _, root := range []string{s.root, s.h.home()} {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if errors.Is(err, os.ErrNotExist) {
				return nil // A transient state file was already removed.
			}
			if err != nil || !entry.Type().IsRegular() {
				return err
			}
			info, err := entry.Info()
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			bytes += uint64(info.Size())
			return nil
		})
		if err != nil {
			t.Fatalf("measure scratch use: %v", err)
		}
		capacity(t, root, s.budget-min(bytes, s.budget))
	}
	if bytes >= s.budget {
		t.Skipf("offline soak incomplete: scratch use %d bytes reached cap %d", bytes, s.budget)
	}
	t.Logf("offline scratch: %d / %d bytes", bytes, s.budget)
}

func (s *offlineSoak) writers(sameRepo bool, count int) []soakWriter {
	h := s.h
	writers := make([]soakWriter, count)
	for i := range writers {
		w := &writers[i]
		w.owner, w.runtime, w.contents = i%2, "codex", "main"
		if i%2 == 1 {
			w.runtime = "copilot"
		}
		if sameRepo && i > 0 {
			w.repo, w.head = writers[0].repo, writers[0].head
			continue
		}
		w.repo = filepath.Join(s.root, fmt.Sprintf("repo-%d-%d", count, i))
		if err := os.Mkdir(w.repo, 0o700); err != nil {
			h.t.Fatal(err)
		}
		gitInCheckout(h, w.repo, "init", "--quiet")
		gitInCheckout(h, w.repo, "config", "user.name", "Offline fixture")
		gitInCheckout(h, w.repo, "config", "user.email", "fixture@example.invalid")
		gitInCheckout(h, w.repo, "config", "core.hooksPath", os.DevNull)
		if err := os.WriteFile(filepath.Join(w.repo, ".gitignore"), []byte(".soak-*\n"), 0o600); err != nil {
			h.t.Fatal(err)
		}
		gitInCheckout(h, w.repo, "add", ".gitignore")
		repo := *h
		repo.repo = w.repo
		w.head = commitInitialFile(&repo)
	}
	return writers
}

func (s *offlineSoak) checkpoint(writers []soakWriter, cycle int) {
	t := s.h.t
	t.Helper()
	ctx, cancel := context.WithTimeout(s.h.context, 90*time.Second)
	defer cancel()
	round := *s
	h := *s.h
	h.context = ctx
	round.h = &h
	for i, owner := range s.owners {
		copy := *owner
		copy.context = ctx
		round.owners[i] = &copy
	}
	round.runCheckpoint(writers, cycle)
}

func (s *offlineSoak) runCheckpoint(writers []soakWriter, cycle int) {
	t := s.h.t
	t.Helper()
	for i := range writers {
		w := &writers[i]
		owner := s.owners[w.owner]
		token := fmt.Sprintf("writer-%d-cycle-%d", i, cycle)
		task := pendingQuestionTask
		if w.runtime == "copilot" {
			// Each writer proves it has entered its turn before the test
			// releases any of them. The deadline bounds a missing release.
			appendToken := "printf ' %s' " + shellPath(token) + " >> shared.txt"
			gate := "touch .soak-ready || exit; i=0; " +
				"while ! test -f .soak-release; do i=$((i + 1)); test \"$i\" -lt 600 || exit 1; sleep 0.1; done; " +
				"rm .soak-ready .soak-release && " + appendToken
			task = copilottest.Steps(
				copilottest.Step{Run: gate},
				copilottest.Step{Git: "git add shared.txt"},
				copilottest.Step{Git: "git commit -m " + shellPath(token)},
			)
		}
		if cycle == 1 {
			args := []string{"start", "--repo", w.repo, "--role", "writing", "--runtime", w.runtime, "--task", task,
				"--submission-id", fmt.Sprintf("phase-%d-%s", len(writers), token)}
			if runtime.GOOS == "darwin" {
				args = append(args, "--check", offlineSoakCheck)
			}
			if w.runtime == "copilot" {
				args = append(args, "--model", "gpt-6.2-sol")
			}
			w.checkpointArgs = args
			w.start = cliJSON[testReceipt](owner, w.checkpointArgs...)
			w.checkpoint = w.start
		} else {
			w.checkpointArgs = []string{"submit", "--worker", w.start.WorkerID, "--task", task, "--submission-id", w.start.WorkerID + "-" + token}
			w.checkpoint = cliJSON[testReceipt](owner, w.checkpointArgs...)
		}
		s.record(w, w.checkpoint)
	}
	for i := range writers {
		w := &writers[i]
		owner := s.owners[w.owner]
		pollUntil(t, func() bool {
			status := cliJSON[core.CoordinatorRequest](owner, "status", w.checkpoint.RequestID)
			if status.Worktree != nil {
				w.tree = *status.Worktree
			}
			if status.AckID != "" || core.RequestFinished(status.Status) {
				t.Fatalf("checkpoint ended before release or inspection issued ack: %+v", status)
			}
			if status.Status != "working" || w.tree.Path == "" {
				return false
			}
			if w.runtime == "codex" {
				return len(status.Questions) == 1 && status.Questions[0].State == "pending"
			}
			_, err := os.Stat(filepath.Join(w.tree.Path, ".soak-ready"))
			return err == nil
		})
		s.checkWorktree(w)
	}
	s.checkOwners(writers)
	for i := range writers {
		w := &writers[i]
		token := fmt.Sprintf("writer-%d-cycle-%d", i, cycle)
		if w.runtime == "codex" {
			// The scripted App Server cannot commit. This real commit is
			// a fixture checkpoint made while the worker waits for an answer.
			file := filepath.Join(w.tree.Path, "shared.txt")
			if err := os.WriteFile(file, []byte(readFile(t, file)+" "+token), 0o600); err != nil {
				t.Fatal(err)
			}
			gitInCheckout(s.h, w.tree.Path, "add", "shared.txt")
			gitInCheckout(s.h, w.tree.Path, "commit", "-m", token)
			cliJSON[struct{}](s.owners[w.owner], "answer", w.checkpoint.RequestID, "--text", "Plain text")
		} else if err := os.WriteFile(filepath.Join(w.tree.Path, ".soak-release"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		w.contents += " " + token
	}
	for i := range writers {
		w := &writers[i]
		result := s.deliver(w, w.checkpoint, "completed", cycle == 1)
		if got := cliJSON[testReceipt](s.owners[w.owner], w.checkpointArgs...); got != w.checkpoint {
			t.Fatalf("replayed submission = %+v, want %+v", got, w.checkpoint)
		}
		want := fmt.Sprintf("writer-%d-cycle-%d", i, cycle)
		head := s.verifyCommit(w, want)
		if runtime.GOOS == "darwin" && (result.Check == nil || result.Check.Status != "passed" ||
			result.Check.Revision.Head != head || len(result.Check.Commands) != 1 || result.Check.Commands[0].ExitCode != 0 ||
			result.Check.Commands[0].Command != offlineSoakCheck) {
			t.Fatalf("checkpoint %s did not pass its real check at %s: %+v", w.checkpoint.RequestID, head, result.Check)
		}
		if result.Revision.Head != w.head || result.FinishedRevision.Head != head || result.Commits == nil ||
			*result.Commits != 1 || result.Uncommitted == nil || *result.Uncommitted {
			t.Fatalf("checkpoint %s reported the wrong revision or outcome: %+v", w.checkpoint.RequestID, result)
		}
		if w.runtime == "copilot" {
			requireSoakCost(t, result, core.CostMeasured, copilottest.Usage["totalTokens"])
		} else if result.Reply != "Received: Plain text" {
			t.Fatalf("checkpoint %s lost its question answer: %q", w.checkpoint.RequestID, result.Reply)
		}
		w.head = head
	}
	if cycle == 1 {
		s.exerciseRecovery(&writers[0])
	}
}

func (s *offlineSoak) checkWorktree(w *soakWriter) {
	t := s.h.t
	t.Helper()
	root, err := filepath.EvalSymlinks(s.h.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	path, err := filepath.EvalSymlinks(w.tree.Path)
	if err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(filepath.Join(root, "worktrees"), path)
	if err != nil || relative == "." || !filepath.IsLocal(relative) {
		t.Fatalf("worker worktree escaped the fixture: %q, %v", path, err)
	}
	common := gitInCheckout(s.h, w.repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if got := gitInCheckout(s.h, path, "rev-parse", "--path-format=absolute", "--git-common-dir"); got != common {
		t.Fatalf("worktree %s belongs to %s, want %s", path, got, common)
	}
}

func (s *offlineSoak) checkOwners(writers []soakWriter) {
	t := s.h.t
	t.Helper()
	var expected [2][]string
	paths := make(map[string]bool)
	for _, w := range writers {
		if paths[w.tree.Path] {
			t.Fatalf("two writers share worktree %q", w.tree.Path)
		}
		paths[w.tree.Path] = true
		expected[w.owner] = append(expected[w.owner], w.start.WorkerID)
	}
	for i, owner := range s.owners {
		got := workerIDs(cliJSON[core.WorkerList](owner, "list"))
		slices.Sort(expected[i])
		slices.Sort(got)
		if !slices.Equal(got, expected[i]) {
			t.Fatalf("owner %d got workers %v, want %v", i, got, expected[i])
		}
	}
}

func (s *offlineSoak) verifyCommit(w *soakWriter, subject string) string {
	h := s.h
	head := gitInCheckout(h, w.tree.Path, "rev-parse", "HEAD")
	if gitInCheckout(h, w.tree.Path, "rev-list", "--parents", "-1", head) != head+" "+w.head ||
		gitInCheckout(h, w.tree.Path, "log", "-1", "--format=%s", head) != subject ||
		gitInCheckout(h, w.tree.Path, "diff-tree", "--no-commit-id", "--name-only", "-r", head) != "shared.txt" ||
		gitInCheckout(h, w.tree.Path, "show", head+":shared.txt") != w.contents ||
		readFile(h.t, filepath.Join(w.tree.Path, "shared.txt")) != w.contents ||
		gitInCheckout(h, w.tree.Path, "status", "--porcelain") != "" {
		h.t.Fatalf("unexpected Git state for %s at %s; want one clean commit on %s with %q", w.checkpoint.RequestID, head, w.head, w.contents)
	}
	return head
}

func (s *offlineSoak) submit(w *soakWriter, task, id string) testReceipt {
	return cliJSON[testReceipt](s.owners[w.owner], "submit", "--worker", w.start.WorkerID, "--task", task, "--submission-id", id)
}

func (s *offlineSoak) record(w *soakWriter, receipt testReceipt) {
	s.h.t.Helper()
	if receipt.WorkerID == "" || receipt.WorkerID != w.start.WorkerID || receipt.RequestID == "" ||
		receipt.Runtime != w.runtime || s.ids[receipt.RequestID] {
		s.h.t.Fatalf("invalid or duplicate receipt: %+v", receipt)
	}
	s.ids[receipt.RequestID] = true
}

// Inspect first, then target only the owner for delivery. The persisted
// delivery bit is an independent oracle across the CLI process boundaries.
func (s *offlineSoak) deliver(w *soakWriter, receipt testReceipt, want string, replay bool) core.CoordinatorRequest {
	t := s.h.t
	t.Helper()
	owner, other := s.owners[w.owner], s.owners[1-w.owner]
	pollUntil(t, func() bool {
		status := cliJSON[core.CoordinatorRequest](other, "status", receipt.RequestID)
		if status.AckID != "" || status.RequestID != receipt.RequestID || status.Runtime != core.Runtime(w.runtime) {
			t.Fatalf("inspection returned incorrect identity or ack: %+v", status)
		}
		return core.RequestFinished(status.Status)
	})
	s.deliveryRecord(receipt, false)
	if replay {
		// Both coordinators independently inspect the other's committed
		// revision when the phase includes both owners.
		changes := cliJSON[core.RequestChanges](other, "changes", receipt.RequestID)
		head := gitInCheckout(s.h, w.tree.Path, "rev-parse", "HEAD")
		if changes.RequestID != receipt.RequestID || changes.WorkerID != receipt.WorkerID ||
			changes.FinishedRevision.Head != head || changes.Worktree.Revision.Head != head {
			t.Fatalf("cross-owner inspection disagrees with Git at %s: %+v", head, changes)
		}
		s.deliveryRecord(receipt, false)
		loseTargetedDelivery(t, owner, "wait", receipt.RequestID)
		s.deliveryRecord(receipt, false)
	}
	got := cliJSON[core.CoordinatorRequest](owner, "wait", receipt.RequestID)
	if got.Status != want || got.RequestID != receipt.RequestID || got.WorkerID != receipt.WorkerID ||
		got.AckID == "" || s.acks[got.AckID] {
		t.Fatalf("delivery for %s want %s: %+v", receipt.RequestID, want, got)
	}
	s.acks[got.AckID] = true
	s.deliveryRecord(receipt, false)
	if replay {
		// The first successful reader exits without acknowledging. A new
		// process for the same owner can recover the same delivery.
		again := cliJSON[core.CoordinatorRequest](owner, "wait", receipt.RequestID)
		if again.AckID != got.AckID || again.RequestID != got.RequestID || again.Reply != got.Reply {
			t.Fatalf("unacknowledged result changed on replay: %+v", again)
		}
		if out, err := other.command("ack", got.AckID).CombinedOutput(); err == nil ||
			!strings.Contains(string(out), "never given that ack ID") {
			t.Fatalf("foreign ack returned %q, %v", out, err)
		}
		s.deliveryRecord(receipt, false)
		loseTargetedDelivery(t, owner, "ack", got.AckID)
		s.deliveryRecord(receipt, true)
	}
	s.ack(owner, got.AckID)
	s.deliveryRecord(receipt, true)
	if s.confirmed[receipt.RequestID] {
		t.Fatalf("duplicate confirmed result for %s", receipt.RequestID)
	}
	s.confirmed[receipt.RequestID] = true
	return got
}

func (s *offlineSoak) copilotFaults() {
	t := s.h.t
	t.Helper()
	w := soakWriter{runtime: "copilot", owner: 1}
	owner := s.owners[w.owner]
	commitInitialFile(s.h)
	start := []string{"start", "--repo", s.h.repo, "--runtime", w.runtime, "--model", "gpt-6.2-sol"}
	copilottest.Set(t, copilottest.VersionVariable, "0.0.1")
	w.start = cliJSON[testReceipt](owner, append(slices.Clone(start), "--task", "Reject the unavailable fixture version.")...)
	s.record(&w, w.start)
	if got := s.deliver(&w, w.start, "failed", false); !strings.Contains(got.Error, "reports Copilot CLI 0.0.1") {
		t.Fatalf("invalid fixture installation = %+v", got)
	}
	if list := cliJSON[core.WorkerList](owner, "list"); len(list.Workers) != 0 {
		t.Fatalf("invalid fixture left an active worker: %+v", list)
	}
	copilottest.Set(t, copilottest.VersionVariable, copilottest.Pin)
	open := func(want string, args ...string) core.CoordinatorRequest {
		w.start = cliJSON[testReceipt](owner, append(slices.Clone(start), args...)...)
		s.record(&w, w.start)
		result := s.deliver(&w, w.start, want, false)
		cliJSON[core.CloseResult](owner, "close", w.start.WorkerID, "--wait")
		return result
	}
	const task = "Finish a request with the healthy fixture."
	requireSoakCost(t, open("completed", "--task", task), core.CostMeasured, copilottest.Usage["totalTokens"])
	exhausted := open("failed", "--max-credits", "30", "--task", copilottest.ExhaustCreditsTask)
	if !strings.Contains(exhausted.Error, "Session limit reached") || exhausted.Cost == nil ||
		exhausted.Cost.Credits == nil || !strings.Contains(exhausted.Cost.Summary, "30.04 credits (measured)") {
		t.Fatalf("synthetic cap failure lost its cost or cause: %+v", exhausted)
	}
	// A capped session cannot continue. A new approved fixture session
	// proves that the failure did not make the service unusable.
	requireSoakCost(t, open("completed", "--task", task), core.CostMeasured, copilottest.Usage["totalTokens"])
}

func (s *offlineSoak) ack(owner *harness, id string) {
	s.h.t.Helper()
	if got := cliJSON[core.DeliveryAck](owner, "ack", id); got.AckID != id {
		s.h.t.Fatalf("ack response = %q, want %q", got.AckID, id)
	}
}

func (s *offlineSoak) deliveryRecord(receipt testReceipt, delivered bool) {
	t := s.h.t
	t.Helper()
	var record struct {
		Request   core.Request
		Delivered *bool
	}
	data := readFile(t, filepath.Join(s.h.stateDir, receipt.RequestID+".json"))
	if err := json.Unmarshal([]byte(data), &record); err != nil {
		t.Fatal(err)
	}
	if record.Request.WorkerID != receipt.WorkerID || record.Request.RequestID != receipt.RequestID ||
		record.Delivered == nil || *record.Delivered != delivered {
		t.Fatalf("request %s persisted with wrong identity or delivery; want delivered=%t", receipt.RequestID, delivered)
	}
}

func (s *offlineSoak) exerciseRecovery(w *soakWriter) {
	t := s.h.t
	t.Helper()
	owner := s.owners[w.owner]
	submit := func(task, label string) testReceipt {
		r := s.submit(w, task, w.start.WorkerID+"-"+label)
		s.record(w, r)
		return r
	}
	recoverWithUsage := func(label string) {
		next := submit(usageTask, label)
		requireSoakCost(t, s.deliver(w, next, "completed", false), core.CostMeasured, 200)
	}

	held := submit(pendingQuestionTask, "hold")
	pollUntil(t, func() bool {
		got := cliJSON[core.CoordinatorRequest](owner, "status", held.RequestID)
		return len(got.Questions) == 1 && got.Questions[0].State == "pending"
	})
	queued := submit(usageTask, "queued")
	expired := cliJSON[core.CoordinatorRequest](owner, "wait", queued.RequestID, "--timeout", "1")
	if !expired.WaitTimedOut || expired.Status != "queued" || expired.AckID != "" {
		t.Fatalf("queued request did not time out without delivery: %+v", expired)
	}
	cancel := cliJSON[cancelReceipt](owner, "cancel", w.start.WorkerID)
	if !slices.Equal(cancel.Requests, []string{held.RequestID, queued.RequestID}) {
		t.Fatalf("cancel returned %v, want the held and queued requests", cancel.Requests)
	}
	s.deliver(w, held, "canceled", false)
	s.deliver(w, queued, "canceled", false)
	recoverWithUsage("after-cancel")

	failure := submit(disconnectTask, "disconnect")
	if got := s.deliver(w, failure, "failed", false); !strings.Contains(got.Error, "disconnected") {
		t.Fatalf("fake App Server disconnect lost its cause: %+v", got)
	}
	recoverWithUsage("after-disconnect")

	failure = submit(failedUsageTask, "failed-usage")
	requireSoakCost(t, s.deliver(w, failure, "failed", false), core.CostPartial, 200)
	recoverWithUsage("after-failed-usage")
	if head := gitInCheckout(s.h, w.tree.Path, "rev-parse", "HEAD"); head != w.head ||
		readFile(t, filepath.Join(w.tree.Path, "shared.txt")) != w.contents {
		t.Fatal("cancellation or failure changed the checkpoint")
	}
}

func requireSoakCost(t *testing.T, got core.CoordinatorRequest, state core.CostState, tokens int64) {
	t.Helper()
	if got.Cost == nil || got.Cost.State != state || got.Cost.Tokens == nil || got.Cost.Tokens.TotalTokens != tokens {
		t.Fatalf("request %s cost = %+v, want %s with %d tokens", got.RequestID, got.Cost, state, tokens)
	}
}

func (s *offlineSoak) conflict(writers []soakWriter) {
	t := s.h.t
	t.Helper()
	first, second := writers[0], writers[1]
	// merge-tree computes the real merge without updating either checkout.
	cmd := exec.CommandContext(s.h.context, "git", "-C", first.repo, "merge-tree", "--write-tree", first.head, second.head)
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(output), "CONFLICT (content): Merge conflict in shared.txt") {
		t.Fatalf("expected a content conflict between %s and %s: %v\n%s", first.head, second.head, err, output)
	}
}

func (s *offlineSoak) close(writers []soakWriter) {
	t := s.h.t
	t.Helper()
	for _, w := range writers {
		running := make(map[int]int64)
		if w.runtime == "copilot" {
			for _, pid := range fakeStarts(t, s.log, w.start.WorkerID) {
				birth, err := processgroup.LeaderStart(pid)
				if err != nil {
					t.Fatal(err)
				}
				if birth != 0 {
					running[pid] = birth
				}
			}
			if len(running) == 0 {
				t.Fatalf("no live fake Copilot CLI process recorded for %s", w.start.WorkerID)
			}
		}
		result := cliJSON[core.CloseResult](s.owners[w.owner], "close", w.start.WorkerID, "--wait")
		if result.WorkerID != w.start.WorkerID || result.WorktreeRemoved || result.BranchRemoved || result.WorktreeKept == "" ||
			gitInCheckout(s.h, w.repo, "rev-parse", w.tree.Branch) != w.head ||
			readFile(t, filepath.Join(w.tree.Path, "shared.txt")) != w.contents {
			t.Fatalf("close did not retain the committed branch for %s: %+v", w.start.WorkerID, result)
		}
		if gitInCheckout(s.h, w.repo, "rev-parse", "HEAD") != w.tree.BaseCommit ||
			readFile(t, filepath.Join(w.repo, "shared.txt")) != "main" {
			t.Fatalf("writer %s changed its source checkout", w.start.WorkerID)
		}
		for pid, birth := range running {
			pollUntil(t, func() bool {
				current, err := processgroup.LeaderStart(pid)
				return err == nil && current != birth
			})
		}
		if w.runtime == "copilot" {
			if _, err := os.Stat(filepath.Join(s.h.stateDir, "copilot-home", w.start.WorkerID)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("private Copilot home remains after close: %v", err)
			}
		}
	}
	if workers := cliJSON[core.WorkerList](s.h, "list").Workers; len(workers) != 0 {
		t.Fatalf("workers remain active after close: %+v", workers)
	}
}
