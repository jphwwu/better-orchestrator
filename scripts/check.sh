#!/bin/bash
# Run the checks a change must pass before it reaches main: gofmt, go vet and
# the tests. The integration tests run after the other packages instead of
# beside them: under the load of the sandbox tests, the Codex runtime they
# start can miss its startup wait. They run in several processes at once
# (shards): every integration test owns its state directory, repository and
# service, so the tests of one process never meet those of another.
#
# Usage: scripts/check.sh [--fast | --unless-passed]
#   --fast           gofmt and go vet only (the pre-commit hook)
#   --unless-passed  skip everything when exactly this tree passed the full
#                    check within the last day (the pre-push hook). A push
#                    that failed on the network need not test it again.
#
# CHECK_INTEGRATION_SHARDS sets how many go test processes run the integration
# tests (default 4; 1 runs them in one process).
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

# An ignored worktree can appear as a directory (with a trailing slash)
# even with the *.go pathspec. Only exempt registered checkouts under
# directories that Go skips when expanding ./...
in_nested_worktree() {
	local root=$1 path=$2 field dir found=false
	while IFS= read -r -d '' field; do
		[[ $field == "worktree $root/"* ]] || continue
		dir=${field#"worktree $root/"}
		[[ $path == "$dir/"* ]] || continue
		case "/$dir/" in
		*/.*/* | */_*/* | */testdata/*) [ -f "$dir/.git" ] && found=true ;;
		esac
	done
	$found
}

no_ignored_go_files() {
	local root path
	root=$(pwd -P) || return 1
	git ls-files -oi --exclude-standard -z -- '*.go' | while IFS= read -r -d '' path; do
		git worktree list --porcelain -z | in_nested_worktree "$root" "$path" || return 1
	done
}

# Prints what the check depends on: the committed tree, the Go version and the
# platform. Prints nothing when the tests would cover something else than the
# commit: other files, also ignored Go files, or options that change what go
# test runs.
checked_state() {
	local changes tree platform
	changes=$(git status --porcelain -uall) && [ -z "$changes" ] && no_ignored_go_files || return 0
	[ -z "$(go env GOFLAGS)" ] && [ -z "$(go env GOWORK)" ] || return 0
	tree=$(git rev-parse --verify --quiet 'HEAD^{tree}') || return 0
	platform=$(go env GOVERSION GOOS GOARCH | paste -sd ' ' -) || return 0
	echo "$tree $platform"
}

# Prints the records of the last day without those of the state $1.
other_records() {
	[ -f "$record" ] || return 0
	awk -v state="$1" -v now="$(date +%s)" -v age="$record_seconds" \
		'$1 ~ /^[0-9]+$/ && $1 + 0 <= now && $1 + 0 >= now - age { line = $0; sub(/^[0-9]+ /, ""); if ($0 != state) print line }' "$record"
}

# Prints when the state $1 passed within the last day.
passed_at() {
	[ -f "$record" ] || return 0
	awk -v state="$1" -v now="$(date +%s)" -v age="$record_seconds" \
		'$1 ~ /^[0-9]+$/ && $1 + 0 <= now && $1 + 0 >= now - age { at = $1; sub(/^[0-9]+ /, ""); if ($0 == state) last = at } END { print last }' "$record"
}

# Replaces the records with the ones on stdin.
write_records() {
	cat >"$record.$$"
	mv -f "$record.$$" "$record"
}

state=""
if ! $fast; then
	state=$(checked_state)
fi
if [ -n "$state" ]; then
	if $unless_passed; then
		passed=$(passed_at "$state")
		if [ -n "$passed" ]; then
			echo "This tree passed the full check at $(date -r "$passed" '+%H:%M' 2>/dev/null || date -d "@$passed" '+%H:%M'); not testing it again. scripts/check.sh runs the tests anyway."
			exit 0
		fi
	fi
	# A run that fails takes back an earlier pass.
	other_records "$state" | write_records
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
# Trim source paths for this check's builds. Keep the caller's GOFLAGS intact
# for the checked-tree decision and for Go commands launched by test fixtures.
go vet -trimpath ./...

if $fast; then
	exit 0
fi

echo "== go test (all packages but ./integration)"
# The tests of internal/core run side by side (t.Parallel). Eight at a time
# keep them from starving the timing tests of the other packages, which run
# at the same moment. Give the growing core suite the same package deadline
# as the integration suite; the individual tests retain their own deadlines.
go test -trimpath -count=1 -timeout 20m -parallel 8 $(go list ./... | grep -v '/integration$')

echo "== go test ./integration"
shards=${CHECK_INTEGRATION_SHARDS:-4}
case "$shards" in
'' | *[!0-9]* | 0) echo "CHECK_INTEGRATION_SHARDS must be a positive number" >&2; exit 1 ;;
esac
# The names of the tests; a package that lists none (or one go cannot list) runs
# as a whole.
tests=""
if [ "$shards" -gt 1 ]; then
	tests=$(go test -trimpath -list '^Test' ./integration | grep '^Test' || true)
fi
if [ -z "$tests" ]; then
	# The package runs about ten minutes, longer than go test's default timeout.
	go test -trimpath -count=1 -timeout 20m ./integration
else
	scratch=$(mktemp -d)
	# Job control gives every shard a process group of its own, so that an
	# interrupted check ends the shard together with the test programs and
	# services below it instead of leaving them to run for up to 20 minutes.
	set -m
	stop_shards() {
		local pid
		for pid in ${pids[@]+"${pids[@]}"}; do
			kill -TERM -- "-$pid" 2>/dev/null || kill -TERM "$pid" 2>/dev/null || true
		done
		pids=()
	}
	trap 'stop_shards; rm -rf "$scratch"' EXIT
	trap 'stop_shards; exit 130' INT
	trap 'stop_shards; exit 143' TERM
	# Every shard takes each shards-th test, so the slow tests spread out.
	for ((shard = 0; shard < shards; shard++)); do
		pattern=$(awk -v shards="$shards" -v shard="$shard" '(NR - 1) % shards == shard { names = names (names == "" ? "" : "|") $0 } END { print "^(" names ")$" }' <<<"$tests")
		go test -trimpath -count=1 -timeout 20m -run "$pattern" ./integration >"$scratch/shard-$shard.log" 2>&1 &
		pids[shard]=$!
	done
	failed=false
	for ((shard = 0; shard < shards; shard++)); do
		status=0
		wait "${pids[shard]}" || status=$?
		# The shard has ended: the exit trap must not signal its PID, which
		# may be someone else's by now.
		unset 'pids[shard]'
		if [ "$status" -eq 0 ]; then
			echo "integration shard $((shard + 1)) of $shards: ok"
		else
			failed=true
			echo "integration shard $((shard + 1)) of $shards FAILED:"
			cat "$scratch/shard-$shard.log"
		fi
	done
	# Every shard has ended: the exit trap must not signal PIDs that may be
	# someone else's by now.
	pids=()
	if $failed; then
		exit 1
	fi
fi

# Record it only if nothing changed while the tests ran.
if [ -n "$state" ] && [ "$(checked_state)" = "$state" ]; then
	{
		other_records "$state"
		echo "$(date +%s) $state"
	} | write_records
fi
