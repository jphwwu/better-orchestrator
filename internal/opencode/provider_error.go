package opencode

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// maxProviderMessage caps the provider text that reaches status and the TUI.
const maxProviderMessage = 300

var (
	// A line that looks like a request or response header carrying a secret.
	secretHeaderLine = regexp.MustCompile(`(?im)^[ \t]*[A-Za-z0-9-]*(?:auth|key|token|secret|cookie|password|credential)[A-Za-z0-9-]*[ \t]*:.*$`)
	bearerToken      = regexp.MustCompile(`(?i)\b(bearer|basic)[ \t:]+[A-Za-z0-9._~+/=-]{6,}`)
	urlCredentials   = regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.-]*://)[^/\s@]+@`)
	bareCredentials  = regexp.MustCompile(`[^\s/@:]+:[^\s/@]+@`)
	// Names containing a secret word, also JSON-quoted ("apiKey": "...").
	secretAssignment = regexp.MustCompile(`(?i)\b([\w-]*(?:key|token|secret|password|passwd|authorization))["']?[ \t]*[=:][ \t]*("[^"]*"|'[^']*'|\S+)`)
	knownKeyShapes   = regexp.MustCompile(`\b(?:sk[-_][A-Za-z0-9_-]{8,}|gh[pousr]_[A-Za-z0-9]{16,}|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{20,}|xox[abp]-[A-Za-z0-9-]{10,}|eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*)`)
	opaqueToken      = regexp.MustCompile(`[A-Za-z0-9_+=-]{32,}`)
)

// providerMessage reduces an error message from the model provider to a single
// readable line that is safe to show: header-like lines, bearer tokens,
// credentials in URLs, key-shaped strings and long opaque tokens are removed,
// and the length is capped. Provider errors may echo request headers.
func providerMessage(raw string) string {
	text := secretHeaderLine.ReplaceAllString(raw, "")
	text = bearerToken.ReplaceAllString(text, "$1 [redacted]")
	text = urlCredentials.ReplaceAllString(text, "$1")
	text = bareCredentials.ReplaceAllString(text, "")
	text = secretAssignment.ReplaceAllString(text, "$1=[redacted]")
	text = knownKeyShapes.ReplaceAllString(text, "[redacted]")
	text = opaqueToken.ReplaceAllStringFunc(text, func(candidate string) string {
		if len(candidate) < 40 && strings.IndexFunc(candidate, unicode.IsDigit) < 0 {
			return candidate
		}

		return "[redacted]"
	})

	text = strings.Join(strings.Fields(text), " ")
	if runes := []rune(text); len(runes) > maxProviderMessage {
		text = string(runes[:maxProviderMessage]) + "…"
	}

	return text
}

// withProviderHint names the OpenCode Go model when an `opencode/` model fails
// on billing that only the OpenCode Go provider covers.
func withProviderHint(err error, model string) error {
	provider, id, _ := strings.Cut(model, "/")
	if err == nil || provider != "opencode" || id == "" || !strings.Contains(strings.ToLower(err.Error()), "opencode go") {
		return err
	}

	return fmt.Errorf("%w. `%s` bills OpenCode Models credits; this account has OpenCode Go. Did you mean `opencode-go/%s`?", err, model, id)
}

// checkProviderCoverage fails a start whose provider the profile does not
// connect, naming the providers it does connect. A signed-out profile uses
// OpenCode's public catalog, and providers authenticated through a cloud SDK
// credential chain cannot be checked from local metadata.
func checkProviderCoverage(provider string, known map[string]struct{}, sdkChain bool) error {
	if len(known) == 0 || sdkChain {
		return nil
	}

	if _, covered := known[providerIntegration(provider)]; covered || provider == "opencode" {
		return nil
	}

	connected := make([]string, 0, len(known))
	for id := range known {
		connected = append(connected, id)
	}
	slices.Sort(connected)

	return &NotConnectedError{message: "OpenCode provider `" + provider + "` is not connected on this account (connected: " +
		strings.Join(connected, ", ") + "); choose a provider/model from a connected provider or run opencode auth login " + provider}
}

// NotConnectedError says that the profile certainly has no login for a
// provider, as opposed to a check that could not run.
type NotConnectedError struct{ message string }

func (e *NotConnectedError) Error() string { return e.message }
