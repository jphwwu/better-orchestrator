package copilot

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Pin is the Copilot CLI release the runtime was measured against. Later
// patch releases of the same minor line are accepted as well: Homebrew's cask
// updates Copilot CLI by itself, so an exact pin refused every worker after
// the next update. An older release, a prerelease or another minor line is
// refused until it is measured: its ACP messages may differ. --no-auto-update
// keeps a running worker's binary at the release it started with.
const Pin = "1.0.125"

// Only this release was measured to title imported stdio MCP calls
// "<server>-<tool>". A supported release need not use that title.
const measuredStdioMCPTitleRelease = "1.0.129"

// releasePattern finds a release such as 1.0.124-3 in the output of
// copilot --version, which prints "GitHub Copilot CLI 1.0.125." (measured).
// The release initialize reports is checked again at every open.
var releasePattern = regexp.MustCompile(`\d+\.\d+\.\d+(?:-[0-9A-Za-z]+(?:\.[0-9A-Za-z]+)*)?`)

// versionTimeout bounds copilot --version before a worker's start.
const versionTimeout = 20 * time.Second

// ReleaseOf returns the release named in the output of copilot --version, or
// "" when it names none.
func ReleaseOf(output string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(output), "\n")
	return releasePattern.FindString(line)
}

// CheckVersion refuses a Copilot CLI whose --version output names a release
// that is not supported, naming both.
func CheckVersion(output string) error {
	release := ReleaseOf(output)
	if release == "" {
		return fmt.Errorf("could not read the Copilot CLI release from %q; Better Orchestrator needs Copilot CLI %s or a later %s patch", strings.TrimSpace(output), Pin, minorLine(Pin))
	}
	return checkRelease("copilot --version", release)
}

// checkRelease refuses a release that is neither the pin nor a later patch
// of its minor line; source says where it was read.
func checkRelease(source, release string) error {
	if supported(release) {
		return nil
	}
	return fmt.Errorf("%s reports Copilot CLI %s, but Better Orchestrator is built for Copilot CLI %s or a later %s patch; %s", source, release, Pin, minorLine(Pin), ReleaseFix(release))
}

// UpdateCommand updates Copilot CLI to its newest release.
const UpdateCommand = "copilot update (installed with Homebrew: brew upgrade --cask copilot-cli)"

// ReleaseFix says what to do about an unsupported release: a release of an
// older or the pinned line, prerelease or not, is updated; a later minor or
// major line needs a build of Better Orchestrator that was measured with it.
func ReleaseFix(release string) string {
	// A prerelease of an older or the pinned line is fixed by an update too.
	base, _, _ := strings.Cut(release, "-")
	got, ok := parseRelease(base)
	pin, _ := parseRelease(Pin)
	if ok && (got[0] < pin[0] || got[0] == pin[0] && got[1] <= pin[1]) {
		return "update it: " + UpdateCommand
	}
	return "Better Orchestrator was not measured with it; install a " + minorLine(Pin) + " release from " + Pin + " on, or update Better Orchestrator once it supports " + release
}

// supported reports whether release is the pin or a later patch release of
// the same major and minor version. Prereleases are not supported.
func supported(release string) bool {
	got, ok := parseRelease(release)
	if !ok {
		return false
	}
	pin, _ := parseRelease(Pin)
	return got[0] == pin[0] && got[1] == pin[1] && got[2] >= pin[2]
}

// parseRelease splits a plain MAJOR.MINOR.PATCH release; a prerelease suffix
// or any other form is not a release.
func parseRelease(release string) ([3]int, bool) {
	var parts [3]int
	fields := strings.Split(release, ".")
	if len(fields) != 3 {
		return parts, false
	}
	for i, field := range fields {
		number, err := strconv.Atoi(field)
		if err != nil || number < 0 || field != strconv.Itoa(number) {
			return parts, false
		}
		parts[i] = number
	}
	return parts, true
}

// minorLine is "1.0" for release "1.0.125".
func minorLine(release string) string {
	if i := strings.LastIndex(release, "."); i >= 0 {
		return release[:i]
	}
	return release
}

// installedRelease runs path --version and returns the release it names, or
// an error when it names none or one that is not supported. The sandbox
// policy opens the skills of exactly this release.
func installedRelease(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	output, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return "", fmt.Errorf("could not read the Copilot CLI release with %s --version: %w", path, err)
	}
	if err := CheckVersion(string(output)); err != nil {
		return "", err
	}
	return ReleaseOf(string(output)), nil
}
