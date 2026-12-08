# Documentation screenshots

The images in `docs/images/` are PNG captures of `better-orchestrator demo` in a real terminal set to 120 columns × 34 rows. The demo uses fictional workers, fixed durations, the default theme, and platform-specific shortcut labels. It runs offline with all data in memory.

## Regenerate them

On macOS with iTerm2 and Xcode, run from the repository root:

```sh
scripts/screenshots/capture.sh
```

The script builds the binary, opens the demo once per scene in a new iTerm2 window of 120 × 34, presses the keys for the scene, captures only that window with `screencapture`, and closes it. The terminal that runs the script needs Screen Recording permission in System Settings → Privacy & Security. The pictures use your iTerm2 profile's font and colors, so check them before you commit.

| Image | Scene | Keys from a fresh start |
| --- | --- | --- |
| `watch.png` | A worker at work, with command output expanded | none |
| `answer.png` | A worker question | ↓, then F4 |
| `result.png` | A finished worker with an unread reply | ↓ twice |
| `keys.png` | The key help | `?` |
