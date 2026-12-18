package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/claudecode"
)

func statuslineInput(rateLimits string) []byte {
	return []byte(`{"session_id":"s-1","model":{"id":"claude-opus","display_name":"Opus"},"workspace":{"current_dir":"/Users/me/secret-project"}` +
		rateLimits + `}`)
}

func fullStatusline() []byte {
	return statuslineInput(fmt.Sprintf(`,"rate_limits":{
		"five_hour":{"used_percentage":23.5,"resets_at":%d},
		"seven_day":{"used_percentage":61,"resets_at":%d},
		"spend_limit":{"used_percentage":5,"resets_at":"%s"}}`,
		quotaClock.Add(2*time.Hour).Unix(), quotaClock.Add(72*time.Hour).Unix(), quotaClock.Add(400*time.Hour).Format(time.RFC3339)))
}

func TestStatuslineReporterWritesTheThreeWindowsAndNothingElse(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	written, err := ReportClaudeStatusline(root, fullStatusline(), quotaClock)

	if !written || err != nil {
		t.Fatalf("written = %v, %v", written, err)
	}
	content, _ := os.ReadFile(filepath.Join(root, PlanLimitsFileName))
	for _, private := range []string{"secret-project", "s-1", "Opus"} {
		if strings.Contains(string(content), private) {
			t.Errorf("%s keeps %q: %s", PlanLimitsFileName, private, content)
		}
	}
	source := sourceOf(t, reportOf(t, quotaService(t, root)), QuotaSourceClaude)
	fiveHours, sevenDays, spend := limitOf(t, source, "five_hour"), limitOf(t, source, "seven_day"), limitOf(t, source, "spend_limit")
	if source.Status != QuotaAvailable || *fiveHours.UsedPercent != 23.5 || !fiveHours.ResetsAt.Equal(quotaClock.Add(2*time.Hour)) ||
		*sevenDays.UsedPercent != 61 || *spend.UsedPercent != 5 || !spend.ResetsAt.Equal(quotaClock.Add(400*time.Hour)) || !fiveHours.ReadAt.Equal(quotaClock) {
		t.Fatalf("claude = %+v", source)
	}
}

func TestStatuslineReporterWritesTheWindowsThatAreThere(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	input := statuslineInput(fmt.Sprintf(`,"rate_limits":{"seven_day":{"used_percentage":10,"resets_at":%d}}`, quotaClock.Add(time.Hour).Unix()))

	if written, err := ReportClaudeStatusline(root, input, quotaClock); !written || err != nil {
		t.Fatalf("written = %v, %v", written, err)
	}

	source := sourceOf(t, reportOf(t, quotaService(t, root)), QuotaSourceClaude)
	if len(source.Limits) != 1 || source.Limits[0].Name != "seven_day" {
		t.Fatalf("claude = %+v", source)
	}
}

func TestStatuslineReporterWritesNothingWithoutUsableRateLimits(t *testing.T) {
	t.Parallel()
	past := quotaClock.Add(-time.Minute).Unix()
	for name, input := range map[string][]byte{
		"no rate_limits":   statuslineInput(""),
		"null rate_limits": statuslineInput(`,"rate_limits":null`),
		"broken JSON":      []byte(`{"rate_limits":{"five_hour":`),
		"empty input":      nil,
		"reset passed":     statuslineInput(fmt.Sprintf(`,"rate_limits":{"five_hour":{"used_percentage":99,"resets_at":%d}}`, past)),
		"out of range":     statuslineInput(`,"rate_limits":{"five_hour":{"used_percentage":140}}`),
		"no percentage":    statuslineInput(`,"rate_limits":{"five_hour":{"resets_at":1}}`),
	} {
		root := t.TempDir()
		written, err := ReportClaudeStatusline(root, input, quotaClock)
		if written || err == nil {
			t.Errorf("%s: written = %v, %v", name, written, err)
		}
		if _, statErr := os.Stat(filepath.Join(root, PlanLimitsFileName)); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("%s: a file was written", name)
		}
	}
}

// A window whose reset has passed does not replace the value of a worker.
func TestStatuslineWindowWhoseResetPassedLeavesTheOthersAndTheWorkersValue(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	service := quotaService(t, root)
	service.recordClaudePlanLimits(claudecode.PlanLimits{claudecode.FiveHour: {Status: claudecode.Allowed, Utilization: ptr(0.4), ResetsAt: quotaClock.Add(time.Hour).Unix()}})
	input := statuslineInput(fmt.Sprintf(`,"rate_limits":{"five_hour":{"used_percentage":99,"resets_at":%d},"seven_day":{"used_percentage":7,"resets_at":%d}}`,
		quotaClock.Add(-time.Minute).Unix(), quotaClock.Add(time.Hour).Unix()))

	if written, err := ReportClaudeStatusline(root, input, quotaClock.Add(time.Second)); !written || err != nil {
		t.Fatalf("written = %v, %v", written, err)
	}

	source := sourceOf(t, reportOf(t, quotaService(t, root)), QuotaSourceClaude)
	if used := limitOf(t, source, "five_hour").UsedPercent; used == nil || *used != 40 {
		t.Errorf("five_hour = %v, want the worker's 40", used)
	}
	if used := limitOf(t, source, "seven_day").UsedPercent; used == nil || *used != 7 {
		t.Errorf("seven_day = %v", used)
	}
}

func TestNewestClaudeValueWinsPerWindowBetweenWorkerAndStatusline(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	service := quotaService(t, root)
	service.recordClaudePlanLimits(claudecode.PlanLimits{claudecode.FiveHour: {Utilization: ptr(0.4), ResetsAt: quotaClock.Add(time.Hour).Unix()}})

	if written, _ := ReportClaudeStatusline(root, fullStatusline(), quotaClock.Add(time.Second)); !written {
		t.Fatal("the reporter did not write")
	}
	if used := limitOf(t, sourceOf(t, reportOf(t, quotaService(t, root)), QuotaSourceClaude), "five_hour").UsedPercent; *used != 23.5 {
		t.Errorf("after the statusline: %v, want 23.5", *used)
	}

	service.now = func() time.Time { return quotaClock.Add(time.Minute) }
	service.recordClaudePlanLimits(claudecode.PlanLimits{claudecode.FiveHour: {Utilization: ptr(0.5), ResetsAt: quotaClock.Add(time.Hour).Unix()}})
	if used := limitOf(t, sourceOf(t, reportOf(t, quotaService(t, root)), QuotaSourceClaude), "five_hour").UsedPercent; *used != 50 {
		t.Errorf("after the later worker value: %v, want 50", *used)
	}
}

func TestStatuslineReporterWritesAtMostOnceAMinute(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	first, _ := ReportClaudeStatusline(root, fullStatusline(), quotaClock)
	second, _ := ReportClaudeStatusline(root, fullStatusline(), quotaClock.Add(59*time.Second))
	third, _ := ReportClaudeStatusline(root, fullStatusline(), quotaClock.Add(60*time.Second))

	if !first || second || !third {
		t.Fatalf("writes = %v, %v, %v; want the first and the third", first, second, third)
	}
}

func TestTwoStatuslineReportersAtOnceWriteOneValidFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	var group sync.WaitGroup
	results := make([]bool, 8)
	for index := range results {
		group.Go(func() {
			written, err := ReportClaudeStatusline(root, fullStatusline(), quotaClock)
			if err != nil {
				t.Error(err)
			}
			results[index] = written
		})
	}
	group.Wait()

	writes := 0
	for _, written := range results {
		if written {
			writes++
		}
	}
	if writes != 1 {
		t.Errorf("%d reporters wrote, want one", writes)
	}
	document := readPlanLimitsFile(t, root)
	if document["claude"] == nil {
		t.Errorf("the file lost the windows: %v", document)
	}
}

// An older build of the service, which knows no statusline reporter, writes
// the file at the same time: it keeps the reporter's key, the reporter keeps
// its value, and the file never breaks.
func TestStatuslineReporterBesideAnOlderBuildThatWritesTheFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	var group sync.WaitGroup
	group.Go(func() {
		for step := range 20 {
			olderBuildWrite(t, root, func(document map[string]json.RawMessage) {
				document["codex"] = json.RawMessage(fmt.Sprintf(`{"read_at":"%s","plan_type":"plus"}`, quotaClock.Add(time.Duration(step)*time.Second).Format(time.RFC3339)))
			})
		}
	})
	group.Go(func() {
		for step := range 20 {
			if _, err := ReportClaudeStatusline(root, fullStatusline(), quotaClock.Add(time.Duration(step)*time.Minute)); err != nil {
				t.Error(err)
			}
		}
	})
	group.Wait()

	document := readPlanLimitsFile(t, root)
	if document["claude"] == nil || document["codex"] == nil || document["claude_statusline_written_at"] == nil {
		t.Fatalf("the file lost a key: %v", document)
	}
	var written time.Time
	if err := json.Unmarshal(document["claude_statusline_written_at"], &written); err != nil || !written.Equal(quotaClock.Add(19*time.Minute)) {
		t.Errorf("the reporter's last write is %v, %v", written, err)
	}
}
