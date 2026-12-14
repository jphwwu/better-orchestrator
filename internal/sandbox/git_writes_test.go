package sandbox

import (
	"errors"
	"slices"
	"testing"
)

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
