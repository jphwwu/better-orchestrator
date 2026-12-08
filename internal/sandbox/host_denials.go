package sandbox

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Denial is one operation Seatbelt denied a command in the host sandbox.
type Denial struct {
	// Process is the name of the denied program, such as "cat".
	Process string
	// Operation is the Seatbelt operation, such as "file-read-data",
	// "network-outbound" or "mach-lookup".
	Operation string
	// Target is the path, address or service as Seatbelt logs it. Seatbelt
	// writes remote IP addresses as "*", so only the port remains.
	Target string
}

func (d Denial) String() string {
	return strings.TrimSpace(d.Process + ": " + d.Operation + " " + d.Target)
}

// maxDenials caps the denials a run reports; CommandRun.DenialsOmitted
// counts the others.
const maxDenials = 100

// logExecutable is macOS's log command. zsh has a builtin of that name.
const logExecutable = "/usr/bin/log"

// denialLine is a Seatbelt report: "Sandbox: cat(123) deny(1)
// file-read-data /path". Repeated reports of one process start with
// "N duplicate reports for ". A path may contain line breaks.
var denialLine = regexp.MustCompile(`(?s)^(?:\d+ duplicate reports? for )?Sandbox: (.+?)\(\d+\) deny\(\d+\) (\S+)(?: (.*))?$`)

// denialLog collects the Seatbelt reports that carry one run's tag from the
// system log. The sandbox kernel extension sends them, so a sandboxed
// process cannot forge one.
type denialLog struct {
	tag, probe string
	process    *exec.Cmd

	mu      sync.Mutex
	probes  int
	probed  chan struct{}
	denials []Denial
	omitted int
	seen    map[Denial]bool
}

func startDenialLog(tag, probe string) (*denialLog, error) {
	predicate := `sender == "Sandbox" AND eventMessage CONTAINS ` + strconv.Quote(tag)
	process := exec.Command(logExecutable, "stream", "--style", "ndjson", "--predicate", predicate)
	process.Env = []string{"PATH=/usr/bin:/bin"}
	stdout, err := process.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := process.Start(); err != nil {
		return nil, fmt.Errorf("follow the system log for Seatbelt denials: %w", err)
	}

	log := &denialLog{tag: tag, probe: probe, process: process, probed: make(chan struct{}, 1), seen: map[Denial]bool{}}
	go log.read(bufio.NewScanner(stdout))
	return log, nil
}

func (l *denialLog) read(lines *bufio.Scanner) {
	lines.Buffer(make([]byte, 64<<10), 1<<20)
	for lines.Scan() {
		var event struct{ EventMessage string }
		if json.Unmarshal(lines.Bytes(), &event) != nil {
			continue
		}
		message, ok := strings.CutSuffix(event.EventMessage, "\n"+l.tag)
		if !ok {
			continue
		}
		match := denialLine.FindStringSubmatch(message)
		if match == nil {
			continue
		}
		l.record(Denial{Process: match[1], Operation: match[2], Target: match[3]})
	}
}

func (l *denialLog) record(denial Denial) {
	l.mu.Lock()
	defer l.mu.Unlock()

	switch {
	case denial.Target == l.probe:
		l.probes++
		select {
		case l.probed <- struct{}{}:
		default:
		}
	case l.seen[denial]:
	case len(l.denials) == maxDenials:
		l.seen[denial] = true
		l.omitted++
	default:
		l.seen[denial] = true
		l.denials = append(l.denials, denial)
	}
}

// sync makes sure the log has delivered every report made before the call:
// it provokes a tagged denial of the probe file and waits for its report.
// Seatbelt reports reach the log in order.
func (l *denialLog) sync(timeout time.Duration) error {
	l.mu.Lock()
	before := l.probes
	l.mu.Unlock()

	profile := `(version 1)(allow default)(deny file-read-data (literal ` + strconv.Quote(l.probe) + `) (with message ` + strconv.Quote(l.tag) + `))`
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		probe := exec.Command(sandboxExecutable, "-p", profile, "/bin/cat", l.probe)
		probe.Env = []string{"PATH=/usr/bin:/bin"}
		_ = probe.Run()

		select {
		case <-l.probed:
		case <-time.After(250 * time.Millisecond):
		}
		l.mu.Lock()
		arrived := l.probes > before
		l.mu.Unlock()
		if arrived {
			return nil
		}
	}
	return errors.New("the system log did not deliver Seatbelt reports in time")
}

// stop ends the log stream and returns the denials it collected.
func (l *denialLog) stop() ([]Denial, int) {
	_ = l.process.Process.Kill()
	_ = l.process.Wait()

	l.mu.Lock()
	defer l.mu.Unlock()
	return l.denials, l.omitted
}
