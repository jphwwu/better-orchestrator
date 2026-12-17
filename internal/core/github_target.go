package core

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/githubpr"
)

func githubSelection(selection string) (repository string, number int, err error) {
	selection = strings.TrimSpace(selection)
	if selection == "" {
		return "", 0, nil
	}

	switch {
	case strings.HasPrefix(selection, "https://"):
		address, err := url.Parse(selection)
		if err == nil && address.Host == "github.com" && address.User == nil && address.RawQuery == "" && address.Fragment == "" {
			parts := strings.Split(strings.Trim(address.Path, "/"), "/")
			if len(parts) == 4 && parts[2] == "pull" {
				repository, selection = parts[0]+"/"+parts[1], parts[3]
			}
		}
	case strings.Contains(selection, "#"):
		repository, selection, _ = strings.Cut(selection, "#")
		if repository == "" {
			selection = ""
		}
	}

	number, err = strconv.Atoi(selection)
	if err != nil || number <= 0 || number > 1<<31-1 || (repository != "" && !validGitHubRepository(repository)) {
		return "", 0, errors.New("select a GitHub pull request by number, OWNER/REPO#NUMBER, or its github.com URL")
	}

	return strings.ToLower(repository), number, nil
}

func githubTarget(ctx context.Context, w Worker, base string, number int) (githubpr.Target, githubpr.Status) {
	if w.Role != writing || w.Worktree == nil || w.WorktreeRemoved || verifyWorktree(ctx, w.Worktree, w.ID) != nil {
		return githubpr.Target{}, githubpr.NoWorktree
	}

	path, branch := w.Worktree.Path, w.Worktree.Branch
	ref, err := symbolicHead(ctx, path)
	if err != nil || ref != "refs/heads/"+branch {
		return githubpr.Target{}, githubpr.NoWorktree
	}

	if base == "" {
		baseRemote := "origin"
		remotes, err := reviewGit(ctx, path, nil, "remote")
		if err != nil {
			return githubpr.Target{}, githubpr.Unavailable
		}

		for remote := range strings.SplitSeq(remotes, "\n") {
			if remote == "upstream" {
				baseRemote = remote
				break
			}
		}

		var status githubpr.Status
		base, status = githubRemote(ctx, path, baseRemote, false)
		if status != githubpr.Observed {
			return githubpr.Target{}, status
		}
	}

	headRemote := "origin"
	for _, key := range []string{"branch." + branch + ".pushRemote", "remote.pushDefault", "branch." + branch + ".remote"} {
		if value, err := reviewGit(ctx, path, nil, "config", "--get", key); err == nil && value != "\n" {
			headRemote = strings.TrimSuffix(value, "\n")
			break
		}
	}

	head, status := githubRemote(ctx, path, headRemote, true)
	return githubpr.Target{Base: base, Head: head, Branch: branch, Number: number}, status
}

func githubRemote(ctx context.Context, path, remote string, push bool) (string, githubpr.Status) {
	args := []string{"remote", "get-url", "--all"}
	if push {
		args = append(args, "--push")
	}

	output, err := reviewGit(ctx, path, nil, append(args, "--", remote)...)
	if err != nil {
		return "", githubpr.NotGitHub
	}

	urls := strings.Split(strings.TrimSuffix(output, "\n"), "\n")
	if len(urls) != 1 {
		return "", githubpr.Ambiguous
	}

	repository := githubRemoteRepository(urls[0])
	if repository == "" {
		return "", githubpr.NotGitHub
	}

	return repository, githubpr.Observed
}

func githubCheckoutState(ctx context.Context, path string) (string, *bool) {
	env, err := reviewGitEnvironment(ctx, path)
	if err != nil {
		return "", nil
	}

	env = append(env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(path))
	status, err := reviewGit(ctx, path, env, "status", "--porcelain=v2", "--branch", "--no-ahead-behind",
		"-z", "--no-renames", "--ignore-submodules=dirty", "--untracked-files=normal")
	if err != nil {
		return "", nil
	}

	var head string
	var dirty bool
	for _, line := range splitGitRecords(status, "\x00") {
		if oid, ok := strings.CutPrefix(line, "# branch.oid "); ok && githubpr.ValidHead(oid) {
			head = oid
		}
		if !strings.HasPrefix(line, "# ") {
			dirty = true
		}
	}

	if !dirty {
		submodules, err := reviewDirtySubmodules(ctx, path, env, nil)
		if err != nil {
			return head, nil
		}
		dirty = len(submodules) > 0
	}

	return head, &dirty
}

func githubRemoteRepository(raw string) string {
	var path string
	if tail, ok := strings.CutPrefix(raw, "git@github.com:"); ok {
		path = tail
	} else {
		address, err := url.Parse(raw)
		if err != nil || address.RawQuery != "" || address.Fragment != "" {
			return ""
		}

		host := strings.ToLower(address.Hostname())
		switch {
		case host == "github.com" && address.Port() == "" &&
			(address.Scheme == "https" || address.Scheme == "http" || address.Scheme == "ssh" || address.Scheme == "git"):
		case host == "ssh.github.com" && address.Port() == "443" && address.Scheme == "ssh":
		default:
			return ""
		}
		path = strings.TrimPrefix(address.Path, "/")
	}

	repository := strings.TrimSuffix(strings.TrimSuffix(path, "/"), ".git")
	if !validGitHubRepository(repository) {
		return ""
	}

	return strings.ToLower(repository)
}

func validGitHubRepository(repo string) bool {
	owner, name, found := strings.Cut(repo, "/")
	if !found || owner == "" || name == "" || name == "." || name == ".." {
		return false
	}

	return strings.IndexFunc(owner, func(r rune) bool { return !githubNameCharacter(r) && r != '-' }) < 0 &&
		strings.IndexFunc(name, func(r rune) bool { return !githubNameCharacter(r) && r != '-' && r != '_' && r != '.' }) < 0
}

func githubNameCharacter(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}
