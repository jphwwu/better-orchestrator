package copilot

import (
	"fmt"
	"regexp"
	"strings"
)

// Pin is the Copilot CLI release the runtime was measured against. Another
// release, older or newer, is refused until it is measured: its ACP messages
// may differ. --no-auto-update keeps a running worker's binary at the pin.
const Pin = "1.0.124-3"

// releasePattern finds a release such as 1.0.124-3 in the output of
// copilot --version. How that output reads is not recorded (assumed: it
// names the release somewhere on its first line); the release initialize
// reports is checked again at every open.
var releasePattern = regexp.MustCompile(`\d+\.\d+\.\d+(?:-[0-9A-Za-z]+(?:\.[0-9A-Za-z]+)*)?`)

// ReleaseOf returns the release named in the output of copilot --version, or
// "" when it names none.
func ReleaseOf(output string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(output), "\n")
	return releasePattern.FindString(line)
}

// CheckVersion refuses a Copilot CLI whose --version output names another
// release than the pin, naming both.
func CheckVersion(output string) error {
	release := ReleaseOf(output)
	if release == "" {
		return fmt.Errorf("could not read the Copilot CLI release from %q; Better Orchestrator needs Copilot CLI %s", strings.TrimSpace(output), Pin)
	}
	return checkRelease("copilot --version", release)
}

// checkRelease refuses a release other than the pin; source says where it
// was read.
func checkRelease(source, release string) error {
	if release == Pin {
		return nil
	}
	return fmt.Errorf("%s reports Copilot CLI %s, but Better Orchestrator is built for Copilot CLI %s; install %s", source, release, Pin, Pin)
}
