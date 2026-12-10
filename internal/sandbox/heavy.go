package sandbox

import "strings"

// heavyPrograms load the machine for minutes: builds and tests with
// xcodebuild and the simulator through simctl (xcrun simctl included).
var heavyPrograms = map[string]bool{"xcodebuild": true, "simctl": true}

// HeavyCommand reports a heavy command: any token of it, also inside a
// quoted script ("bash -c 'cd app && xcodebuild test'"), names xcodebuild or
// simctl. A wrapper that calls them (make test, a script) is not recognized.
// Check commands are heavy whatever they run; the caller knows those.
func HeavyCommand(command string) bool {
	tokens := strings.FieldsFunc(command, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || strings.ContainsRune(`'"`+"`"+`;&|()<>{}$\`, r)
	})
	for _, token := range tokens {
		if heavyPrograms[programName(token)] {
			return true
		}
	}
	return false
}
