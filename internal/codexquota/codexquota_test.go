package codexquota

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const recordedAnswer = `{"rateLimits":{"limitId":"codex","planType":"plus",
	"primary":{"usedPercent":30,"windowDurationMins":300,"resetsAt":1797465600},
	"secondary":{"usedPercent":12,"windowDurationMins":10080,"resetsAt":1797900000},
	"credits":{"hasCredits":true,"unlimited":false,"balance":"17.50"}},
	"rateLimitsByLimitId":{
		"codex":{"limitId":"codex","primary":{"usedPercent":30,"windowDurationMins":300,"resetsAt":1797465600}},
		"codex_other":{"limitName":"GPT-5 Codex Spark","primary":{"usedPercent":5,"windowDurationMins":300,"resetsAt":1797465600}}},
	"individualLimit":{"used":"4.25","limit":20,"unit":"USD"}}`

func TestParseReadsWindowsBucketsCreditsAndTheIndividualLimit(t *testing.T) {
	limits, err := Parse([]byte(recordedAnswer))

	if err != nil {
		t.Fatal(err)
	}
	if limits.PlanType != "plus" || limits.Primary == nil || limits.Primary.UsedPercent != 30 || limits.Primary.DurationMinutes != 300 ||
		!limits.Primary.ResetsAt.Equal(time.Unix(1797465600, 0)) || limits.Secondary == nil || limits.Secondary.UsedPercent != 12 {
		t.Errorf("windows = %+v %+v", limits.Primary, limits.Secondary)
	}
	if len(limits.Buckets) != 2 || limits.Buckets[1].LimitID != "codex_other" || limits.Buckets[1].LimitName != "GPT-5 Codex Spark" ||
		limits.Buckets[1].Primary.UsedPercent != 5 {
		t.Errorf("buckets = %+v", limits.Buckets)
	}
	if limits.Credits == nil || !limits.Credits.HasCredits || limits.Credits.Balance != "17.50" {
		t.Errorf("credits = %+v", limits.Credits)
	}
	if limits.Individual == nil || *limits.Individual.Used != 4.25 || *limits.Individual.Limit != 20 || limits.Individual.Unit != "USD" {
		t.Errorf("individual = %+v", limits.Individual)
	}
}

func TestParseOfAnAnswerWithoutLimitsIsUsageUnavailable(t *testing.T) {
	for name, answer := range map[string]string{
		"empty":     `{}`,
		"null":      `{"rateLimits":null}`,
		"flag":      `{"usageUnavailable":true,"rateLimits":{"primary":{"usedPercent":1}}}`,
		"no window": `{"rateLimits":{"limitId":"codex"}}`,
	} {
		if _, err := Parse([]byte(answer)); !errors.Is(err, ErrUsageUnavailable) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
}

// fakeCodex writes a program that answers like codex app-server in mode. It
// records its own process ID and that of a helper it starts in its process
// group, so a test can check that none outlives the read.
func fakeCodex(t *testing.T, mode string) (binary, pids string) {
	t.Helper()
	dir := t.TempDir()
	binary = filepath.Join(dir, "codex")
	pids = binary + ".pids"
	script := fmt.Sprintf(`#!/bin/sh
sleep 300 </dev/null >/dev/null 2>&1 &
printf '%%s %%s\n' "$!" "$$" > "$0.pids"
exec env CODEXQUOTA_FAKE=%s "%s" -test.run=TestFakeCodex -- "$@"
`, mode, os.Args[0])
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return binary, pids
}

// TestFakeCodex is the body of the fake App Server; it does nothing in a
// normal test run.
func TestFakeCodex(t *testing.T) {
	mode := os.Getenv("CODEXQUOTA_FAKE")
	if mode == "" {
		t.Skip("runs only as the fake App Server")
	}
	if strings.Join(os.Args[len(os.Args)-3:], " ") != "app-server --listen stdio://" {
		os.Exit(3)
	}
	if mode == "exit" {
		os.Exit(1)
	}

	reader := bufio.NewScanner(os.Stdin)
	for reader.Scan() {
		var request struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.Unmarshal(reader.Bytes(), &request)
		if request.ID == nil {
			continue
		}
		if mode == "hang" {
			select {}
		}
		fmt.Println(`{"method":"account/updated","params":{}}`)
		var response string
		switch {
		case request.Method == "initialize":
			response = fmt.Sprintf(`{"id":%d,"result":{"userAgent":"codex"}}`, *request.ID)
		case strings.Contains(string(request.Params), "threadId"):
			response = fmt.Sprintf(`{"id":%d,"error":{"code":-1,"message":"unexpected threadId"}}`, *request.ID)
		case mode == "unavailable":
			response = fmt.Sprintf(`{"id":%d,"error":{"code":-32600,"message":"usage unavailable","data":{"codexErrorInfo":"usageUnavailable"}}}`, *request.ID)
		case mode == "signed-out":
			response = fmt.Sprintf(`{"id":%d,"error":{"code":-32600,"message":"codex account authentication required to read rate limits"}}`, *request.ID)
		default:
			response = fmt.Sprintf(`{"id":%d,"result":%s}`, *request.ID, strings.ReplaceAll(recordedAnswer, "\n", ""))
		}
		fmt.Println(response)
	}
}

// assertNoProcessLeft fails when a process the fake recorded still runs.
func assertNoProcessLeft(t *testing.T, pids string) {
	t.Helper()
	content, err := os.ReadFile(pids)
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(content))
	if len(fields) != 2 || fields[0] == fields[1] {
		t.Fatalf("want distinct helper and server process IDs, got %q", content)
	}
	for _, field := range fields {
		pid, err := strconv.Atoi(field)
		if err != nil || pid <= 1 {
			t.Fatalf("invalid fixture process ID %q", field)
		}
		deadline := time.Now().Add(2 * time.Second)
		for syscall.Kill(pid, 0) == nil {
			if time.Now().After(deadline) {
				t.Errorf("process %d still runs", pid)
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func TestReadAsksTheAppServerWithoutAThreadAndEndsIt(t *testing.T) {
	binary, pids := fakeCodex(t, "ok")

	limits, err := Reader{Binary: binary}.Read(t.Context())

	if err != nil || limits.Primary == nil || limits.Primary.UsedPercent != 30 || len(limits.Buckets) != 2 {
		t.Fatalf("Read = %+v, %v", limits, err)
	}
	assertNoProcessLeft(t, pids)
}

// This server starts no helper. The deadline includes the executable launch,
// so no assertion here depends on the child running before the deadline.
func TestShortReadDeadlineIncludesServerStartup(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexec /bin/sleep 300\n"), 0700); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err := Reader{Binary: binary, Timeout: 300 * time.Millisecond}.Read(t.Context())
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Fatalf("short read took %s, error = %v", time.Since(start), err)
	}
}

func TestReadOfAnAppServerThatNeverAnswersEndsAtTheTimeoutAndKillsIt(t *testing.T) {
	binary, pids := fakeCodex(t, "hang")

	// Leave the fixture time to start both processes even on a busy host.
	start := time.Now()
	_, err := Reader{Binary: binary, Timeout: 2 * time.Second}.Read(t.Context())

	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want the deadline", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("the read took %s", elapsed)
	}
	assertNoProcessLeft(t, pids)
}

func TestReadSaysUsageUnavailableAndNotSignedIn(t *testing.T) {
	for mode, want := range map[string]error{"unavailable": ErrUsageUnavailable, "signed-out": ErrNotSignedIn} {
		binary, pids := fakeCodex(t, mode)
		if _, err := (Reader{Binary: binary}).Read(t.Context()); !errors.Is(err, want) {
			t.Errorf("%s: error = %v, want %v", mode, err, want)
		}
		assertNoProcessLeft(t, pids)
	}
}

func TestReadOfAnAppServerThatExitsOrDoesNotStartFails(t *testing.T) {
	binary, pids := fakeCodex(t, "exit")
	if _, err := (Reader{Binary: binary}).Read(t.Context()); err == nil || !strings.Contains(err.Error(), "ended before it answered") {
		t.Errorf("exit: error = %v", err)
	}
	assertNoProcessLeft(t, pids)

	_, err := Reader{Binary: filepath.Join(t.TempDir(), "missing")}.Read(t.Context())
	if err == nil || !strings.Contains(err.Error(), "start Codex App Server") {
		t.Errorf("missing: error = %v", err)
	}
}
