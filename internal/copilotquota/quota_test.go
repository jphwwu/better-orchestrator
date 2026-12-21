package copilotquota

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func recordedResult(t *testing.T) []byte {
	t.Helper()
	content, err := os.ReadFile(filepath.Join("testdata", "getquota-free-plan.json"))
	if err != nil {
		t.Fatal(err)
	}

	var recording struct {
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(content, &recording); err != nil {
		t.Fatal(err)
	}

	return recording.Result
}

func TestRecordedFreePlanResponseGivesTheChatSnapshot(t *testing.T) {
	quota, err := Parse(recordedResult(t))

	want := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	if err != nil || quota.Unlimited || quota.RemainingPercent != 99.9 || !quota.ResetsAt.Equal(want) {
		t.Fatalf("Parse = %+v, %v; want 99.9%% left until %s", quota, err, want)
	}
}

func TestPremiumInteractionsWinsWhenThePlanIncludesIt(t *testing.T) {
	result := `{"quotaSnapshots":{
		"chat":{"entitlementRequests":200,"remainingPercentage":10,"hasQuota":true},
		"premium_interactions":{"entitlementRequests":1500,"remainingPercentage":62,"resetDate":"2027-01-01T00:00:00.000Z","hasQuota":true}}}`

	quota, err := Parse([]byte(result))

	if err != nil || quota.RemainingPercent != 62 {
		t.Fatalf("Parse = %+v, %v; want the premium_interactions snapshot", quota, err)
	}
}

func TestFractionalCreditsParse(t *testing.T) {
	result := `{"quotaSnapshots":{"premium_interactions":{
		"entitlementRequests":1500.5,"usedRequests":571.25,"remainingPercentage":61.93,"resetDate":"2027-01-01T00:00:00.000Z","hasQuota":true}}}`

	quota, err := Parse([]byte(result))

	if err != nil || quota.RemainingPercent != 61.93 || quota.ResetsAt.IsZero() {
		t.Fatalf("Parse = %+v, %v; want 61.93%% left with a reset date", quota, err)
	}
}

func TestChatIsUsedOnlyWhenPremiumInteractionsIsMissingOrExcluded(t *testing.T) {
	chat := `"chat":{"entitlementRequests":200,"remainingPercentage":40,"hasQuota":true}`
	for name, snapshots := range map[string]string{
		"missing":  chat,
		"excluded": chat + `,"premium_interactions":{"entitlementRequests":0,"remainingPercentage":0,"hasQuota":false}`,
	} {
		quota, err := Parse([]byte(`{"quotaSnapshots":{` + snapshots + `}}`))
		if err != nil || quota.RemainingPercent != 40 {
			t.Errorf("%s: Parse = %+v, %v; want the chat snapshot", name, quota, err)
		}
	}
}

func TestPremiumInteractionsWithoutHasQuotaIsUsedWhateverItsNumbers(t *testing.T) {
	unlimitedChat := `"chat":{"entitlementRequests":-1,"isUnlimitedEntitlement":true,"remainingPercentage":100}`
	for name, premium := range map[string]string{
		"entitlement 0":         `{"entitlementRequests":0,"remainingPercentage":0}`,
		"entitlement 0, has it": `{"entitlementRequests":0,"remainingPercentage":0,"hasQuota":true}`,
	} {
		quota, err := Parse([]byte(`{"quotaSnapshots":{"premium_interactions":` + premium + `,` + unlimitedChat + `}}`))
		if err != nil || quota.Unlimited || quota.RemainingPercent != 0 {
			t.Errorf("%s: Parse = %+v, %v; want 0%% left, not the unlimited chat snapshot", name, quota, err)
		}
	}
}

func TestOverageShowsZeroPercentLeft(t *testing.T) {
	result := `{"quotaSnapshots":{"premium_interactions":{"entitlementRequests":1500,"usedRequests":1650,"overage":150,"remainingPercentage":-10,"hasQuota":true}}}`

	quota, err := Parse([]byte(result))

	if err != nil || quota.Unlimited || quota.RemainingPercent != 0 {
		t.Fatalf("Parse = %+v, %v; want 0%% left", quota, err)
	}
}

func TestUnlimitedEntitlementIsUnlimited(t *testing.T) {
	for name, result := range map[string]string{
		"minus one": `{"quotaSnapshots":{"premium_interactions":{"entitlementRequests":-1,"remainingPercentage":100}}}`,
		"flag":      `{"quotaSnapshots":{"premium_interactions":{"entitlementRequests":0,"isUnlimitedEntitlement":true,"remainingPercentage":100}}}`,
	} {
		quota, err := Parse([]byte(result))
		if err != nil || !quota.Unlimited || quota.RemainingPercent != 0 {
			t.Errorf("%s: Parse = %+v, %v; want unlimited", name, quota, err)
		}
	}
}

func TestNoUsableSnapshotIsNone(t *testing.T) {
	for name, result := range map[string]string{
		"no snapshots":      `{"quotaSnapshots":{}}`,
		"only completions":  `{"quotaSnapshots":{"completions":{"entitlementRequests":2000,"remainingPercentage":100,"hasQuota":true}}}`,
		"plan has no quota": `{"quotaSnapshots":{"premium_interactions":{"entitlementRequests":0,"remainingPercentage":0,"hasQuota":false}}}`,
		"chat has no quota": `{"quotaSnapshots":{"chat":{"entitlementRequests":0,"remainingPercentage":0,"hasQuota":false}}}`,
	} {
		if quota, err := Parse([]byte(result)); !errors.Is(err, ErrNone) {
			t.Errorf("%s: Parse = %+v, %v; want ErrNone", name, quota, err)
		}
	}

	if _, err := Parse([]byte(`not json`)); err == nil || errors.Is(err, ErrNone) {
		t.Errorf("Parse(garbage) error = %v, want a read error", err)
	}
}

// fakeCLI writes a program that answers like the Copilot CLI with the given
// getQuota result, and records its arguments and the requests it received.
func fakeCLI(t *testing.T, mode string, result []byte) (binary, record string) {
	t.Helper()
	dir := t.TempDir()
	resultPath := filepath.Join(dir, "result.json")
	if err := os.WriteFile(resultPath, result, 0o600); err != nil {
		t.Fatal(err)
	}

	record = filepath.Join(dir, "record.txt")
	binary = filepath.Join(dir, "copilot")
	script := fmt.Sprintf("#!/bin/sh\nexec env COPILOTQUOTA_FAKE=%s COPILOTQUOTA_RESULT=%s COPILOTQUOTA_RECORD=%s %s -test.run=TestFakeCLI -- \"$@\"\n",
		mode, resultPath, record, os.Args[0])
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	return binary, record
}

// TestFakeCLI is the body of the fake Copilot CLI; it does nothing in a normal
// test run.
func TestFakeCLI(t *testing.T) {
	mode := os.Getenv("COPILOTQUOTA_FAKE")
	if mode == "" {
		t.Skip("runs only as the fake CLI")
	}

	result, _ := os.ReadFile(os.Getenv("COPILOTQUOTA_RESULT"))
	record, _ := os.OpenFile(os.Getenv("COPILOTQUOTA_RECORD"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	defer record.Close()
	fmt.Fprintln(record, "args", strings.Join(os.Args[2:], " "))

	reader := bufio.NewReader(os.Stdin)
	for {
		message, err := readMessage(reader)
		if err != nil {
			os.Exit(0)
		}

		var request struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.Unmarshal(message, &request)
		fmt.Fprintln(record, "request", string(message))

		if mode == "hang" {
			select {}
		}
		// A notification first: the client must skip it.
		notification := `{"jsonrpc":"2.0","method":"log","params":{"message":"hello"}}`
		fmt.Printf("Content-Length: %d\r\n\r\n%s", len(notification), notification)

		var response string
		switch {
		case mode == "fail" && request.Method != "connect":
			response = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"error":{"code":-32000,"message":"Not authenticated"}}`, request.ID)
		case request.Method == "connect":
			response = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"ok":true,"protocolVersion":4,"version":"1.0.122"}}`, request.ID)
		default:
			response = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":%s}`, request.ID, result)
		}
		fmt.Printf("Content-Length: %d\r\n\r\n%s", len(response), response)
	}
}

func TestFetchSpeaksTheCLIProtocolWithoutAToken(t *testing.T) {
	binary, record := fakeCLI(t, "ok", recordedResult(t))

	quota, err := Fetch(context.Background(), binary)
	if err != nil || quota.RemainingPercent != 99.9 {
		t.Fatalf("Fetch = %+v, %v; want 99.9%% left", quota, err)
	}

	log, _ := os.ReadFile(record)
	text := string(log)
	for _, want := range []string{"-- --headless --no-auto-update --stdio", `"method":"connect"`, `"method":"account.getQuota"`} {
		if !strings.Contains(text, want) {
			t.Errorf("CLI saw %q, want %q", text, want)
		}
	}
	for _, forbidden := range []string{"gitHubToken", "token", "auth-token", "no-auto-login"} {
		if strings.Contains(text, forbidden) {
			t.Errorf("CLI saw %q, want no %q", text, forbidden)
		}
	}
}

func TestFetchReportsACLIError(t *testing.T) {
	binary, _ := fakeCLI(t, "fail", nil)

	if _, err := Fetch(context.Background(), binary); err == nil || !strings.Contains(err.Error(), "Not authenticated") {
		t.Fatalf("Fetch error = %v, want the CLI's message", err)
	}
}

func TestFetchGivesUpOnACLIThatNeverAnswers(t *testing.T) {
	binary, _ := fakeCLI(t, "hang", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	started := time.Now()
	if _, err := Fetch(ctx, binary); err == nil {
		t.Fatal("Fetch error = nil, want a timeout")
	}
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Fatalf("Fetch took %s, want it to stop with its context", elapsed)
	}
}

func TestFetchWithoutTheCLIFails(t *testing.T) {
	_, err := Fetch(context.Background(), filepath.Join(t.TempDir(), "missing"))

	var pathError *exec.Error
	var fileError *os.PathError
	if err == nil || !errors.As(err, &pathError) && !errors.As(err, &fileError) {
		t.Fatalf("Fetch error = %v, want a start error", err)
	}
}

func TestSignedInReadsTheCurrentAccount(t *testing.T) {
	binary, _ := fakeCLI(t, "ok", []byte(`{"authInfo":{"type":"user","host":"https://github.com"}}`))
	if err := SignedIn(context.Background(), binary); err != nil {
		t.Errorf("SignedIn = %v, want signed in", err)
	}

	for _, answer := range []string{
		`{"authErrors":["no login"]}`, `{"authInfo":null}`, `{}`,
		`{"authInfo":{"type":"token"},"authErrors":["Failed to fetch PAT user login (401): GitHub returned: Bad credentials"]}`,
	} {
		binary, _ = fakeCLI(t, "ok", []byte(answer))
		if err := SignedIn(context.Background(), binary); !errors.Is(err, ErrNotSignedIn) {
			t.Errorf("SignedIn for %s = %v, want not signed in", answer, err)
		}
	}
}

func TestSignedInTreatsAnUnusableAccountResponseAsUnknown(t *testing.T) {
	for _, response := range []string{`[]`, `{"other":1}`, `{"authErrors":["keychain unavailable"]}`} {
		binary, _ := fakeCLI(t, "ok", []byte(response))
		err := SignedIn(t.Context(), binary)
		if err == nil || errors.Is(err, ErrNotSignedIn) {
			t.Errorf("response %s: %v, want an account probe error", response, err)
		}
	}
}

func TestParseKeepsUsedEntitledAndTheSnapshotKeyItCameFrom(t *testing.T) {
	quota, err := Parse(recordedResult(t))

	if err != nil || quota.SnapshotKey != "chat" || quota.Unit != "requests" || quota.Entitled != 200 || quota.Used != 0 || quota.Remaining != 200 ||
		quota.TokenBasedBilling == nil || !*quota.TokenBasedBilling {
		t.Fatalf("Parse = %+v, %v", quota, err)
	}
}

func TestParseNamesPremiumInteractionsAsTheSnapshotKeyAndNeverRemainsNegative(t *testing.T) {
	result := `{"quotaSnapshots":{"premium_interactions":{
		"entitlementRequests":300,"usedRequests":310.5,"remainingPercentage":-3,"hasQuota":true}}}`

	quota, err := Parse([]byte(result))

	if err != nil || quota.SnapshotKey != "premium_interactions" || quota.Used != 310.5 || quota.Entitled != 300 || quota.Remaining != 0 || quota.RemainingPercent != 0 {
		t.Fatalf("Parse = %+v, %v", quota, err)
	}
}
