package core

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

var testEnvironmentAssignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

var testInspectionFlags = map[string][]string{
	"cargo":   {"--list"},
	"ctest":   {"-N", "--show-only", "--print-labels"},
	"dotnet":  {"-t"},
	"go":      {"-c", "-n", "-exec", "-list", "-test.list", "-test.help"},
	"gradle":  {"-m"},
	"gradlew": {"-m"},
	"make":    {"-n", "--just-print", "--recon", "-q", "--question", "-t", "--touch"},
	"py.test": {"-V"},
	"pytest":  {"-V"},
}

type testCommand struct {
	identified, standalone, canVerifyCheckout bool
}

func identifyTestCommand(command string) testCommand {
	command = strings.TrimSpace(command)
	fields := strings.Fields(command)
	if len(fields) >= 3 {
		switch filepath.Base(fields[0]) {
		case "sh", "bash", "zsh":
			if fields[1] == "-c" || fields[1] == "-lc" {
				command = strings.TrimSpace(command[len(fields[0]):])
				command = strings.TrimSpace(command[len(fields[1]):])
				if len(command) < 2 || command[0] != '\'' && command[0] != '"' || command[len(command)-1] != command[0] {
					return testCommand{}
				}
				command = command[1 : len(command)-1]
			}
		}
	}

	// A compound command can identify the test it starts with, but its exit
	// code belongs to the entire shell expression.
	shellOperator := strings.IndexAny(command, "\n\r;&|<>`$")
	if shellOperator >= 0 {
		return testCommand{identified: testInvocation(testProgramWords(strings.Fields(command[:shellOperator])))}
	}

	words, literal := sandbox.LiteralCommandWords(command)
	if !literal {
		return testCommand{identified: testInvocation(testProgramWords(strings.Fields(command))), standalone: true}
	}

	fields = testProgramWords(words)
	identified := testInvocation(fields)
	return testCommand{identified: identified, standalone: true, canVerifyCheckout: identified && !usesPrebuiltTests(fields)}
}

func testProgramWords(fields []string) []string {
	return envCommandWords(skipTestAssignments(fields))
}

func envCommandWords(fields []string) []string {
	if len(fields) > 0 && filepath.Base(fields[0]) == "env" {
		return skipTestAssignments(fields[1:])
	}
	return fields
}

func skipTestAssignments(fields []string) []string {
	for len(fields) > 0 && testEnvironmentAssignment.MatchString(fields[0]) {
		fields = fields[1:]
	}

	return fields
}

func testInvocation(fields []string) bool {
	return testCheckName(fields) != ""
}

// testCheckName returns an allowlisted label without paths or arguments.
func testCheckName(fields []string) string {
	if len(fields) == 0 {
		return ""
	}

	program := filepath.Base(fields[0])
	arguments := fields[1:]
	if (program == "python" || program == "python3") && len(arguments) >= 2 && arguments[0] == "-m" {
		module := arguments[1]
		if (module == "pytest" || module == "unittest") && runsTests(module, arguments[2:]) {
			return program + " -m " + module
		}
		return ""
	}

	if !runsTests(program, arguments) {
		return ""
	}

	switch program {
	case "pytest", "py.test", "jest", "ctest":
		return program
	case "vitest":
		if len(arguments) == 0 || !slices.Contains([]string{"list", "bench", "init"}, arguments[0]) {
			return program
		}
	}

	if len(arguments) == 0 {
		return ""
	}

	action := arguments[0]
	switch program {
	case "go", "cargo", "dotnet", "make", "gradle", "gradlew", "mvn", "mvnw", "bun":
		if action == "test" {
			return program + " test"
		}
	case "swift":
		if action == "test" && (len(arguments) == 1 || arguments[1] != "list") {
			return "swift test"
		}
	case "npm", "pnpm", "yarn":
		if action == "test" {
			return program + " test"
		}
		if action == "run" && len(arguments) > 1 && arguments[1] == "test" {
			return program + " run test"
		}
	case "xcodebuild":
		action := arguments[len(arguments)-1]
		if action == "test" || action == "test-without-building" {
			return program + " " + action
		}
	}
	return ""
}

// A checkout snapshot cannot establish the provenance of a prebuilt test.
func usesPrebuiltTests(fields []string) bool {
	var skipBuildFlag string
	switch filepath.Base(fields[0]) {
	case "ctest":
		return true
	case "xcodebuild":
		return fields[len(fields)-1] == "test-without-building"
	case "swift":
		skipBuildFlag = "--skip-build"
	case "dotnet":
		skipBuildFlag = "--no-build"
	default:
		return false
	}

	return slices.ContainsFunc(fields[1:], func(argument string) bool {
		flag, _, _ := strings.Cut(argument, "=")
		return flag == skipBuildFlag
	})
}

func runsTests(program string, arguments []string) bool {
	goTestBinaryArgs := false
	for _, argument := range arguments {
		flag, value, _ := strings.Cut(argument, "=")
		flag = strings.Trim(flag, `"'`)
		switch flag {
		case "-h", "-help", "--help", "-version", "--version", "-dry-run", "--dry-run", "--dryRun",
			"--collect-only", "--collectonly", "--co", "--fixtures", "--fixtures-per-test", "--markers", "--setup-only", "--setup-plan",
			"--listTests", "--showConfig", "--clearCache", "--list-tests", "--no-run":
			return false
		}

		if program == "go" && strings.HasPrefix(flag, "-") {
			flag = "-" + strings.TrimLeft(flag, "-")
			switch flag {
			case "-args":
				goTestBinaryArgs = true
			case "-c", "-n", "-exec":
				value = strings.Trim(value, `"'`)
				disabled := flag != "-exec" && (value == "false" || value == "0")
				if goTestBinaryArgs || disabled {
					continue
				}
			}
		}

		if slices.Contains(testInspectionFlags[program], flag) {
			return false
		}
	}

	return true
}
