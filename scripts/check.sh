#!/bin/bash
# Run the checks a change must pass before it reaches main: gofmt, go vet and
# the tests. The integration tests run after the other packages instead of
# beside them: under the load of the sandbox tests, the Codex runtime they
# start can miss its startup wait.
#
# Usage: scripts/check.sh [--fast]
#   --fast  gofmt and go vet only (the pre-commit hook)
set -euo pipefail

cd "$(dirname "$0")/.."
# A hook in a worktree exports GIT_DIR and friends. The tests run git in
# temporary repositories and would write into this repository instead.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_PREFIX GIT_COMMON_DIR

fast=false
case "${1:-}" in
"") ;;
--fast) fast=true ;;
*)
	echo "usage: scripts/check.sh [--fast]" >&2
	exit 1
	;;
esac

echo "== gofmt"
# Tracked and new files only, so nested worktrees under .claude/ stay out.
unformatted=$(git ls-files -co --exclude-standard -z -- '*.go' | xargs -0 gofmt -l)
if [ -n "$unformatted" ]; then
	echo "$unformatted"
	echo "gofmt: run gofmt -w on the files above" >&2
	exit 1
fi

echo "== go vet"
go vet ./...

if $fast; then
	exit 0
fi

echo "== go test (all packages but ./integration)"
go test -count=1 $(go list ./... | grep -v '/integration$')

echo "== go test ./integration"
# The package runs about ten minutes, longer than go test's default timeout.
go test -count=1 -timeout 20m ./integration
