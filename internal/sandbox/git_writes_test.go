package sandbox

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// resolvedTempDir is a checkout as the service names one, without links: the
// temporary directory of macOS lies behind one.
func resolvedTempDir(t *testing.T) string {
	t.Helper()
	directory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return directory
}

func TestBrokerRefusalExplainsCommand(t *testing.T) {
	tests := []struct {
		command string
		want    []string
	}{
		{"cd sub && git add file", []string{"worktree root", "without cd", "git add"}},
		{"add file", []string{"start it with git", "`git add …`"}},
		{"push origin main", []string{"only supported own-branch Git writes"}},
		{"commit -m change", []string{"start it with git", "`git commit …`"}},
		{"git -C . add file", []string{"worktree root", "without cd", "git add"}},
		{"git add file 2>&1", []string{"redirection", "alone"}},
		{"git add file > output", []string{"redirection", "alone"}},
		{"git add file | tail", []string{"pipe", "alone"}},
		{"git commit -m change -- file", []string{"path", "git add", "git commit -m"}},
		{"git commit -am change file", []string{"path", "git add", "git commit -m"}},
		{"git add ../other/file", []string{"`../other/file`", "inside the worktree", "git add"}},
		{"git rm /etc/hosts", []string{"`/etc/hosts`", "inside the worktree", "git rm"}},
		{"git add -p", []string{"unstag", "git add", "commit"}},
		{"git restore --staged file", []string{"unstag", "commit"}},
		{"git reset file", []string{"unstag", "commit"}},
		{"git add file && touch file", []string{"`touch`", "Git write", "git add"}},
		{"git add file && git status", []string{"`git status`", "Git write", "git add"}},
		{"git commit -F /outside/message", []string{"message", "-m", "-F", "$TMPDIR"}},
		{"git commit -aF /outside/message", []string{"message", "-m", "-F", "$TMPDIR"}},
		{"git commit", []string{"message", "-m", "-F", "$TMPDIR"}},
		{"git push origin main", []string{"only supported own-branch Git writes"}},
		{"git add -- -p && git push origin main", []string{"`git push`", "only supported own-branch Git writes"}},
	}
	for _, tt := range tests {
		t.Run(tt.command, func(t *testing.T) {
			_, err := validatedBrokerSteps(tt.command, Scope{Checkout: resolvedTempDir(t)})
			if err == nil {
				t.Fatal("command unexpectedly accepted")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not contain %q", err, want)
				}
			}
		})
	}
}

func TestBrokerRefusesBrokenLines(t *testing.T) {
	for _, command := range []string{"", "&&", "git add file &&", "&& git add file", "> out", "git", "git commit -m '"} {
		if _, err := validatedBrokerSteps(command, Scope{Checkout: resolvedTempDir(t)}); err == nil {
			t.Errorf("%q was accepted", command)
		}
	}
}

func TestBrokerStillAcceptsSupportedForms(t *testing.T) {
	scope := Scope{Checkout: resolvedTempDir(t)}
	for _, command := range []string{
		"git add file", "git add -- -p", "git commit -m message",
		"git commit -F message.txt", "git commit --amend --no-edit",
		"git commit -F - <<'END'\nmessage\nEND",
	} {
		if _, err := validatedBrokerSteps(command, scope); err != nil {
			t.Errorf("%q: %v", command, err)
		}
	}
}

func TestBrokerUnreadableMessageExplainsAlternative(t *testing.T) {
	dir := t.TempDir()
	b := gitBroker{checkout: dir, metadata: GitMetadata{GitDir: dir}}
	_, err := b.commit(brokerStep{messageFile: "missing"})
	if err == nil || !strings.Contains(err.Error(), "cannot read commit message") || !strings.Contains(err.Error(), "$TMPDIR") {
		t.Fatalf("unreadable message: %v", err)
	}
}

func TestGitWritesAreWhatTheClassifierRefuses(t *testing.T) {
	writes := GitWrites()
	for _, command := range []string{"add", "commit", "merge", "push", "reset"} {
		if !slices.Contains(writes, command) {
			t.Errorf("%s is missing in %v", command, writes)
		}
	}
	for _, command := range writes {
		if !invokesGitWrite([]string{"git", command, "argument"}) {
			t.Errorf("the classifier does not take git %s for a write", command)
		}
	}
	// A caller cannot change the broker's own list.
	writes[0] = "status"
	if !invokesGitWrite([]string{"git", "add", "."}) {
		t.Error("the returned list is the broker's own")
	}
}

func TestShellGitWriteNamesTheOperation(t *testing.T) {
	for command, want := range map[string]string{
		"git push origin main":           "`git push`",
		"git -C . push":                  "`git push`",
		"go test ./... && git commit -m": "`git commit`",
		"sh -c 'git reset --hard'":       "`git reset`",
		"git stash":                      "`git stash`",
		"git branch new":                 "`git branch`",
		"git tag v1":                     "`git tag`",
		"git config user.name x":         "`git config`",
		"git checkout -- $(ls)":          "`git checkout`",
		"git status":                     "",
		"git stash list":                 "",
		"git branch --list":              "",
		"git log --oneline | head":       "",
		"echo git push":                  "",
		"go test ./...":                  "",
	} {
		if got := ShellGitWrite(command); got != want {
			t.Errorf("%q: %q, want %q", command, got, want)
		}
	}
}

func TestBrokerRefusalIsToldFromAFailure(t *testing.T) {
	tree := newTestWorktree(t)
	for command, refused := range map[string]bool{
		"git push origin main": true, "git add $(ls)": true, "git merge other": true, "git add a.txt": false,
	} {
		_, err := RunGit(t.Context(), command, tree.checkout, tree.metadata)
		var refusal *GitRefusedError
		if errors.As(err, &refusal) != refused {
			t.Errorf("%q: %v, refused should be %v", command, err, refused)
		}
	}
}
