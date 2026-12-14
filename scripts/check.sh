#!/bin/bash
# Run the checks a change must pass before it reaches main: gofmt, go vet and
# the tests. The integration tests run after the other packages instead of
# beside them: under the load of the sandbox tests, the Codex runtime they
# start can miss its startup wait.
#
# Usage: scripts/check.sh [--fast | --unless-passed]
#   --fast           gofmt and go vet only (the pre-commit hook)
#   --unless-passed  skip everything when exactly this tree passed the full
#                    check within the last day (the pre-push hook). A push
#                    that failed on the network need not test it again.
#
# A full check of a clean working tree that passes is recorded in the file
# checked-trees of the shared Git directory, which no worker can write.
set -euo pipefail

cd "$(dirname "$0")/.."
# A hook in a worktree exports GIT_DIR and friends. The tests run git in
# temporary repositories and would write into this repository instead.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_PREFIX GIT_COMMON_DIR

fast=false
unless_passed=false
case "${1:-}" in
"") ;;
--fast) fast=true ;;
--unless-passed) unless_passed=true ;;
*)
	echo "usage: scripts/check.sh [--fast | --unless-passed]" >&2
	exit 1
	;;
esac

readonly record_seconds=86400
record="$(git rev-parse --path-format=absolute --git-common-dir)/checked-trees"

# Prints what the check depends on: the committed tree, the Go version and the
# platform. Prints nothing when the working tree differs from the commit,
# because the tests would then cover something else.
checked_state() {
	local changes tree platform
	changes=$(git status --porcelain -uall) && [ -z "$changes" ] || return 0
	tree=$(git rev-parse --verify --quiet 'HEAD^{tree}') || return 0
	platform=$(go env GOVERSION GOOS GOARCH | paste -sd ' ' -) || return 0
	echo "$tree $platform"
}

state=""
if ! $fast; then
	state=$(checked_state)
fi
if $unless_passed && [ -n "$state" ] && [ -f "$record" ]; then
	oldest=$(($(date +%s) - record_seconds))
	passed=$(awk -v state="$state" -v oldest="$oldest" \
		'{ at = $1; sub(/^[0-9]+ /, ""); if ($0 == state && at >= oldest) last = at } END { print last }' "$record")
	if [ -n "$passed" ]; then
		echo "This tree passed the full check at $(date -r "$passed" '+%H:%M' 2>/dev/null || date -d "@$passed" '+%H:%M'); not testing it again. scripts/check.sh runs the tests anyway."
		exit 0
	fi
fi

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

# Record it only if nothing changed while the tests ran.
if [ -n "$state" ] && [ "$(checked_state)" = "$state" ]; then
	recent=""
	if [ -f "$record" ]; then
		recent=$(tail -n 50 "$record")
	fi
	printf '%s\n' ${recent:+"$recent"} "$(date +%s) $state" >"$record.$$"
	mv -f "$record.$$" "$record"
fi
