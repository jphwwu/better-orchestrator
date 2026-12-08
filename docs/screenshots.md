# Documentation screenshots

Run this command from the repository root to regenerate every screenshot in `docs/images/`.

```sh
go test -count=1 ./internal/tui -run '^TestDocumentationScreenshots$' -args -update-screenshots
```

The test renders the TUI's `View()` with fictional workers, a fixed clock, the Midnight theme, and macOS shortcut labels. It converts the terminal colors and styles to SVG text and backgrounds. The fixture lives in [documentation_screenshots_test.go](../internal/tui/documentation_screenshots_test.go) and needs neither a running service nor a state directory. A normal test run compares the rendered bytes with the committed SVGs. Commit the updated images when an intended TUI change alters them.
