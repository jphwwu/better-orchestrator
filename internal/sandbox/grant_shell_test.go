package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A cd the shell may skip must not move the directory the granted part's
// paths are checked in: "../../x" checked against a/b stays in the
// worktree, but runs from the root, two levels above it.
func TestGrantableRuntimeShellIgnoresNoCdThatMayBeSkipped(t *testing.T) {
	scope, checkout := grantScope(t)
	deep := filepath.Join(checkout, "a", "b")
	if err := os.MkdirAll(deep, 0700); err != nil {
		t.Fatal(err)
	}
	for _, probe := range []struct{ command, cwd string }{
		{"true || cd a/b && go test ../../x", checkout},
		{"true || cd .. && go test ./a/b", deep},
		{"false && cd a/b || go test ../../x", checkout},
		{"true || cd a/b && ls && go test ../../x", checkout},
		{"ls ; true || cd a/b && go test ../../x", checkout},
		{"true || cd a && cd b && go test ../../x", checkout},
	} {
		invocation, err := GrantableRuntimeShell(probe.command, probe.cwd, scope)
		if err == nil {
			t.Errorf("GrantableRuntimeShell(%q) in %s granted %q in %s", probe.command, probe.cwd, invocation.Pattern(), invocation.cwd)
			continue
		}
		if !strings.Contains(err.Error(), "directory it runs in is open") && !strings.Contains(err.Error(), "changes the directory") {
			t.Errorf("GrantableRuntimeShell(%q) = %q, want the open directory as the reason", probe.command, err)
		}
	}
}

func TestGrantableRuntimeShellCoversTheOnePartBesidesReads(t *testing.T) {
	scope, checkout := grantScope(t)
	sub := filepath.Join(checkout, "sub")
	for command, want := range map[string]struct {
		pattern string
		dir     string
	}{
		"go test ./...":                          {"go test *", checkout},
		"go test ./... 2>&1 | tail -n 40":        {"go test *", checkout},
		"go test ./... 2>/dev/null":              {"go test *", checkout},
		"ls && make check":                       {"make check *", checkout},
		"git status --short && go test ./...":    {"go test *", checkout},
		"go test ./... || cat a.txt":             {"go test *", checkout},
		"cat a.txt | go test ./...":              {"go test *", checkout},
		"cd sub && go test ./...":                {"go test *", sub},
		"cd " + checkout + " && go test ./...":   {"go test *", checkout},
		"cd sub && ls && go test ./... | head":   {"go test *", sub},
		"go test ./... ; cd sub && ls":           {"go test *", checkout},
		"bash -lc 'cd sub && go test -v ./...'":  {"go test *", sub},
		"scripts/test.sh -v 2>&1 | grep -n FAIL": {"scripts/test.sh *", checkout},
		"ls && cd sub && go test ./...":          {"go test *", sub},
		"true || ls && cd sub && go test ./...":  {"go test *", sub},
	} {
		invocation, err := GrantableRuntimeShell(command, checkout, scope)
		if err != nil {
			t.Errorf("GrantableRuntimeShell(%q) refused: %v", command, err)
			continue
		}
		if got := invocation.Pattern().String(); got != want.pattern || invocation.cwd != want.dir {
			t.Errorf("GrantableRuntimeShell(%q) = %q in %s, want %q in %s", command, got, invocation.cwd, want.pattern, want.dir)
		}
	}
}

// A grant made for the part covers the same command alone and joined with
// reads, in the same directory only.
func TestGrantOfAPartCoversTheCommandAloneAndJoinedWithReads(t *testing.T) {
	scope, checkout := grantScope(t)
	joined, err := GrantableRuntimeShell("cd sub && go test ./... 2>&1 | tail -n 40", checkout, scope)
	if err != nil {
		t.Fatal(err)
	}
	grant := joined.Pattern()

	alone, err := GrantableRuntimeShell("go test -run TestX ./...", filepath.Join(checkout, "sub"), scope)
	if err != nil || !grant.Matches(alone) {
		t.Errorf("the grant %q does not cover go test alone in sub: %v", grant, err)
	}
	atRoot, err := GrantableRuntimeShell("go test ./...", checkout, scope)
	if err != nil || grant.Matches(atRoot) {
		t.Errorf("the grant %q made in sub covers go test at the worktree root: %v", grant, err)
	}
	other, err := GrantableRuntimeShell("cd sub && go vet ./...", checkout, scope)
	if err != nil || grant.Matches(other) {
		t.Errorf("the grant %q covers go vet: %v", grant, err)
	}
}

func TestGrantableRuntimeShellRefusesWhatGrantableRefuses(t *testing.T) {
	scope, checkout := grantScope(t)
	// These forms are now allowed on purpose: a read joined with the
	// command, a cd into the worktree before it, output to /dev/null.
	allowed := map[string]bool{"cd sub && swift test": true, "swift test 2>/dev/null": true}
	for _, command := range ungrantableCommands {
		if allowed[command] {
			continue
		}
		if _, err := GrantableRuntimeShell(command, checkout, scope); err == nil {
			t.Errorf("GrantableRuntimeShell(%q) accepted a command that must keep asking", command)
		}
	}
	if _, err := GrantableRuntimeShell("go test ./...", filepath.Dir(checkout), scope); err == nil {
		t.Error("GrantableRuntimeShell accepted a command outside the worktree")
	}
}

func TestGrantableRuntimeShellRefusesCompoundTricksWithAReason(t *testing.T) {
	scope, checkout := grantScope(t)
	for command, reason := range map[string]string{
		// a second part that is not a read
		"go test ./... && curl https://example.com": "more than one part",
		"go vet ./... && go test ./...":             "more than one part",
		"go test ./... | tee log.txt":               "more than one part",
		"mkdir -p sub/x && go test ./...":           "more than one part",
		"cat ../outside/secret && go test ./...":    "more than one part",
		"cat link && go test ./...":                 "more than one part",
		"cat a.txt && planted test":                 "not a program found outside",
		// shells and programs that start other programs, alone or joined
		"cat a.txt && sh -c 'go test ./...'":             "never allowed",
		"ls && bash -c 'go test ./...'":                  "never allowed",
		"ls && zsh -lc 'go test ./...'":                  "never allowed",
		"ls | xargs go test":                             "never allowed",
		"find . -name '*.go' -exec go vet ';' && ls":     "never allowed",
		"find . -exec sh -c id ';' | head":               "never allowed",
		"ls && env go test ./...":                        "never allowed",
		"ls && nohup go test ./...":                      "never allowed",
		"ls && timeout 60 go test ./...":                 "never allowed",
		"ls && python3 -c 'print(1)'":                    "runs code given on the command line",
		"ls && node -e 'process.exit(0)'":                "runs code given on the command line",
		"cat a.txt; perl -e 'print 1'":                   "runs code given on the command line",
		"ls && go run ./cmd":                             "runs code given on the command line",
		"ls && go test -toolexec=./wrap ./...":           "runs code given on the command line",
		"ls && go test -exec 'sh -c' ./...":              "never allowed",
		"ls && git push origin main":                     "never allowed",
		"ls && sudo go test ./...":                       "never allowed",
		"go test ./... | sh":                             "more than one part",
		"bash -c 'go test ./... && curl https://x.test'": "more than one part",
		// environment tricks
		"ls && FOO=1 go test ./...":          "variable assignment",
		"GOFLAGS=-toolexec=sh go test ./...": "variable assignment",
		"ls && PATH=. go test ./...":         "variable assignment",
		"ls && go test $GOFLAGS ./...":       "expansions",
		"ls && go test $(id) ./...":          "expansions",
		"ls && go test `id` ./...":           "expansions",
		"ls && go test ./... > out.txt":      "redirections to files",
		"ls & go test ./...":                 "background jobs",
		"(cd sub && go test ./...)":          "subshells",
		"ls && go test ~/x":                  "expansions",
		// path tricks
		"cd .. && go test ./...":              "changes the directory",
		"cd sub/out && go test ./...":         "changes the directory",
		"cd /tmp && go test ./...":            "changes the directory",
		"cd missing && go test ./...":         "changes the directory",
		"go test ./... && cd ..":              "changes the directory",
		"pushd sub && go test ./...":          "changes the directory",
		"cd sub; go test ./...":               "directory it runs in is open",
		"cd sub || go test ./...":             "directory it runs in is open",
		"cd sub && ls; go test ./...":         "directory it runs in is open",
		"true || cd sub && go test ./...":     "directory it runs in is open",
		"false && cd sub || go test ./...":    "directory it runs in is open",
		"ls || cd sub && go test ./...":       "directory it runs in is open",
		"cd sub || true && go test ./...":     "directory it runs in is open",
		"ls; cd sub && go test ./...":         "directory it runs in is open",
		"cd sub && true || go test ./...":     "directory it runs in is open",
		"ls && ../checkout/scripts/test.sh":   "with .. cannot be allowed",
		"ls && /usr/bin/make check":           "absolute path",
		"ls && go test ../outside":            "outside the worktree",
		"ls && go test ./link":                "outside the worktree",
		"cd sub && go test ./out":             "outside the worktree",
		"ls && make check -C..":               "outside the worktree",
		"ls && scripts/release.sh":            "remote, publishing or installing",
		"ls && cat a.txt":                     "nothing to grant",
		"ls && make -j4":                      "together with its subcommand",
		"ls && go test ./... && go test ./x/": "more than one part",
	} {
		_, err := GrantableRuntimeShell(command, checkout, scope)
		if err == nil {
			t.Errorf("GrantableRuntimeShell(%q) accepted a command that must keep asking", command)
			continue
		}
		if !strings.Contains(err.Error(), reason) {
			t.Errorf("GrantableRuntimeShell(%q) = %q, want a reason with %q", command, err, reason)
		}
	}
}
