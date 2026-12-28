package worker

import (
	"strings"
	"testing"
)

func TestWritingWorkerCharterIdentifiesItsCheckoutAndPreservesBranchRules(t *testing.T) {
	worker := Descriptor{Role: Writing, Repository: "/source", Branch: "better-orchestrator/worker_abc", MergeBase: "refs/heads/topic"}
	text := worker.Charter("/worktree")

	for _, want := range []string{
		"You are a writing Better Orchestrator worker.",
		"Repository: /source",
		"dedicated Git worktree \"/worktree\"",
		"better-orchestrator/worker_abc",
		"Your final reply to each request goes back to the coordinating agent.",
		"You do not need to run any Better Orchestrator command to report your results.",
		"Never create, rename or switch to another branch",
		"AGENTS.md",
		"git commit -F <file in $TMPDIR>",
		"only when your task asks",
		"refs/heads/topic",
		"never push to a remote",
		"never remove the worktree or runtime files",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("charter lacks %q:\n%s", want, text)
		}
	}
}

// A Codex writer learns that its own commands have no database and that the
// check runs the database tests; the other runtimes learn where it is
// reachable. A writer without one hears nothing about it.
func TestWritingCharterSaysWhereTheTestDatabaseIsReachable(t *testing.T) {
	codex := Descriptor{Runtime: Codex, Role: Writing, StartAccess: StartAccess{EnvFile: "/work/db.env", AllowLocalhost: []int{5432}}}.Charter("/worktree")
	if !strings.Contains(codex, "your own commands have no database") || !strings.Contains(codex, "check runs after your reply") {
		t.Errorf("Codex charter:\n%s", codex)
	}
	claude := Descriptor{Runtime: ClaudeCode, Role: Writing, StartAccess: StartAccess{AllowLocalhost: []int{5432}}}.Charter("/worktree")
	if !strings.Contains(claude, "host sandbox, and its check after your reply") || !strings.Contains(claude, "runtime's own sandbox after an approval gets neither") {
		t.Errorf("Claude Code charter:\n%s", claude)
	}
	if plain := (Descriptor{Runtime: Codex, Role: Writing}).Charter("/worktree"); strings.Contains(plain, "database") {
		t.Errorf("a writer without a database hears of one:\n%s", plain)
	}
}

func TestWorkerCharterExplainsWhatToReportWhenApprovalsAreDisabled(t *testing.T) {
	const instruction = "report the blocked step in your reply"
	for _, worker := range []Descriptor{
		{Role: ReadOnly, StartPolicy: StartPolicy{AskApprovals: true}},
		{Role: Writing},
		{Role: Writing, StartPolicy: StartPolicy{AskApprovals: true}},
	} {
		want := worker.Role == ReadOnly || !worker.AskApprovals
		if charter := worker.Charter("/worktree"); strings.Contains(charter, instruction) != want {
			t.Errorf("%s worker with opt-in %t has unexpected approval instructions:\n%s", worker.Role, worker.AskApprovals, charter)
		}
	}
}

func TestWritingCharterSaysWhoCommits(t *testing.T) {
	auto := Descriptor{Role: Writing, Repository: "/source", Branch: "better-orchestrator/worker_abc"}.Charter("/worktree")
	for _, want := range []string{
		"Commit your work there",
		"unless your task tells you not to commit",
		"the task decides",
		"make small commits after each step that builds or passes its tests",
		"follow your task's commit message convention",
	} {
		if !strings.Contains(auto, want) {
			t.Errorf("charter for commit: auto lacks %q:\n%s", want, auto)
		}
	}

	explicit := Descriptor{Role: Writing, Repository: "/source", Branch: "better-orchestrator/worker_abc", StartPolicy: StartPolicy{Commit: CommitAuto}}.Charter("/worktree")
	if explicit != auto {
		t.Errorf("an explicit commit: auto changes the charter:\n%s", explicit)
	}

	never := Descriptor{Role: Writing, Repository: "/source", Branch: "better-orchestrator/worker_abc", StartPolicy: StartPolicy{Commit: CommitNever}}.Charter("/worktree")
	for _, want := range []string{
		"Do not commit",
		"commit: never",
		"the coordinating agent commits",
		"staged or not",
		"Never create, rename or switch to another branch",
	} {
		if !strings.Contains(never, want) {
			t.Errorf("charter for commit: never lacks %q:\n%s", want, never)
		}
	}
	if strings.Contains(never, "Commit your work there") || strings.Contains(never, "make small commits") {
		t.Errorf("charter for commit: never tells the worker to commit:\n%s", never)
	}
}

func TestCommitConventionStaysOneLineInTheCharter(t *testing.T) {
	charter := Descriptor{Role: Writing, Branch: "b", CommitConvention: "first line\n\nsecond   line\r\n- third"}.Charter("/worktree")
	if !strings.Contains(charter, "Commit message convention: first line second line - third\n") {
		t.Errorf("the convention is not collapsed to one line:\n%s", charter)
	}
}

func TestCommitConventionReachesOnlyAWorkerThatCommits(t *testing.T) {
	const convention = "Conventional Commits, ticket key in the footer"
	for _, test := range []struct {
		commit CommitMode
		want   bool
	}{{"", true}, {CommitAuto, true}, {CommitNever, false}} {
		charter := Descriptor{Role: Writing, Branch: "b", StartPolicy: StartPolicy{Commit: test.commit}, CommitConvention: convention}.Charter("/worktree")
		if got := strings.Contains(charter, convention); got != test.want {
			t.Errorf("commit %q: charter contains the convention = %t, want %t:\n%s", test.commit, got, test.want, charter)
		}
	}

	charter := Descriptor{Role: Writing, Branch: "b", CommitConvention: convention}.Charter("/worktree")
	if !strings.Contains(charter, "ticket key") || !strings.Contains(charter, "your task") {
		t.Errorf("the charter does not point to the task for the ticket key:\n%s", charter)
	}
	if charter := (Descriptor{Role: Writing, Branch: "b"}).Charter("/worktree"); strings.Contains(charter, "Commit message convention:") {
		t.Errorf("a charter without a convention mentions one:\n%s", charter)
	}
	if charter := (Descriptor{Role: ReadOnly, CommitConvention: convention}).Charter("/worktree"); strings.Contains(charter, convention) {
		t.Errorf("a read-only charter carries the convention:\n%s", charter)
	}
}

func TestWritingCharterAllowsDissolvingTheServicesWIPCommitOnly(t *testing.T) {
	auto := Descriptor{Role: Writing, Repository: "/source", Branch: "better-orchestrator/worker_abc"}.Charter("/worktree")
	for _, want := range []string{
		"git reset --soft HEAD~1",
		"WIP commit",
		"the only reset",
		"as a command of its own",
	} {
		if !strings.Contains(auto, want) {
			t.Errorf("charter for commit: auto lacks %q:\n%s", want, auto)
		}
	}

	never := Descriptor{Role: Writing, Repository: "/source", Branch: "better-orchestrator/worker_abc", StartPolicy: StartPolicy{Commit: CommitNever}}.Charter("/worktree")
	if strings.Contains(never, "reset --soft") {
		t.Errorf("charter for commit: never offers a reset:\n%s", never)
	}
}

func TestOnlyCommittingWritersGetIndexGuidance(t *testing.T) {
	for _, d := range []Descriptor{{Role: Writing}, {Role: ReadOnly}, {Role: Writing, StartPolicy: StartPolicy{Commit: CommitNever}}} {
		if strings.Contains(d.Charter("/worktree"), "unrelated staged changes") != (d.Role == Writing && !d.Commit.NoCommit()) {
			t.Fatal(d.Role, d.Commit)
		}
	}
}

func TestOnlyWritersGetLocalOutputAndBlockedDestinationInstructions(t *testing.T) {
	for _, d := range []Descriptor{
		{Role: Writing},
		{Role: Writing, StartPolicy: StartPolicy{Commit: CommitNever, AskApprovals: true}},
		{Role: ReadOnly},
	} {
		charter := d.Charter("/worktree")
		for _, instruction := range []string{
			"mkdir .bo-out && printf '*\\n' > .bo-out/.gitignore",
			"symlinks", "never stage", "survives close",
			"Output: <absolute path>", "Outside the worktree, not written: <path>",
		} {
			if strings.Contains(charter, instruction) != (d.Role == Writing) {
				t.Errorf("%s charter has unexpected guidance for %q", d.Role, instruction)
			}
		}
	}
}
