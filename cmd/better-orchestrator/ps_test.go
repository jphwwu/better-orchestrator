package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/muesli/termenv"
)

// psNow is the clock every test of the worker table runs on.
var psNow = time.Date(2026, 12, 7, 22, 0, 0, 0, time.UTC)

func psClock() time.Time { return psNow }

// psSnapshot is one session's workers: a working writer, a ready worker and
// one that waits for an approval.
func psSnapshot() core.Snapshot {
	return core.Snapshot{
		Workers: []core.Worker{
			{ID: "worker_AAAAAAAAAAAA", WorkerIdentity: core.WorkerIdentity{Name: "durations"}, Repository: "/repos/durations",
				Status: "working", Runtime: core.RuntimeCodex, EffectiveModel: "gpt-6.2-sol", RequestIDs: []string{"r1"}},
			{ID: "worker_BBBBBBBBBBBB", WorkerIdentity: core.WorkerIdentity{Name: "net-probe"}, Repository: "/repos/net-probe",
				Status: "ready", Runtime: core.RuntimeOpenCode, EffectiveModel: "go/minimax-m4"},
			{ID: "worker_CCCCCCCCCCCC", WorkerIdentity: core.WorkerIdentity{Name: "review-07"}, Repository: "/repos/review",
				Status: "awaiting approval", RequestIDs: []string{"r2"}},
		},
		Requests: map[string]core.Request{
			"r1": {Receipt: core.Receipt{WorkerID: "worker_AAAAAAAAAAAA", RequestID: "r1"}, Status: "working", StartedAt: psNow.Add(-41 * time.Second)},
			"r2": {Receipt: core.Receipt{WorkerID: "worker_CCCCCCCCCCCC", RequestID: "r2"}, Status: "working", StartedAt: psNow.Add(-2 * time.Minute),
				Approvals: []core.Approval{{ID: "approval", State: "pending", RequestedAt: psNow.Add(-time.Minute)}}},
		},
	}
}

// psRows are the rows of a snapshot's workers.
func psRows(data core.Snapshot) []workerRow {
	rows := make([]workerRow, 0, len(data.Workers))
	for _, worker := range data.Workers {
		rows = append(rows, workerRowFor(data, worker, psNow))
	}

	return rows
}

// psService records every request to a session's user socket.
type psService struct {
	mu       sync.Mutex
	requests []string
}

func (s *psService) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// startPSSession emulates a service that only supports the full snapshot.
func startPSSession(t *testing.T, root, id string, snapshot core.Snapshot) *psService {
	t.Helper()
	return startPSHandler(t, root, id, func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.URL.Path != "/snapshot" {
			http.NotFound(w, request)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(snapshot)
	})
}

func startPSHandler(t *testing.T, root, id string, handler http.HandlerFunc) *psService {
	t.Helper()
	dir := root
	if id != local.SharedSessionID {
		dir = filepath.Join(root, "sessions", id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	path := filepath.Join(dir, "tui.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}

	service := &psService{}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		service.mu.Lock()
		service.requests = append(service.requests, request.Method+" "+request.URL.Path)
		service.mu.Unlock()
		handler(w, request)
	})}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	return service
}

// psStateDirectory points the state directory at an empty private directory
// and returns it.
func psStateDirectory(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ps")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", dir)
	return dir
}

// psRepository creates a Git repository with one commit and returns its path.
func psRepository(t *testing.T, name string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		command := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "initial")
	return dir
}

// psLines is what ps printed, without the last line break.
func psLines(out *bytes.Buffer) []string {
	text := strings.TrimRight(out.String(), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// cellPattern matches one cell of the table: text with single spaces inside,
// set off from the next cell by the padding and the gap.
var cellPattern = regexp.MustCompile(`\S+(?: \S+)*`)

// cellOffsets are the display cells at which the cells of a line start.
func cellOffsets(line string) []int {
	var offsets []int
	for _, match := range cellPattern.FindAllStringIndex(line, -1) {
		offsets = append(offsets, lipgloss.Width(line[:match[0]]))
	}
	return offsets
}

// cellsOf are the cells of a line.
func cellsOf(line string) []string { return cellPattern.FindAllString(line, -1) }

// workerNames are the names in the rows of a table, without its heading and
// the notes that follow it.
func workerNames(out *bytes.Buffer) []string {
	var names []string
	for _, line := range psLines(out) {
		if cells := cellsOf(line); len(cells) == 8 && cells[0] != "SHORT ID" {
			names = append(names, cells[1])
		}
	}
	return names
}

// checkTable asserts what every table of workers has: a heading and one line
// per worker, eight aligned columns, and no line wider than psWidth.
func checkTable(t *testing.T, lines []string, workers int) {
	t.Helper()
	if len(lines) != workers+1 {
		t.Fatalf("the table has %d lines, want a heading and %d workers:\n%s", len(lines), workers, strings.Join(lines, "\n"))
	}
	heading := cellOffsets(lines[0])
	if len(heading) != 8 {
		t.Fatalf("the heading has %d columns, want 8: %q", len(heading), lines[0])
	}
	for _, line := range lines {
		if width := lipgloss.Width(line); width > psWidth {
			t.Errorf("a line of %d cells is wider than %d: %q", width, psWidth, line)
		}
		if offsets := cellOffsets(line); !slices.Equal(offsets, heading) {
			t.Errorf("the cells of %q start at %v, want %v", line, offsets, heading)
		}
	}
}

func TestWorkerTablePrintsOneAlignedLinePerWorker(t *testing.T) {
	var out bytes.Buffer
	renderWorkerTable(&out, psRows(psSnapshot()), false)
	lines := psLines(&out)
	checkTable(t, lines, 3)

	want := [][]string{
		{"SHORT ID", "NAME", "RUNTIME", "MODEL", "REPOSITORY", "STATE", "TIME", "NEEDS"},
		{"AAAAAAAA", "durations", "Codex", "gpt-6.2-sol", "durations", "● working", "0:41", "—"},
		{"BBBBBBBB", "net-probe", "OpenCode", "go/minimax-m4", "net-probe", "○ ready, read", "—", "—"},
		{"CCCCCCCC", "review-07", "Codex", "default", "review", "◉ awaiting approval", "2:00", "approval"},
	}
	for index, line := range lines {
		if got := cellsOf(line); !slices.Equal(got, want[index]) {
			t.Errorf("line %d = %q, want the cells %q", index+1, got, want[index])
		}
	}
}

func TestWaitWorktreeRejectsShortIDWithoutAService(t *testing.T) {
	stdout, stderr, status := runTestCLI(t, "wait-worktree", "AAAAAAAA")
	if status != 1 || stdout != "" || !strings.Contains(stderr, "better-orchestrator list") {
		t.Fatalf("short ID exited %d, stdout %q, stderr %q", status, stdout, stderr)
	}
}

func TestPSMineShowsTheListCommandForCollidingShortIDs(t *testing.T) {
	filter := psFilter{mine: true, ownerID: "mine"}
	data := core.Snapshot{Workers: []core.Worker{
		{ID: "worker_AAAAAAAA1111", Role: "writing", WorkerIdentity: core.WorkerIdentity{Name: "first"}, WorkerOwner: core.WorkerOwner{OwnerID: "mine"}},
		{ID: "worker_AAAAAAAA2222", Role: "writing", WorkerIdentity: core.WorkerIdentity{Name: "second"}, WorkerOwner: core.WorkerOwner{OwnerID: "mine"}},
		{ID: "worker_AAAAAAAA3333", Role: "writing", WorkerIdentity: core.WorkerIdentity{Name: "foreign"}, WorkerOwner: core.WorkerOwner{OwnerID: "other"}},
	}}
	var report psReport
	report.addSnapshot(data, nil, filter, psNow)
	var out bytes.Buffer
	report.print(&out, nil, filter)
	if strings.Count(out.String(), "AAAAAAAA") != 2 || strings.Contains(out.String(), "foreign") ||
		!strings.Contains(out.String(), "better-orchestrator list") {
		t.Fatalf("ps --mine = %q", out.String())
	}
}

func TestWorkerTableFitsOneHundredColumnsAndCutsNamesBeforeIDs(t *testing.T) {
	long := strings.Repeat("x", 60)
	id := "worker_" + strings.Repeat("A", 26)
	data := core.Snapshot{
		Workers: []core.Worker{{
			ID: id, WorkerIdentity: core.WorkerIdentity{Name: long}, Repository: "/repos/" + long,
			Status: "awaiting answer", Runtime: core.RuntimeClaudeCode, EffectiveModel: "anthropic/" + strings.Repeat("m", 40),
			RequestIDs: []string{"r"},
		}},
		Requests: map[string]core.Request{
			"r": {Receipt: core.Receipt{WorkerID: id, RequestID: "r"}, Status: "working", StartedAt: psNow.Add(-90 * time.Minute),
				Questions: []core.Question{{ID: "question", State: "pending", RequestedAt: psNow}}},
		},
	}

	var out bytes.Buffer
	renderWorkerTable(&out, psRows(data), false)
	lines := psLines(&out)
	checkTable(t, lines, 1)

	cells := cellsOf(lines[1])
	if cells[0] != strings.Repeat("A", 8) {
		t.Errorf("the ID is %q, want the whole short ID", cells[0])
	}
	if !strings.HasSuffix(cells[1], "…") || lipgloss.Width(cells[1]) > 8 {
		t.Errorf("the name %q is not cut to its column", cells[1])
	}
	if !strings.HasSuffix(cells[3], "…") {
		t.Errorf("the model %q is not cut to its column", cells[3])
	}
	if !strings.HasSuffix(cells[4], "…") {
		t.Errorf("the repository %q is not cut to its column", cells[4])
	}
	if cells[5] != "◉ awaiting answer" || cells[6] != "1:30:00" || cells[7] != "question" {
		t.Errorf("state, time and marker are %q, %q and %q", cells[5], cells[6], cells[7])
	}
}

func TestWorkerTableColorsTheStateOnlyForATerminal(t *testing.T) {
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(termenv.Ascii) })

	rows := psRows(psSnapshot())

	var plain bytes.Buffer
	renderWorkerTable(&plain, rows, false)
	if strings.Contains(plain.String(), "\x1b") {
		t.Errorf("a table without colors carries escape sequences:\n%q", plain.String())
	}

	var colored bytes.Buffer
	renderWorkerTable(&colored, rows, true)
	if !strings.Contains(colored.String(), "\x1b[") {
		t.Errorf("a table for a terminal has no colors:\n%q", colored.String())
	}
	plainLines, coloredLines := psLines(&plain), psLines(&colored)
	for index, line := range coloredLines {
		if lipgloss.Width(line) != lipgloss.Width(plainLines[index]) {
			t.Errorf("colors changed the width of line %d: %d cells instead of %d", index+1, lipgloss.Width(line), lipgloss.Width(plainLines[index]))
		}
	}

	terminal, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer terminal.Close()
	if !isTerminal(terminal) {
		t.Error("a character device is not taken for a terminal")
	}
	regular, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer regular.Close()
	if isTerminal(regular) {
		t.Error("a file is taken for a terminal")
	}
	if isTerminal(&plain) {
		t.Error("a buffer is taken for a terminal")
	}
}

func TestReferenceDocumentsTheWorkerTableCommand(t *testing.T) {
	data, err := os.ReadFile("../../docs/reference.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"better-orchestrator ps", "`ps` prints the workers for a shell",
		"aligned and fit 100 columns", "no access to another session's workers",
		"prints one line saying so and exits successfully"} {
		if !strings.Contains(string(data), text) {
			t.Errorf("reference is missing %q", text)
		}
	}
}

func TestPSPrintsTheWorkersOfTheSharedServiceAndOfEverySession(t *testing.T) {
	root := psStateDirectory(t)
	startPSSession(t, root, local.SharedSessionID, psSnapshot())
	startPSSession(t, root, "s1", core.Snapshot{
		Workers: []core.Worker{{ID: "worker_DDDDDDDDDDDD", WorkerIdentity: core.WorkerIdentity{Name: "private"},
			Repository: "/repos/private", Status: "working", RequestIDs: []string{"r"}},
		},
		Requests: map[string]core.Request{"r": {Receipt: core.Receipt{WorkerID: "worker_DDDDDDDDDDDD", RequestID: "r"},
			Status: "working", StartedAt: psNow.Add(-time.Minute)}},
	})

	var out bytes.Buffer
	if err := runPS(context.Background(), nil, &out, psClock); err != nil {
		t.Fatalf("ps: %v", err)
	}

	lines := psLines(&out)
	if len(lines) != 6 || !strings.Contains(lines[5], "better-orchestrator list") {
		t.Fatalf("want a table of four workers and a full ID hint: %q", lines)
	}
	checkTable(t, lines[:5], 4)
	if want := []string{"durations", "net-probe", "review-07", "private"}; !slices.Equal(workerNames(&out), want) {
		t.Errorf("ps lists %v, want %v", workerNames(&out), want)
	}
	if strings.Contains(out.String(), "\x1b") {
		t.Errorf("the output of a non-terminal carries colors:\n%q", out.String())
	}
}

func TestPSShowsAPrivateSessionsWorkersWithoutGivingAnyAccess(t *testing.T) {
	root := psStateDirectory(t)
	const ownerID = "9f2c1d7e5b3a48c6e0d1f2a3"
	const ownerLabel = "another conversation"
	service := startPSSession(t, root, "s1", core.Snapshot{
		Workers: []core.Worker{{
			ID: "worker_DDDDDDDDDDDD", WorkerIdentity: core.WorkerIdentity{Name: "durations"}, Repository: "/repos/durations",
			Status: "working", WorkerOwner: core.WorkerOwner{OwnerID: ownerID, OwnerLabel: ownerLabel},
		}},
	})

	var out bytes.Buffer
	if err := runPS(context.Background(), nil, &out, psClock); err != nil {
		t.Fatalf("ps: %v", err)
	}

	if !strings.Contains(out.String(), "durations") {
		t.Fatalf("the private session's worker is missing:\n%s", out.String())
	}
	if sent := service.sent(); !slices.Equal(sent, []string{"GET /ps", "GET /snapshot"}) {
		t.Errorf("ps sent %v to the old session, want the overview probe and legacy snapshot", sent)
	}
	for _, secret := range []string{ownerID, ownerLabel, "s1"} {
		if strings.Contains(out.String(), secret) {
			t.Errorf("ps printed %q, which names another conversation:\n%s", secret, out.String())
		}
	}
	for _, name := range []string{"service.log", "service.pid", "coordinator.sock", filepath.Join("sessions", "s1", "coordinator.sock")} {
		if _, err := os.Stat(filepath.Join(root, name)); err == nil {
			t.Errorf("ps created %s", name)
		}
	}
}

func TestPSSaysSoWhenNoServiceIsRunning(t *testing.T) {
	root := psStateDirectory(t)

	var out bytes.Buffer
	if err := runPS(context.Background(), nil, &out, psClock); err != nil {
		t.Fatalf("ps: %v", err)
	}

	lines := psLines(&out)
	if len(lines) != 1 || !strings.Contains(lines[0], "No Better Orchestrator service is running") {
		t.Fatalf("ps printed %q, want one line saying that no service is running", out.String())
	}
	if _, err := os.Stat(filepath.Join(root, "service.log")); err == nil {
		t.Error("ps started a service")
	}
}

func TestPSNarrowsToARepositoryLikeTheTUI(t *testing.T) {
	root := psStateDirectory(t)
	alpha, beta := psRepository(t, "alpha"), psRepository(t, "beta")
	writer := core.Worker{ID: "worker_WRITER000001", WorkerIdentity: core.WorkerIdentity{Name: "writer"},
		Repository: alpha, Status: "working", RequestIDs: []string{"r1"}}
	startPSSession(t, root, local.SharedSessionID, core.Snapshot{
		Workers: []core.Worker{
			writer,
			{ID: "worker_ELSEWHERE01", WorkerIdentity: core.WorkerIdentity{Name: "elsewhere"}, Repository: beta, Status: "working"},
			{ID: "worker_LEFTOVER0001", WorkerIdentity: core.WorkerIdentity{Name: "leftover"}, Repository: alpha, Status: "ready", RequestIDs: []string{"r-old"}},
			{ID: "worker_REVIEWER0001", WorkerIdentity: core.WorkerIdentity{Name: "reviewer"}, Repository: t.TempDir(), Status: "working", ReviewOf: "r1"},
		},
		Requests: map[string]core.Request{
			"r1":    {Receipt: core.Receipt{WorkerID: writer.ID, RequestID: "r1"}, Status: "working", StartedAt: psNow.Add(-time.Minute)},
			"r-old": {Status: "completed", FinishedAt: psNow.Add(-13 * time.Hour)},
		},
	})

	names := func(out *bytes.Buffer) []string { return workerNames(out) }

	var scoped bytes.Buffer
	if err := runPS(context.Background(), []string{"--repo", alpha}, &scoped, psClock); err != nil {
		t.Fatalf("ps --repo: %v", err)
	}
	if got := names(&scoped); !slices.Equal(got, []string{"writer", "reviewer"}) {
		t.Errorf("ps --repo lists %v, want the repository's worker and its reviewer", got)
	}
	if !strings.Contains(scoped.String(), "1 idle worker of earlier runs hidden") {
		t.Errorf("ps --repo does not say that it hid an idle worker:\n%s", scoped.String())
	}

	var all bytes.Buffer
	if err := runPS(context.Background(), nil, &all, psClock); err != nil {
		t.Fatalf("ps: %v", err)
	}
	if got := names(&all); !slices.Equal(got, []string{"writer", "elsewhere", "leftover", "reviewer"}) {
		t.Errorf("ps lists %v, want every worker", got)
	}
	if strings.Contains(all.String(), "hidden") {
		t.Errorf("an unscoped ps hides workers:\n%s", all.String())
	}

	if err := runPS(context.Background(), []string{"--repo", t.TempDir()}, &bytes.Buffer{}, psClock); err == nil {
		t.Error("ps accepted a --repo that is not a Git repository")
	}
}

func TestPSFiltersByConversationAndRun(t *testing.T) {
	root := psStateDirectory(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "caller")
	t.Setenv("CODEX_THREAD_ID", "")
	// The snapshot uses the same hash the shared coordinator client sends.
	digest := sha256.Sum256([]byte("caller"))
	owner := fmt.Sprintf("%x", digest[:11])
	startPSSession(t, root, local.SharedSessionID, core.Snapshot{Workers: []core.Worker{
		{WorkerIdentity: core.WorkerIdentity{Name: "mine", RunLabel: "Release audit"}, WorkerOwner: core.WorkerOwner{OwnerID: owner}},
		{WorkerIdentity: core.WorkerIdentity{Name: "other", RunLabel: "Release audit"}, WorkerOwner: core.WorkerOwner{OwnerID: "another owner"}},
		{WorkerIdentity: core.WorkerIdentity{Name: "earlier", RunLabel: "Earlier run"}, WorkerOwner: core.WorkerOwner{OwnerID: owner}},
		{WorkerIdentity: core.WorkerIdentity{Name: "unowned"}},
	}})
	startPSSession(t, root, "private", core.Snapshot{Workers: []core.Worker{
		{WorkerIdentity: core.WorkerIdentity{Name: "private", RunLabel: "Release audit"}},
	}})

	for _, tc := range []struct{ args, want []string }{
		{[]string{"--mine"}, []string{"mine", "earlier"}},
		{[]string{"--run", "Release audit"}, []string{"mine", "other", "private"}},
		{[]string{"--mine", "--run", "Release audit"}, []string{"mine"}},
		{[]string{"--run", "  Release   audit "}, []string{"mine", "other", "private"}},
	} {
		var output bytes.Buffer
		err := runPS(t.Context(), tc.args, &output, psClock)
		if got := workerNames(&output); err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("ps %v = %v, %v, want %v", tc.args, got, err, tc.want)
		}
	}
}

func TestPSPrintsTheRunSumUnderTheTableForEachRunLabel(t *testing.T) {
	root := psStateDirectory(t)
	startPSSession(t, root, local.SharedSessionID, core.Snapshot{
		Workers: []core.Worker{
			{WorkerIdentity: core.WorkerIdentity{Name: "writer", RunLabel: "Release audit"}},
			{WorkerIdentity: core.WorkerIdentity{Name: "second", RunLabel: "Release audit"}},
			{WorkerIdentity: core.WorkerIdentity{Name: "older service", RunLabel: "Earlier run"}},
			{WorkerIdentity: core.WorkerIdentity{Name: "no label"}},
		},
		RunCosts: map[string]core.CostSum{
			"Release audit": {Summary: "codex 3,000 in, 300 out tokens (incomplete: 1 not reported of 3)", Requests: 2},
		},
	})

	var output bytes.Buffer
	if err := runPS(t.Context(), nil, &output, psClock); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"run Release audit: codex 3,000 in, 300 out tokens (incomplete: 1 not reported of 3)",
		"run Earlier run: not reported",
	} {
		if !strings.Contains(output.String(), want+"\n") {
			t.Errorf("ps output lacks %q:\n%s", want, output.String())
		}
	}
	if strings.Count(output.String(), "\nrun ") != 2 {
		t.Errorf("want one line per run label, none for a worker without one:\n%s", output.String())
	}
}

func TestPSSaysWhenTheFilterMatchesNothing(t *testing.T) {
	root := psStateDirectory(t)
	startPSSession(t, root, local.SharedSessionID, core.Snapshot{Workers: []core.Worker{
		{WorkerIdentity: core.WorkerIdentity{Name: "one", RunLabel: "Run"}},
	}})

	var output bytes.Buffer
	if err := runPS(t.Context(), []string{"--run", "Other"}, &output, psClock); err != nil || !strings.Contains(output.String(), "No workers match the filter.") {
		t.Errorf("ps --run Other = %q, %v", output.String(), err)
	}
}

func TestPSRunShowsClosedWorkersAndCostWithOrWithoutOpenWorkers(t *testing.T) {
	snapshot := core.Snapshot{
		ClosedWorkers: []core.Worker{
			{WorkerIdentity: core.WorkerIdentity{RunLabel: "Release audit"}, WorkerOwner: core.WorkerOwner{OwnerID: "mine"}},
			{WorkerIdentity: core.WorkerIdentity{RunLabel: "Release audit"}},
			{WorkerIdentity: core.WorkerIdentity{RunLabel: "Other"}},
			{WorkerIdentity: core.WorkerIdentity{RunLabel: "Mixed"}},
		},
		Workers: []core.Worker{
			{WorkerIdentity: core.WorkerIdentity{Name: "elsewhere", RunLabel: "Other"}},
			{WorkerIdentity: core.WorkerIdentity{Name: "writer", RunLabel: "Mixed"}},
		},
		RunCosts: map[string]core.CostSum{
			"Release audit": {Summary: "codex 3,000 in, 300 out tokens"},
			"Mixed":         {Summary: "codex 600 in, 60 out tokens"},
		},
	}
	render := func(filter psFilter) *bytes.Buffer {
		var report psReport
		report.addSnapshot(snapshot, nil, filter, psNow)
		var output bytes.Buffer
		report.print(&output, nil, filter)
		return &output
	}

	for _, tc := range []struct {
		run  string
		rows []string
		want []string
	}{
		{"Release audit", nil, []string{"run Release audit: codex 3,000 in, 300 out tokens", "2 closed workers with this label; list --closed --all --run 'Release audit'"}},
		{"Mixed", []string{"writer"}, []string{"run Mixed: codex 600 in, 60 out tokens", "1 closed worker with this label"}},
	} {
		output := render(psFilter{runLabel: tc.run})
		if names := workerNames(output); !slices.Equal(names, tc.rows) {
			t.Errorf("ps --run %s lists %v, want %v", tc.run, names, tc.rows)
		}
		for _, want := range tc.want {
			if !strings.Contains(output.String(), want) {
				t.Errorf("ps --run %s lacks %q:\n%s", tc.run, want, output.String())
			}
		}
		if strings.Contains(output.String(), "No workers match") {
			t.Errorf("ps --run %s reported no match:\n%s", tc.run, output.String())
		}
	}

	output := render(psFilter{})
	if strings.Contains(output.String(), "closed worker") || strings.Contains(output.String(), "Release audit") {
		t.Errorf("ordinary ps showed a closed run:\n%s", output.String())
	}
	mine := render(psFilter{runLabel: "Release audit", mine: true, ownerID: "mine"})
	if want := "1 closed worker with this label; list --closed --run 'Release audit'"; !strings.Contains(mine.String(), want) {
		t.Errorf("ps --mine lacks %q:\n%s", want, mine)
	}
}

func TestPSMarksFinishedAutoWriterWithoutACommit(t *testing.T) {
	data := psSnapshot()
	writer := &data.Workers[1]
	writer.Role, writer.Commit, writer.LatestRequestID = "writing", "auto", "r3"
	var request core.Request
	if err := json.Unmarshal([]byte(`{"status":"completed","commits":0,"uncommitted":true}`), &request); err != nil {
		t.Fatal(err)
	}
	data.Requests["r3"] = request
	var out bytes.Buffer
	renderWorkerTable(&out, psRows(data), false)
	for _, row := range strings.Split(out.String(), "\n") {
		if strings.Contains(row, "net-probe") {
			if !strings.Contains(row, "no commit") {
				t.Fatal(row)
			}
			return
		}
	}
	t.Fatal(out.String())
}

func TestPSReportsUnavailableSnapshots(t *testing.T) {
	for _, tc := range []struct {
		name, reason  string
		partial, hold bool
	}{
		{"slow", "timed out", false, true}, {"disconnect", "connection", false, false}, {"partial", "connection", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := psStateDirectory(t)
			path := filepath.Join(root, "tui.sock")
			listener, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			if err := os.Chmod(path, 0600); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			defer close(done)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				if tc.hold {
					<-done
				}
			}()
			if tc.partial {
				startPSSession(t, root, "private-id", psSnapshot())
			}
			var out bytes.Buffer
			err = runPS(t.Context(), nil, &out, psClock)
			if err == nil || !strings.Contains(err.Error(), tc.reason) || strings.Contains(err.Error(), root) || strings.Contains(err.Error(), "private-id") {
				t.Fatalf("diagnostic: %v", err)
			}
			if strings.Contains(out.String(), "No Better") || strings.Contains(out.String(), "durations") != tc.partial {
				t.Fatal(out.String())
			}
		})
	}
}

func TestPSCheckWarnings(t *testing.T) {
	for _, status := range []string{"failed", "error", "skipped", "passed", ""} {
		t.Run(status, func(t *testing.T) {
			data := psSnapshot()
			w := &data.Workers[1]
			w.LatestRequestID = "r3"
			w.RequestIDs = []string{"r3"}
			w.RunLabel = "test"
			r := core.Request{Status: "completed", Reply: "Done"}
			if status != "" {
				r.Check = &core.CheckRun{Status: status, Error: "private detail"}
			}
			data.Requests["r3"] = r
			startPSSession(t, psStateDirectory(t), local.SharedSessionID, data)
			var out bytes.Buffer
			if err := runPS(t.Context(), []string{"--run", "test"}, &out, psClock); err != nil {
				t.Fatal(err)
			}
			warning := status == "failed" || status == "error" || status == "skipped"
			if strings.Contains(out.String(), "check "+status) != warning || strings.Contains(out.String(), "private detail") || !strings.Contains(out.String(), "ready, unread") {
				t.Fatal(out.String())
			}
		})
	}
}

func TestPSReportsRejectedStatePaths(t *testing.T) {
	for _, target := range []string{"root", "shared", "private"} {
		t.Run(target, func(t *testing.T) {
			root := psStateDirectory(t)
			id := local.SharedSessionID
			path := filepath.Join(root, "tui.sock")
			if target == "private" {
				id = "private-id"
				path = filepath.Join(root, "sessions", id, "tui.sock")
				startPSSession(t, root, local.SharedSessionID, psSnapshot())
			}
			service := startPSSession(t, root, id, psSnapshot())
			if target == "root" {
				path = root
			}
			if err := os.Chmod(path, 0755); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			err := runPS(t.Context(), nil, &out, psClock)
			if err == nil || !strings.Contains(err.Error(), "permissions") || strings.Contains(err.Error(), root) || strings.Contains(err.Error(), id) || len(service.sent()) != 0 || strings.Contains(out.String(), "No Better") {
				t.Fatalf("diagnostic %v, table %s", err, out.String())
			}
			if target == "private" && !strings.Contains(out.String(), "durations") {
				t.Fatal("missing healthy snapshot")
			}
		})
	}
}
