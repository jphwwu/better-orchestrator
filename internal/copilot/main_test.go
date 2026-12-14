package copilot

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// TestMain lets the test binary act as the fake Copilot CLI.
func TestMain(m *testing.M) {
	copilottest.RunIfRequested()
	copilottest.DisableRealCLI()
	os.Exit(m.Run())
}

// fixture runs the backend against the fake Copilot CLI, in a temporary
// HOME, with a log of everything the fake received.
type fixture struct {
	t        *testing.T
	log      string
	home     string
	checkout string
}

func newFixture(t *testing.T, scenario ...string) *fixture {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	copilottest.Install(t, executable)
	t.Setenv("HOME", t.TempDir())
	f := &fixture{t: t, log: filepath.Join(t.TempDir(), "fake.log"), home: filepath.Join(t.TempDir(), "copilot-home", "worker-1"), checkout: t.TempDir()}
	// An open can fail before the fake notes its home.
	t.Cleanup(func() { copilottest.Unlock(f.home) })
	copilottest.Set(t, copilottest.LogVariable, f.log)
	copilottest.Set(t, copilottest.ScenarioVariable, strings.Join(scenario, ","))
	return f
}

// state is the state directory that holds the home.
func (f *fixture) state() string { return filepath.Dir(filepath.Dir(f.home)) }

func (f *fixture) descriptor(model string) worker.Descriptor {
	return worker.Descriptor{
		Runtime: "copilot", Role: worker.ReadOnly, Repository: f.checkout, ModelSettings: worker.ModelSettings{Model: model}, RuntimeHome: f.home,
		StateDirectories: []string{f.state()},
	}
}

func (f *fixture) open(d worker.Descriptor, history string) (worker.Session, worker.OpenInfo, error) {
	f.t.Helper()
	startup, cancel := context.WithTimeout(f.t.Context(), worker.StartupTimeout)
	defer cancel()
	return Backend{}.Open(f.t.Context(), startup, d, f.checkout, history)
}

// observed collects what a request reports.
type observed struct {
	mu     sync.Mutex
	tools  []runtime.ToolUpdate
	models []string
	usage  []worker.RequestUsage
	events int
}

func (o *observed) request(f *fixture, d worker.Descriptor, task string, cancel context.Context) worker.Request {
	return worker.Request{
		WorkerID: "worker-1", RequestID: "request-" + strings.Fields(task)[0], Task: task, Service: f.t.Context(), Cancel: cancel,
		Descriptor: d, Checkout: f.checkout,
		ObserveTool: func(update runtime.ToolUpdate) { o.mu.Lock(); o.tools = append(o.tools, update); o.mu.Unlock() },
		ObserveModel: func(model string) {
			o.mu.Lock()
			o.models = append(o.models, model)
			o.mu.Unlock()
		},
		ObserveRequestUsage: func(usage worker.RequestUsage) { o.mu.Lock(); o.usage = append(o.usage, usage); o.mu.Unlock() },
		ObserveEvent:        func() { o.mu.Lock(); o.events++; o.mu.Unlock() },
	}
}

// logEntry is one line of the fake's log: a start or a received message.
type logEntry struct {
	Args []string `json:"args"`
	Home string   `json:"home"`
	PID  int      `json:"pid"`
	// Settings is the home's settings.json when the process started.
	Settings string `json:"settings"`
	// Variables are the names of its environment.
	Variables []string        `json:"variables"`
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params"`
	Result    json.RawMessage `json:"result"`
	Error     json.RawMessage `json:"error"`
}

func (f *fixture) entries() []logEntry {
	f.t.Helper()
	file, err := os.Open(f.log)
	if err != nil {
		f.t.Fatal(err)
	}
	defer file.Close()
	var entries []logEntry
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 1<<24)
	for scanner.Scan() {
		var entry logEntry
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			f.t.Fatal(err)
		}
		entries = append(entries, entry)
	}
	return entries
}

// rawEntries are the lines of the fake's log.
func (f *fixture) rawEntries() [][]byte {
	f.t.Helper()
	data, err := os.ReadFile(f.log)
	if err != nil {
		f.t.Fatal(err)
	}
	var lines [][]byte
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		lines = append(lines, []byte(line))
	}
	return lines
}

// starts are the fake processes that started.
func (f *fixture) starts() []logEntry {
	return slices.DeleteFunc(f.entries(), func(entry logEntry) bool { return entry.Args == nil })
}

// prompts are the texts of the prompts the fake received, without the
// question for the sandbox policy that every open asks.
func (f *fixture) prompts() []string {
	var texts []string
	for _, entry := range f.entries() {
		if entry.Method != "session/prompt" {
			continue
		}
		var params struct {
			Prompt []struct {
				Text string `json:"text"`
			} `json:"prompt"`
		}
		if err := json.Unmarshal(entry.Params, &params); err != nil || len(params.Prompt) != 1 {
			f.t.Fatalf("prompt %s", entry.Params)
		}
		if params.Prompt[0].Text == copilottest.PolicyCommand {
			continue
		}
		texts = append(texts, params.Prompt[0].Text)
	}
	return texts
}

// waitGone waits until a process no longer exists.
func waitGone(t *testing.T, pid int, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for processExists(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("process %d still runs after %s", pid, within)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
