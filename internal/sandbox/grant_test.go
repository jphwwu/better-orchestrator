package sandbox

import (
	"os"
	"path/filepath"
	"testing"
)

// grantScope extends testScope with an executable script in the worktree.
func grantScope(t *testing.T) (Scope, string) {
	t.Helper()
	scope, checkout := testScope(t)
	if err := os.MkdirAll(filepath.Join(checkout, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"test.sh", "release.sh", "x.sh"} {
		if err := os.WriteFile(filepath.Join(checkout, "scripts", name), []byte("#!/bin/sh\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return scope, checkout
}

func TestGrantableCommandsGeneralizeToAPattern(t *testing.T) {
	scope, checkout := grantScope(t)
	for command, want := range map[string]string{
		"swift test --filter Foo":      "swift test *",
		"swift test":                   "swift test *",
		"go test ./...":                "go test *",
		"go test -run TestX ./sub":     "go test *",
		"make check V=1":               "make check *",
		"scripts/test.sh -v":           "scripts/test.sh *",
		"bash -lc 'swift test -v'":     "swift test *",
		"xcodebuild build -scheme App": "xcodebuild build *",
		"xcodebuild test -scheme App -destination 'platform=iOS Simulator,name=iPhone 17'": "xcodebuild test *",
		"xcodebuild build-for-testing -scheme App -sdk iphonesimulator":                    "xcodebuild build-for-testing *",
		"python3 tool.py --fast": "python3 tool.py *",
		"go test ./cmd/x":        "go test *",
		"swift test -Xlinker x":  "swift test *",
		"scripts/x.sh -v":        "scripts/x.sh *",
	} {
		invocation, err := Grantable(command, checkout, scope)
		if err != nil {
			t.Errorf("Grantable(%q) refused: %v", command, err)
			continue
		}
		if got := invocation.Pattern().String(); got != want {
			t.Errorf("Grantable(%q).Pattern() = %q, want %q", command, got, want)
		}
	}
}

func TestGrantableRefusesCommandsThatCanLeaveTheWorktree(t *testing.T) {
	scope, checkout := grantScope(t)
	for _, command := range []string{
		// shell constructs that could slip a second program in
		"swift test && curl https://example.com",
		"swift test; rm -rf /tmp/x",
		"swift test | tee log.txt",
		"swift test > out.txt",
		"swift test 2>/dev/null",
		"swift test &",
		"(swift test)",
		"swift test $(id)",
		"swift test $HOME",
		"swift test `id`",
		"FOO=1 swift test",
		"cd sub && swift test",
		// programs that reach the network, other folders or other programs
		"git push origin main",
		"git status",
		"curl https://example.com",
		"ssh host",
		"sudo swift test",
		"env swift test",
		"xargs swift",
		"sh scripts/test.sh",
		"bash -c 'curl https://example.com'",
		"npx some-tool",
		"open .",
		"osascript -e 'beep'",
		"docker run image",
		// steps whose kind is remote or an install
		"npm publish",
		// a pattern of the program alone would cover every subcommand
		"make",
		"make -j4",
		"npm --version",
		"go -h",
		// package manager aliases for installing or running packages
		"npm ci",
		"npm i left-pad",
		"npm exec some-tool",
		// getopt bundles, unique long-option prefixes, make variables, go linker programs
		"make check -kfevil.mk",
		"make check -kE x",
		"make check --fil=evil.mk",
		"make check --makef=evil.mk",
		"make check --ev=x",
		"make check MAKEFILES=evil.mk",
		"make check MAKEFLAGS=-fevil.mk",
		"make check MFLAGS=-fevil.mk",
		"make check SHELL=./evil.sh",
		"make check .SHELLFLAGS=-c",
		"make check GNUMAKEFLAGS=-fevil.mk",
		// other forms of the same assignments
		"make check MAKEFILES:=inc.mk",
		"make check MAKEFILES+=inc.mk",
		"make check MAKEFILES?=inc.mk",
		"make check 'MAKEFILES ::=inc.mk'",
		"make check 'MAKEFILES =inc.mk'",
		"make check SHELL:=./evil.sh",
		"make check 'SHELL!=echo x'",
		"make check 'override SHELL=./evil.sh'",
		"make check 'export MAKEFLAGS=-k'",
		"go test -ldflags=-extld=./evil ./...",
		"go test -ldflags '-extld ./evil' ./...",
		"go build -gcflags=-extar=./evil ./...",
		"go test --ldflags=-extld=./evil ./...",
		"go build -asmflags '-extld=./evil' ./...",
		"pnpm dlx some-tool",
		"npm install left-pad",
		"make deploy",
		"go get example.com/x",
		"swift package resolve",
		"scripts/release.sh",
		// program paths and planted programs
		"/usr/bin/make",
		"../checkout/scripts/test.sh",
		"planted test",
		"inside test",
		"missing test",
		// interpreters need a literal subcommand or script
		"python3 -m pytest",
		"python3 -c 'print(1)'",
		"node -e 'process.exit(0)'",
		// launchers and programs that run code from their arguments
		"arch -arm64 curl -sS http://104.20.23.154",
		"arch -arm64 sh -c id",
		"arch -arm64 swift test",
		"xcrun --sdk macosx curl https://example.com",
		"xcrun python3 -c 'print(1)'",
		"taskpolicy -b sh -c id",
		"lldb --batch -o 'platform shell id'",
		"sandbox-exec -p x sh -c id",
		"perl5.34 -e 'print 1'",
		"python3.12 tool.py",
		"find . -exec id ';'",
		"openssl s_client -connect 104.20.23.154:443",
		"sed -i '' s/a/b/ a.txt",
		"zip -T -TT id x.zip a.txt",
		"awk 'BEGIN{system(\"id\")}'",
		"make test SHELL=sh",
		// a program inside a quoted argument with spaces
		"go test -exec 'sh -c' ./...",
		"go test -exec 'curl -sS' ./...",
		"go test '-exec=sh -c' ./...",
		"go test -toolexec 'bash -c' ./...",
		"make check 'SHELL=sh -x'",
		"xcodebuild test -scheme App 'CC=curl -x'",
		"shortcuts run Build",
		"automator workflow.wflow",
		// simctl spawn runs any program, like sh -c
		"simctl list",
		"xcrun simctl boot ABC",
		// options and subcommands that run code given on the command line
		"make check --eval=all:;@id",
		"make check '--eval=all:;@id'",
		"make check -E x",
		"make check -Ex",
		"make -f other.mk check",
		"make check --file=other.mk",
		"make check --makefile other.mk",
		"go generate ./...",
		"go run ./cmd/x",
		"go tool cover",
		"go test -exec ./run.sh ./...",
		"go test --exec=./run.sh ./...",
		"go test -toolexec ./wrap ./...",
		"go vet -vettool=./tool ./...",
		"swift package plugin lint",
		"swift package --allow-writing-to-package-directory format",
		"swift build --disable-sandbox",
		"swift test --allow-writing-to-directory sub",
		"swift build --allow-network-connections all",
		"npm exec some-tool",
		// paths outside the worktree
		"swift test --package-path /tmp",
		"swift test ../other",
		"swift build -o/tmp/x",
		"swift test --scratch-path=/tmp/x",
		// attached values of short options are paths too
		"make test -Clink",
		"make test -Csub/out",
		"make test -C..",
		"make test -I../x",
		// a path option inside a bundle of short options
		"make test -kClink",
		"make test -kC..",
		"make test -sClink",
		"make test -kI..",
		"cat link",
	} {
		if _, err := Grantable(command, checkout, scope); err == nil {
			t.Errorf("Grantable(%q) accepted a command that must keep asking", command)
		}
	}

	if _, err := Grantable("swift test", filepath.Dir(checkout), scope); err == nil {
		t.Error("Grantable accepted a command outside the worktree")
	}
}

func TestPatternMatchesParsedWordsInItsDirectory(t *testing.T) {
	scope, checkout := grantScope(t)
	grant, err := Grantable("swift test --filter Foo", checkout, scope)
	if err != nil {
		t.Fatal(err)
	}
	pattern := grant.Pattern()

	for _, command := range []string{"swift test", "swift test --filter Bar", "swift 'test' -v", `swift "test" sub`} {
		later, err := Grantable(command, checkout, scope)
		if err != nil || !pattern.Matches(later) {
			t.Errorf("%q does not match %q (%v)", command, pattern, err)
		}
	}
	for _, command := range []string{"swift build", "swift testx", "swift", "swift tests"} {
		later, err := Grantable(command, checkout, scope)
		if err == nil && pattern.Matches(later) {
			t.Errorf("%q matches %q", command, pattern)
		}
	}

	elsewhere, err := Grantable("swift test", filepath.Join(checkout, "sub"), scope)
	if err != nil {
		t.Fatal(err)
	}
	if pattern.Matches(elsewhere) {
		t.Error("a grant made in the worktree root matched a command in a subdirectory")
	}
	if (Pattern{}).Matches(elsewhere) {
		t.Error("the zero pattern matched a command")
	}
}

func TestExactPatternMatchesOnlyTheSameWords(t *testing.T) {
	scope, checkout := grantScope(t)
	pattern, err := ParsePattern("make check")
	if err != nil {
		t.Fatal(err)
	}
	same, _ := Grantable("make check", checkout, scope)
	longer, _ := Grantable("make check V=1", checkout, scope)
	if !pattern.Matches(same) || pattern.Matches(longer) {
		t.Errorf("exact pattern %q: same %v, longer %v", pattern, pattern.Matches(same), pattern.Matches(longer))
	}
}

func TestRepositoryPatternsApplyOnlyAtTheWorktreeRoot(t *testing.T) {
	scope, checkout := grantScope(t)
	pattern, err := ParsePattern("scripts/test.sh *")
	if err != nil {
		t.Fatal(err)
	}
	root, err := Grantable("scripts/test.sh --all", checkout, scope)
	if err != nil {
		t.Fatal(err)
	}
	if !pattern.Matches(root) {
		t.Errorf("%q does not match at the worktree root", pattern)
	}

	if err := os.MkdirAll(filepath.Join(checkout, "sub", "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "sub", "scripts", "test.sh"), []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	nested, err := Grantable("scripts/test.sh --all", filepath.Join(checkout, "sub"), scope)
	if err != nil {
		t.Fatal(err)
	}
	if pattern.Matches(nested) {
		t.Error("a repository pattern matched a different script in a subdirectory")
	}
}

func TestParsePatternRefusesWhatAGrantCannotCover(t *testing.T) {
	for _, line := range []string{
		"", "*", "swift * test", "swift test **", "git push *", "git *", "curl *", "sh -c *",
		"FOO=1 make *", "make && curl x", "make > out *", "/bin/make *", "../x/run *",
		"python3 *", "swift *", "npm publish *", "make deploy *", "make $(x) *",
		"simctl list *", "simctl spawn *",
	} {
		if pattern, err := ParsePattern(line); err == nil {
			t.Errorf("ParsePattern(%q) = %q, want an error", line, pattern)
		}
	}

	for line, want := range map[string]string{
		"swift test *":       "swift test *",
		"  go   test   * ":   "go test *",
		"scripts/test.sh *":  "scripts/test.sh *",
		"xcodebuild build *": "xcodebuild build *",
		"xcodebuild test *":  "xcodebuild test *",
		"make check":         "make check",
		"make 'two words' *": "make 'two words' *",
	} {
		pattern, err := ParsePattern(line)
		if err != nil || pattern.String() != want {
			t.Errorf("ParsePattern(%q) = %q, %v; want %q", line, pattern, err, want)
		}
	}
}
