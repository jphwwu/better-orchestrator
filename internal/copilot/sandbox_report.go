package copilot

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The kinds of access a report lists paths for.
const (
	readOnly  = "Read-only"
	readWrite = "Read-write"
	denied    = "Denied"
)

// configuredSection repeats the settings Copilot read. Its lists are
// indented one level deeper, below commonPolicy.
const (
	configuredSection = "Configured filesystem (session configuration)"
	commonPolicy      = "  All OSes (common):"
)

// reportSections are the sections of a report, every one exactly once.
var reportSections = []string{
	configuredSection, "Effective configured paths", "System", "Current session", "Copilot home", "Personal skill roots",
	"Dev tools", "Network", "Capabilities", "Notes", "Authentication",
}

// policyReport is the answer to policyCommand.
type policyReport struct {
	checkout string
	sections map[string]reportSection
}

type reportSection struct {
	// paths are the listed paths by access.
	paths map[string][]string
	// statements are the other lines.
	statements []string
}

var (
	sectionTitle = regexp.MustCompile("^\x1b\\[1m([^\x1b]+):\x1b\\[22m$")
	pathsTitle   = regexp.MustCompile(`^( +)(Read-only|Read-write|Denied) paths \((\d+)\):$`)
)

// parsePolicyReport reads the layout Copilot CLI 1.0.125 prints and nothing
// else: a line, a section or a count it does not expect is an error, because
// it could be access this parser does not understand.
func parsePolicyReport(text string) (policyReport, error) {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	checkout, found := strings.CutPrefix(lines[0], policyReportStart)
	if !found || len(lines) < 2 || lines[1] != "  Execution OS: macOS" {
		return policyReport{}, errors.New("its answer is no policy report for macOS")
	}

	report := policyReport{checkout: checkout, sections: map[string]reportSection{}}
	name, indent := "", ""
	for rest := lines[2:]; len(rest) != 0; {
		line := rest[0]
		rest = rest[1:]
		if line == "" {
			name = ""
			continue
		}
		if title := sectionTitle.FindStringSubmatch(line); title != nil {
			if name != "" || !slices.Contains(reportSections, title[1]) {
				return policyReport{}, fmt.Errorf("its report has an unknown section %q", title[1])
			}
			if _, twice := report.sections[title[1]]; twice {
				return policyReport{}, fmt.Errorf("its report has the section %q twice", title[1])
			}
			name, indent = title[1], "  "
			report.sections[name] = reportSection{paths: map[string][]string{}}
			if name == configuredSection {
				if len(rest) == 0 || rest[0] != commonPolicy {
					return policyReport{}, fmt.Errorf("its report has an unknown layout under %q", name)
				}
				rest, indent = rest[1:], "    "
			}
			continue
		}

		section, known := report.sections[name]
		if !known {
			return policyReport{}, fmt.Errorf("its report has an unknown line %q", line)
		}
		if title := pathsTitle.FindStringSubmatch(line); title != nil && title[1] == indent {
			count, err := strconv.Atoi(title[3])
			if _, twice := section.paths[title[2]]; err != nil || twice || count > len(rest) {
				return policyReport{}, fmt.Errorf("its report lists the %s paths under %q wrongly", strings.ToLower(title[2]), name)
			}
			paths := []string{}
			for _, entry := range rest[:count] {
				path, ok := strings.CutPrefix(entry, indent+"  ")
				if !ok || !strings.HasPrefix(path, "/") || slices.Contains(paths, path) {
					return policyReport{}, fmt.Errorf("its report has %q among the %s paths under %q", entry, strings.ToLower(title[2]), name)
				}
				paths = append(paths, path)
			}
			section.paths[title[2]] = paths
			rest = rest[count:]
			continue
		}
		statement, ok := strings.CutPrefix(line, indent)
		if !ok || strings.HasPrefix(statement, " ") {
			return policyReport{}, fmt.Errorf("its report has an unknown line %q under %q", line, name)
		}
		section.statements = append(section.statements, statement)
		report.sections[name] = section
	}
	return report, nil
}
