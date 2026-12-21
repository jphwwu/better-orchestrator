#!/bin/bash
# Check on a new Mac that Copilot workers really work: doctor, the model
# catalog, one read-only worker and one writer with a check, in a temporary
# repository. It uses the shared service of the installed binary and costs a
# few AI credits (about one with claude-haiku-5.5). It needs no checkout.
#
# Usage: copilot-selftest.sh [MODEL]
#   MODEL    a model of the runtime's catalog (default claude-haiku-5.5)
#   RUNTIME  copilot (default) or opencode; OpenCode models carry their
#            provider, as in github-copilot/claude-haiku-5.5
#   BO       the binary (default better-orchestrator on PATH)
set -uo pipefail

runtime=${RUNTIME:-copilot}
prefix=""
[ "$runtime" = opencode ] && prefix=github-copilot/
model=${1:-${prefix}claude-haiku-5.5}
bo=${BO:-better-orchestrator}
workers=()
failed=0

field() { plutil -extract "$1" raw -o - - 2>/dev/null; }
pass() { echo "✓ $1"; }
fail() {
	echo "✗ $1"
	failed=1
}

command -v "$bo" >/dev/null || {
	echo "✗ $bo is not on PATH; set BO to the binary"
	exit 1
}
# Only a directory mktemp made just now is ever removed. It is not in $TMPDIR:
# the sandbox of OpenCode writers hides the user's temporary directory, so
# git status fails in a repository there.
made=$(mktemp -d /private/tmp/copilot-selftest.XXXXXX) && [ -n "$made" ] && directory=$(cd "$made" && pwd -P) || {
	echo "✗ no temporary directory could be made"
	exit 1
}
finish() {
	for id in ${workers[@]+"${workers[@]}"}; do "$bo" close "$id" --wait >/dev/null 2>&1; done
	case "$directory" in
	*/copilot-selftest.??????) rm -rf "$directory" ;;
	esac
}
trap finish EXIT

echo "build: $("$bo" version)"
if "$bo" doctor --offline >"$directory/doctor.txt" 2>&1; then
	pass "doctor"
else
	fail "doctor:"
	grep -A1 '✗' "$directory/doctor.txt"
fi

if ! "$bo" models --runtime "$runtime" --json >"$directory/models.txt" 2>&1; then
	fail "the models of $runtime could not be read:"
	cat "$directory/models.txt"
	exit 1
elif grep -qF "\"$model\"" "$directory/models.txt"; then
	pass "$runtime offers $model"
else
	fail "$runtime does not offer $model; choose one from: $bo models --runtime $runtime"
	exit 1
fi

repository=$directory/repository
git init -q -b main "$repository"
git -C "$repository" config user.name Selftest
git -C "$repository" config user.email selftest@example.invalid
echo "The word of the day is marzipan." >"$repository/notes.txt"
git -C "$repository" add . && git -C "$repository" commit -qm "Add notes"

cap=()
[ "$runtime" = copilot ] && cap=(--max-credits 30)

# run ROLE TASK [OPTIONS]: starts a worker and leaves its final status in $status.
run() {
	local role=$1 task=$2 receipt worker request
	shift 2
	receipt=$("$bo" start --repo "$repository" --runtime "$runtime" --model "$model" --role "$role" --no-questions \
		--name "selftest $role" --conversation-label "Self-test" ${cap[@]+"${cap[@]}"} --task "$task" "$@" 2>"$directory/start.txt")
	worker=$(field worker_id <<<"$receipt")
	request=$(field request_id <<<"$receipt")
	if [ -z "$request" ]; then
		status=""
		fail "$role worker did not start: $receipt $(cat "$directory/start.txt")"
		return 1
	fi
	workers+=("$worker")
	status=$("$bo" wait "$request" --timeout 300 2>/dev/null)
	if [ "$(field status <<<"$status")" != completed ]; then
		fail "$role worker ended $(field status <<<"$status"): $(field error <<<"$status") (request $request)"
		return 1
	fi
}

if run read-only "Read notes.txt and reply with only the word of the day."; then
	if field reply <<<"$status" | grep -qi marzipan; then
		pass "a read-only worker answers ($(field cost.summary <<<"$status"))"
	else
		fail "the read-only worker answered something else: $(field reply <<<"$status")"
	fi
fi

if run writing "Run git status first. Then replace the word marzipan in notes.txt with nougat and commit the change." --check "grep -q nougat notes.txt"; then
	tree=$(field worktree.path <<<"$status")
	branch=$(field worktree.branch <<<"$status")
	if [ "$(field check.status <<<"$status")" = passed ] && git -C "$repository" show "$branch:notes.txt" | grep -q nougat &&
		[ -z "$(git -C "$tree" status --porcelain)" ] && grep -q marzipan "$repository/notes.txt"; then
		pass "a writer edits, passes its check and commits in its own worktree ($(field cost.summary <<<"$status"))"
	else
		fail "the writer finished without a clean commit: $(field reply <<<"$status")"
	fi
fi

[ "$failed" = 0 ] && echo "All checks passed." || echo "Something failed; $bo diagnose REQUEST_ID shows the timeline of a request."
exit "$failed"
