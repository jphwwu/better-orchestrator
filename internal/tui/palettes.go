package tui

import (
	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

type palette struct {
	base, ink, bar, tab, border, muted, code, text  lipgloss.TerminalColor
	accent, selection, cursor                       lipgloss.TerminalColor
	success, running, warning, interrupted, failure lipgloss.TerminalColor
	coordinator, user, groupAccent, selectedRow     lipgloss.TerminalColor
}

func adaptive(light, dark string) lipgloss.AdaptiveColor {
	return lipgloss.AdaptiveColor{Light: light, Dark: dark}
}

var themes = [...]theme{
	// Catppuccin Latte and Mocha, selected from the terminal background.
	newTheme(local.ThemeAuto, "Auto", palette{
		base: adaptive("#eff1f5", "#1e1e2e"), ink: adaptive("#dce0e8", "#11111b"),
		bar: adaptive("#e6e9ef", "#181825"), tab: adaptive("#ccd0da", "#313244"),
		border: adaptive("#bcc0cc", "#45475a"), muted: adaptive("#8c8fa1", "#7f849c"),
		code: adaptive("#6c6f85", "#a6adc8"), text: adaptive("#4c4f69", "#cdd6f4"),
		accent: adaptive("#8839ef", "#cba6f7"), selection: adaptive("#7287fd", "#b4befe"),
		cursor: adaptive("#dc8a78", "#f5e0dc"), success: adaptive("#40a02b", "#a6e3a1"),
		running: adaptive("#1e66f5", "#89b4fa"), warning: adaptive("#df8e1d", "#f9e2af"),
		interrupted: adaptive("#fe640b", "#fab387"), failure: adaptive("#d20f39", "#f38ba8"),
		coordinator: adaptive("#04a5e5", "#89dceb"), user: adaptive("#ea76cb", "#f5c2e7"),
		groupAccent: adaptive("#176E87", "#78DDEA"), selectedRow: adaptive("#DFE9F0", "#242F40"),
	}),
	newTheme(local.ThemeMidnight, "Midnight", palette{
		base: lipgloss.Color("#101828"), ink: lipgloss.Color("#0B1220"),
		bar: lipgloss.Color("#0B1323"), tab: lipgloss.Color("#1C2B41"),
		border: lipgloss.Color("#526984"), muted: lipgloss.Color("#9BADCA"),
		code: lipgloss.Color("#B4C6DE"), text: lipgloss.Color("#E4EDFA"),
		accent: lipgloss.Color("#70DBF2"), selection: lipgloss.Color("#9CB7FF"),
		cursor: lipgloss.Color("#D9E8FF"), success: lipgloss.Color("#71E4B0"),
		running: lipgloss.Color("#9CB7FF"), warning: lipgloss.Color("#F9D183"),
		interrupted: lipgloss.Color("#FFA878"), failure: lipgloss.Color("#FF9CA8"),
		coordinator: lipgloss.Color("#78DDEA"), user: lipgloss.Color("#C9AFFA"),
		groupAccent: lipgloss.Color("#78DDEA"), selectedRow: lipgloss.Color("#15283A"),
	}),
	newTheme(local.ThemeEmber, "Ember", palette{
		base: lipgloss.Color("#201817"), ink: lipgloss.Color("#1C100B"),
		bar: lipgloss.Color("#1A1312"), tab: lipgloss.Color("#352722"),
		border: lipgloss.Color("#785C50"), muted: lipgloss.Color("#BBA59C"),
		code: lipgloss.Color("#D6BBB0"), text: lipgloss.Color("#F6E6DC"),
		accent: lipgloss.Color("#F5AE79"), selection: lipgloss.Color("#E8C097"),
		cursor: lipgloss.Color("#FFE6CB"), success: lipgloss.Color("#B9D99A"),
		running: lipgloss.Color("#B9B9F5"), warning: lipgloss.Color("#FFD675"),
		interrupted: lipgloss.Color("#F5A981"), failure: lipgloss.Color("#FF9F9D"),
		coordinator: lipgloss.Color("#FFBF98"), user: lipgloss.Color("#F5AECE"),
		groupAccent: lipgloss.Color("#80D7DF"), selectedRow: lipgloss.Color("#302827"),
	}),
	newTheme(local.ThemeForest, "Forest", palette{
		base: lipgloss.Color("#14201C"), ink: lipgloss.Color("#0B1B13"),
		bar: lipgloss.Color("#0F1915"), tab: lipgloss.Color("#22362D"),
		border: lipgloss.Color("#567767"), muted: lipgloss.Color("#A3BFB0"),
		code: lipgloss.Color("#B3CCBD"), text: lipgloss.Color("#E2F1E8"),
		accent: lipgloss.Color("#8BE0B2"), selection: lipgloss.Color("#9CD8D4"),
		cursor: lipgloss.Color("#D7F2D5"), success: lipgloss.Color("#C0E884"),
		running: lipgloss.Color("#94D5EA"), warning: lipgloss.Color("#E9D889"),
		interrupted: lipgloss.Color("#F2AE83"), failure: lipgloss.Color("#FFA5AA"),
		coordinator: lipgloss.Color("#8AE4CC"), user: lipgloss.Color("#D9BCF4"),
		groupAccent: lipgloss.Color("#81DCD8"), selectedRow: lipgloss.Color("#20342E"),
	}),
	newTheme(local.ThemePaper, "Paper", palette{
		base: lipgloss.Color("#F9F7F1"), ink: lipgloss.Color("#FFFFFF"),
		bar: lipgloss.Color("#EEEAE2"), tab: lipgloss.Color("#E2E5EC"),
		border: lipgloss.Color("#768498"), muted: lipgloss.Color("#556174"),
		code: lipgloss.Color("#45566E"), text: lipgloss.Color("#242F40"),
		accent: lipgloss.Color("#244CA0"), selection: lipgloss.Color("#3C5385"),
		cursor: lipgloss.Color("#354E89"), success: lipgloss.Color("#286340"),
		running: lipgloss.Color("#245891"), warning: lipgloss.Color("#89540E"),
		interrupted: lipgloss.Color("#8A4727"), failure: lipgloss.Color("#A32D40"),
		coordinator: lipgloss.Color("#12616A"), user: lipgloss.Color("#794476"),
		groupAccent: lipgloss.Color("#12616A"), selectedRow: lipgloss.Color("#DCEBF0"),
	}),
}
