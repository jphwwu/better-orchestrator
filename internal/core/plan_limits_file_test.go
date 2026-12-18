package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/claudecode"
)

func writeRawPlanLimits(t *testing.T, root, content string) {
	t.Helper()
	path := filepath.Join(root, PlanLimitsFileName)
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func atClock(service *Service, offset time.Duration) *Service {
	service.now = func() time.Time { return quotaClock.Add(offset) }
	return service
}

func TestTwoServicesWritingAtTheSameTimeLeaveAValidFileWithTheNewerRead(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	older, newer := atClock(quotaService(t, root), -time.Minute), atClock(quotaService(t, root), 0)

	var wait sync.WaitGroup
	for _, writer := range []struct {
		service *Service
		used    int
		kind    claudecode.RateLimitType
	}{{older, 10, claudecode.FiveHour}, {newer, 90, claudecode.SevenDay}} {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for range 25 {
				writer.service.recordPlanLimits(codexLimits(writer.used, time.Hour), false)
				writer.service.recordClaudePlanLimits(claudecode.PlanLimits{writer.kind: {Status: claudecode.Allowed, Utilization: ptr(0.5)}})
			}
		}()
	}
	wait.Wait()

	readPlanLimitsFile(t, root)
	reader := quotaService(t, root)
	report := reportOf(t, reader)
	if used := limitOf(t, sourceOf(t, report, "codex"), "primary").UsedPercent; used == nil || *used != 90 {
		t.Errorf("codex used = %v, want the newer read (90)", used)
	}
	claude := sourceOf(t, report, "claude-code")
	limitOf(t, claude, "five_hour")
	limitOf(t, claude, "seven_day")
	if len(report.Notes) != 0 {
		t.Errorf("notes = %v", report.Notes)
	}
}

func TestOlderReadNeverReplacesANewerOne(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	atClock(quotaService(t, root), 0).recordPlanLimits(codexLimits(90, time.Hour), false)

	atClock(quotaService(t, root), -time.Hour).recordPlanLimits(codexLimits(10, time.Hour), false)

	used := limitOf(t, sourceOf(t, reportOf(t, quotaService(t, root)), "codex"), "primary").UsedPercent
	if used == nil || *used != 90 {
		t.Errorf("used = %v, want 90", used)
	}
}

func TestBrokenPlanLimitsFileIsIgnoredWithANoteAndReplacedByTheNextWrite(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeRawPlanLimits(t, root, `{"codex": {"read_at": `)

	service := quotaService(t, root)
	report := reportOf(t, service)

	if sourceOf(t, report, "codex").Status != "no-data" || len(report.Notes) != 1 || !strings.Contains(report.Notes[0], "broken") {
		t.Errorf("report = %+v", report)
	}
	service.recordPlanLimits(codexLimits(30, time.Hour), false)
	readPlanLimitsFile(t, root)
	if again := reportOf(t, quotaService(t, root)); len(again.Notes) != 0 || sourceOf(t, again, "codex").Status != "available" {
		t.Errorf("after the next write: %+v", again)
	}
}

func TestEntryOfTheWrongShapeIsIgnoredAndTheOthersAreRead(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeRawPlanLimits(t, root, `{"version":1,"codex":"nonsense","claude":{"five_hour":{"used_percent":12.5,"read_at":"`+quotaClock.Format(time.RFC3339)+`"}}}`)

	report := reportOf(t, quotaService(t, root))

	if len(report.Notes) != 1 || !strings.Contains(report.Notes[0], "codex entry") {
		t.Errorf("notes = %v", report.Notes)
	}
	if used := limitOf(t, sourceOf(t, report, "claude-code"), "five_hour").UsedPercent; used == nil || *used != 12.5 {
		t.Errorf("claude used = %v", used)
	}
}

func TestFileOfAnOlderBuildWithoutAVersionIsRead(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeRawPlanLimits(t, root, `{"codex":{"read_at":"`+quotaClock.Format(time.RFC3339)+`","primary":{"used_percent":20,"duration_minutes":300}}}`)

	report := reportOf(t, quotaService(t, root))

	if used := limitOf(t, sourceOf(t, report, "codex"), "primary").UsedPercent; used == nil || *used != 20 || len(report.Notes) != 0 {
		t.Errorf("report = %+v", report)
	}
}

func TestFileOfANewerBuildIsReadAndItsUnknownKeysSurviveTheNextWrite(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeRawPlanLimits(t, root, `{"version":7,"gemini":{"used":3},"codex":{"read_at":"`+quotaClock.Format(time.RFC3339)+
		`","future_field":true,"primary":{"used_percent":20,"duration_minutes":300,"new_thing":1}}}`)
	service := quotaService(t, root)

	report := reportOf(t, service)
	if used := limitOf(t, sourceOf(t, report, "codex"), "primary").UsedPercent; used == nil || *used != 20 || len(report.Notes) != 1 || !strings.Contains(report.Notes[0], "newer build") {
		t.Fatalf("report = %+v", report)
	}

	service.recordClaudePlanLimits(claudecode.PlanLimits{claudecode.FiveHour: {Status: claudecode.Allowed}})
	document := readPlanLimitsFile(t, root)
	var version int
	if _, kept := document["gemini"]; !kept || json.Unmarshal(document["version"], &version) != nil || version != planLimitsFileVersion {
		t.Errorf("document = %v: the unknown key must stay and the version is this build's", document)
	}
}

func TestPlanLimitsFileIsPrivate(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	quotaService(t, root).recordPlanLimits(codexLimits(30, time.Hour), false)

	info, err := os.Stat(filepath.Join(root, PlanLimitsFileName))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("mode = %v, %v", info.Mode(), err)
	}
}

func TestPlanLimitsFileOthersCanWriteIsIgnoredWithANote(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeRawPlanLimits(t, root, `{"codex":{"read_at":"`+quotaClock.Format(time.RFC3339)+`","primary":{"used_percent":20}}}`)
	if err := os.Chmod(filepath.Join(root, PlanLimitsFileName), 0666); err != nil {
		t.Fatal(err)
	}

	report := reportOf(t, quotaService(t, root))

	if sourceOf(t, report, "codex").Status != "no-data" || len(report.Notes) != 1 {
		t.Errorf("report = %+v", report)
	}
}
