#!/bin/zsh
# Captures the documentation screenshots in docs/images from `better-orchestrator demo`.
# Needs macOS, iTerm2, Xcode's swiftc, and Screen Recording permission for the
# terminal that runs this script.
set -euo pipefail

repo=${0:A:h:h:h}
work=$(mktemp -d)
trap 'rm -rf $work' EXIT
out=$repo/docs/images
mkdir -p $out

echo "== Build the demo binary and the window finder"
(cd $repo && go build -o $work/better-orchestrator ./cmd/better-orchestrator)
swiftc -O ${0:A:h}/window-id.swift -o $work/window-id

open_demo() {
  osascript <<APPLESCRIPT
tell application "iTerm2"
  activate
  set demoWindow to (create window with default profile command "$work/better-orchestrator demo")
  tell current session of demoWindow
    set columns to 120
    set rows to 34
  end tell
end tell
APPLESCRIPT
  sleep 2
}

# Sends an escape sequence such as "[B" (Down) or "OS" (F4) to the demo.
press_escape() {
  osascript -e "tell application \"iTerm2\" to tell current session of current window to write text (ASCII character 27) & \"$1\" newline no"
  sleep 0.6
}

press_text() {
  osascript -e "tell application \"iTerm2\" to tell current session of current window to write text \"$1\" newline no"
  sleep 0.6
}

capture() {
  sleep 1
  screencapture -x -o -l "$($work/window-id iTerm)" $out/$1.png
  osascript -e 'tell application "iTerm2" to close current window'
  sleep 1
  echo "   $out/$1.png"
}

echo "== Worker at work"
open_demo
capture watch

echo "== Worker question"
open_demo
press_escape "[B"
press_escape "OS"
capture answer

echo "== Finished worker with an unread reply"
open_demo
press_escape "[B"
press_escape "[B"
capture result

echo "== Key help"
open_demo
press_text "?"
capture keys
