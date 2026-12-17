#!/bin/bash
# Rebuild bin/better-orchestrator from this checkout and restart the shared
# service on the new build, but only while no worker is busy.
#
# Usage: scripts/update-service.sh [--wait]
#   --wait  poll every 30 seconds until no worker is busy (at most 2 hours)
#           instead of stopping with exit code 2.
#
# On macOS the new build is signed before it is installed (see
# sign_new_build); BETTER_ORCHESTRATOR_SIGN_IDENTITY names the identity, and
# codesign gets at most 60 seconds (BETTER_ORCHESTRATOR_CODESIGN_SECONDS).
#
# Exit codes: 0 the service runs the current build (or none runs; the next
# command starts it), 1 an error (including a service that runs another
# executable than this checkout's bin/better-orchestrator, which is never
# stopped, and a new build that cannot be signed or cannot restore the
# history, which is never installed), 2 workers are busy and nothing was
# restarted.
#
# A worker can still start between the last check and the restart; the
# restart then interrupts it like any other service restart.
set -euo pipefail

readonly wait_poll_seconds=30
readonly wait_limit_seconds=7200
readonly stop_attempts=60 # at 0.5 seconds each
# How long codesign may take; BETTER_ORCHESTRATOR_CODESIGN_SECONDS overrides it.
readonly codesign_limit_seconds="${BETTER_ORCHESTRATOR_CODESIGN_SECONDS:-60}"

root=$(cd "$(dirname "$0")/.." && pwd -P)
bin="$root/bin/better-orchestrator"
new_bin="$root/bin/.bo-new"
# The same state directory the CLI uses, so the script checks and restarts the
# service the CLI talks to.
state="${BETTER_ORCHESTRATOR_STATE_DIR:-$HOME/.better-orchestrator}"
pid_file="$state/service.pid"

wait_for_idle=false
case "${1:-}" in
"") ;;
--wait) wait_for_idle=true ;;
*)
	echo "usage: $0 [--wait]" >&2
	exit 1
	;;
esac
if [ $# -gt 1 ]; then
	echo "usage: $0 [--wait]" >&2
	exit 1
fi

# The shared service runs the main checkout's binary, so only that checkout,
# on main, may rebuild it. A worktree would build a binary nobody runs.
main_checkout=$(git -C "$root" worktree list --porcelain | sed -n '1s/^worktree //p')
main_checkout=$(cd "$main_checkout" && pwd -P)
if [ "$root" != "$main_checkout" ] || [ "$(git -C "$root" branch --show-current)" != main ]; then
	echo "Run this from the main checkout on main: $main_checkout/scripts/update-service.sh" >&2
	exit 1
fi

echo "== Build $(git -C "$root" log --oneline -1)"
trap 'rm -f "$new_bin"' EXIT
(cd "$root" && go build -o "$new_bin" ./cmd/better-orchestrator)

# The Keychain recognizes a program by its code signature. Sign the new build
# with a stable identity, so the service reads the OpenCode Go and OpenRouter
# keys that set-key stored without asking again after each update. The
# identity comes from BETTER_ORCHESTRATOR_SIGN_IDENTITY, else it is the first
# valid Apple Development identity of the login Keychain; without one the
# build is signed ad-hoc. The identity's name names a person, so it is never
# printed. A failed or timed-out signature stops the update before anything
# is replaced.
sign_new_build() {
	[ "$(uname -s)" = Darwin ] || return 0
	local identity="${BETTER_ORCHESTRATOR_SIGN_IDENTITY:-}" kind="signed with Apple Development identity"
	if [ -z "$identity" ]; then
		identity=$(security find-identity -v -p codesigning 2>/dev/null |
			sed -n 's/^ *[0-9][0-9]*) \([0-9A-Fa-f]\{40\}\) "Apple Development: .*/\1/p' | head -n 1) || identity=""
	fi
	if [ -z "$identity" ]; then
		identity=- kind=ad-hoc
	fi
	# The hardened runtime (--options runtime, without entitlements) makes dyld
	# ignore DYLD_INSERT_LIBRARIES and the like, so a worker cannot load its own
	# library into the binary the Keychain trusts and read the keys through it.
	# codesign may wait for a prompt about the identity's private key, and
	# agents run this script unattended, so it gets a time limit.
	codesign --force --sign "$identity" --options runtime --identifier com.jphwwu.better-orchestrator "$new_bin" >/dev/null 2>&1 &
	local signer=$! ticks=0 limit_ticks=$((codesign_limit_seconds * 10))
	while kill -0 "$signer" 2>/dev/null; do
		if [ "$ticks" -ge "$limit_ticks" ]; then
			kill "$signer" 2>/dev/null || true
			sleep 1
			kill -KILL "$signer" 2>/dev/null || true
			wait "$signer" 2>/dev/null || true
			echo "Not updated; codesign did not finish within $codesign_limit_seconds seconds ($kind), perhaps waiting for a Keychain prompt. The installed binary and the running service stay as they are." >&2
			exit 1
		fi
		sleep 0.1
		ticks=$((ticks + 1))
	done
	if ! wait "$signer"; then
		echo "Not updated; codesign could not sign the new build ($kind). The installed binary and the running service stay as they are." >&2
		exit 1
	fi
	echo "== Signature: $kind"
	if [ "$kind" = ad-hoc ]; then
		echo "Signed ad-hoc: the Keychain asks again for the OpenCode Go and OpenRouter keys after each rebuild; set BETTER_ORCHESTRATOR_SIGN_IDENTITY or install an Apple Development certificate to avoid it."
	fi
}
sign_new_build

# The new build reads the history the way its service start would, before
# anything replaces the binary or stops the service. The check takes no lock
# and writes nothing. It fails when a start would fail or would close a worker
# the running service holds open, and names the workers and record files.
echo "== Check that the new build restores the history"
if ! BETTER_ORCHESTRATOR_STATE_DIR="$state" "$new_bin" serve --check-history; then
	echo "Not restarted; the new build cannot restore the history in $state. The installed binary and the running service stay as they are." >&2
	exit 1
fi

# The hash of a binary's code as its signature records it. A signature with an
# identity carries its signing time, so two signatures of the same build
# differ as files while this hash stays the same.
code_hash() {
	codesign -d -vvv "$1" 2>&1 | sed -n 's/^CDHash=//p'
}

# Reports whether the new build is the installed one: the same code under the
# same signature on macOS, the same bytes elsewhere.
same_build() {
	[ -e "$bin" ] || return 1
	if [ "$(uname -s)" = Darwin ]; then
		local new old
		new=$(code_hash "$new_bin") || return 1
		old=$(code_hash "$bin") || return 1
		[ -n "$new" ] && [ "$new" = "$old" ]
	else
		cmp -s "$new_bin" "$bin"
	fi
}

# An unchanged build keeps the old file and its time, so a service started
# after it counts as current. The rename leaves a replaced file to the
# processes that still run it.
if ! same_build; then
	mv -f "$new_bin" "$bin"
fi

# Prints the absolute real path of a file, resolving symlinks in its directory
# and in the file itself.
real_path() {
	local path=$1 dir
	while [ -L "$path" ]; do
		dir=$(cd "$(dirname "$path")" && pwd -P)
		path=$(readlink "$path")
		case "$path" in
		/*) ;;
		*) path="$dir/$path" ;;
		esac
	done
	dir=$(cd "$(dirname "$path")" 2>/dev/null && pwd -P) || return 1
	echo "$dir/$(basename "$path")"
}

# Prints the absolute path of the executable a process runs. ps shows the path
# as it was typed (./bin/better-orchestrator), so ask the kernel instead:
# /proc on Linux, lsof on macOS. The first text-segment entry of lsof is the
# main executable; it keeps its path when the file was replaced by a rebuild.
process_executable() {
	local pid=$1 exe
	if [ -e "/proc/$pid/exe" ]; then
		exe=$(readlink "/proc/$pid/exe") || return 1
	else
		exe=$(lsof -a -p "$pid" -d txt -Fn 2>/dev/null | sed -n 's/^n//p' | head -n 1)
	fi
	[ -n "$exe" ] || return 1
	real_path "$exe"
}

running_pid() {
	local pid
	pid=$(cat "$pid_file" 2>/dev/null) || return 1
	[ -n "$pid" ] && kill -0 "$pid" 2>/dev/null && ps -o command= -p "$pid" | grep -q 'better-orchestrator serve' || return 1
	echo "$pid"
}

if ! pid=$(running_pid); then
	echo "No shared service runs. The next command starts it on the new build."
	exit 0
fi

# Never stop a process that is not this checkout's service: the pid file may be
# stale, or another checkout's service may use the same state directory.
want_exe=$(real_path "$bin")
if ! have_exe=$(process_executable "$pid"); then
	echo "Not restarted; could not tell which executable pid $pid runs (expected $want_exe)." >&2
	exit 1
fi
if [ "$have_exe" != "$want_exe" ]; then
	echo "Not restarted; pid $pid runs $have_exe, not this checkout's $want_exe." >&2
	exit 1
fi

# The service writes its pid file when it starts.
if [ "$pid_file" -nt "$bin" ]; then
	echo "The service (pid $pid) already runs the current build."
	exit 0
fi

# The new build names the busy workers with the rule update and doctor use:
# a worker is idle when it is ready, failed or closed and belongs to no
# active correction loop. Plain list names only the workers of the calling
# conversation, and the restart interrupts those of every conversation. A
# worker list that cannot be read counts as busy.
busy_workers() {
	local list
	list=$("$bin" list --all) || return 1
	"$bin" serve --busy-workers <<<"$list"
}

deadline=$((SECONDS + wait_limit_seconds))
while true; do
	busy=$(busy_workers) || {
		echo "Not restarted; the worker list could not be read." >&2
		exit 1
	}
	[ -z "$busy" ] && break
	if ! $wait_for_idle || [ "$SECONDS" -ge "$deadline" ]; then
		echo "Not restarted; these workers are busy:"
		echo "$busy"
		exit 2
	fi
	sleep "$wait_poll_seconds"
done

echo "== Restart the shared service (pid $pid)"
# Another session's update may have stopped it in the meantime. The checks
# below then look at the service that runs now.
kill "$pid" 2>/dev/null || true
for _ in $(seq 1 "$stop_attempts"); do
	kill -0 "$pid" 2>/dev/null || break
	sleep 0.5
done
if kill -0 "$pid" 2>/dev/null; then
	echo "The old service (pid $pid) did not stop within 30 seconds." >&2
	exit 1
fi

"$bin" list >/dev/null || true
new_pid=$(running_pid) || {
	echo "The new service did not start; see $state/service.log." >&2
	exit 1
}
# A shared MCP process or a CLI call of another build may have started the
# service in the gap. A service that runs another executable is not this
# update's result, so say so loudly instead of reporting success.
if ! new_exe=$(process_executable "$new_pid"); then
	echo "The service (pid $new_pid) started, but the executable it runs could not be read (expected $want_exe)." >&2
	exit 1
fi
if [ "$new_exe" != "$want_exe" ]; then
	echo "The service restarted on the wrong build: pid $new_pid runs $new_exe, not this checkout's $want_exe." >&2
	echo "Stop it (kill $new_pid) and run this script again." >&2
	exit 1
fi
echo "The service runs the new build (pid $new_pid). Reopen open TUIs if they do not reconnect."
