#!/bin/bash
# Rebuild bin/better-orchestrator from this checkout and restart the shared
# service on the new build, but only while no worker is busy.
#
# Usage: scripts/update-service.sh [--wait]
#   --wait  wait until no worker is busy (at most 2 hours)
#           instead of stopping with exit code 2.
#
# On macOS the new build is signed before it is installed (see
# sign_new_build); BETTER_ORCHESTRATOR_SIGN_IDENTITY names the identity, and
# codesign gets at most 60 seconds (BETTER_ORCHESTRATOR_CODESIGN_SECONDS).
#
# After a restart, wait up to two minutes for a response from the new build.
# An unconfirmed restart leaves the service running for a repeat check.
#
# Exit codes: 0 the service runs the current build (or none ran; a command that
# starts one from then on runs it, and a start already under way is checked by
# running this again), 1 an error (including a service that runs another
# executable than this checkout's bin/better-orchestrator, which is never
# stopped, and a new build that cannot be signed or cannot restore the
# history, which is never installed), 2 workers are busy and nothing was
# restarted.
#
# A worker can still start between the last check and the restart; the
# restart then interrupts it like any other service restart.
set -euo pipefail

# How long codesign may take; BETTER_ORCHESTRATOR_CODESIGN_SECONDS overrides it.
readonly codesign_limit_seconds="${BETTER_ORCHESTRATOR_CODESIGN_SECONDS:-60}"

root=$(cd "$(dirname "$0")/.." && pwd -P)
bin="$root/bin/better-orchestrator"
# The same state directory the CLI uses, so the script checks and restarts the
# service the CLI talks to.
state="${BETTER_ORCHESTRATOR_STATE_DIR:-$HOME/.better-orchestrator}"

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
mkdir -p "$root/bin"
staging=$(mktemp -d "$root/bin/.bo-update.XXXXXX")
trap 'rm -rf "$staging"' EXIT
new_bin="$staging/.bo-new"
# Stamp the ordinary Go linker build ID into the final candidate. This
# distinguishes changes within one dirty revision. Only the link changes
# on the second build.
(cd "$root" && go build -o "$new_bin" ./cmd/better-orchestrator)
build_id=$(go tool buildid "$new_bin")
if [[ ! "$build_id" =~ ^[a-zA-Z0-9_/-]+$ ]]; then
	echo "Not updated; the candidate has no valid Go build ID." >&2
	exit 1
fi
(cd "$root" && go build -ldflags "-X github.com/jphwwu/better-orchestrator/internal/local.checkoutBuildID=$build_id" -o "$new_bin" ./cmd/better-orchestrator)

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

# The candidate serializes installation and restart in the state directory.
# It inspects the service directly, so a readiness check cannot start one.
BETTER_ORCHESTRATOR_STATE_DIR="$state" "$new_bin" serve --activate-checkout-build "$bin" "$wait_for_idle"
