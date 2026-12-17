package providerquota

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// fakeTransport answers every request from answers by URL and records the
// requests.
type fakeTransport struct {
	answers  map[string]fakeAnswer
	requests []*http.Request
}

type fakeAnswer struct {
	status int
	body   string
	err    error
}

func (f *fakeTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	f.requests = append(f.requests, request)
	answer, found := f.answers[request.URL.String()]
	if !found {
		answer = fakeAnswer{status: http.StatusNotFound}
	}
	if answer.err != nil {
		return nil, answer.err
	}
	return &http.Response{StatusCode: answer.status, Body: io.NopCloser(strings.NewReader(answer.body)), Header: http.Header{}, Request: request}, nil
}

func clientWith(answers map[string]fakeAnswer) (Client, *fakeTransport) {
	transport := &fakeTransport{answers: answers}
	return Client{HTTP: &http.Client{Transport: transport}}, transport
}

func TestOpenCodeGoReadsTheThreeMetersWithTheKeyAsBearer(t *testing.T) {
	client, transport := clientWith(map[string]fakeAnswer{OpenCodeGoUsageURL: {status: 200, body: `{"meters":[
		{"name":"monthly","status":"ok","usedPercent":12.5,"resetsAt":"2027-01-01T00:00:00Z"},
		{"name":"rolling_5h","status":"ok","usedPercent":40,"resetsAt":"2026-12-17T15:00:00Z"},
		{"name":"weekly","status":"warning","usedPercent":81,"resetsAt":1797465600}]}`}})

	meters, err := client.OpenCodeGo(t.Context(), "test-key")

	if err != nil || len(meters) != 3 {
		t.Fatalf("meters = %+v, %v", meters, err)
	}
	if meters[0].Name != "5h" || meters[0].DurationMinutes != 300 || *meters[0].UsedPercent != 40 ||
		!meters[0].ResetsAt.Equal(time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC)) {
		t.Errorf("5h = %+v", meters[0])
	}
	if meters[1].Name != "weekly" || meters[1].Status != "warning" || !meters[1].ResetsAt.Equal(time.Unix(1797465600, 0)) {
		t.Errorf("weekly = %+v", meters[1])
	}
	if meters[2].Name != "monthly" || *meters[2].UsedPercent != 12.5 {
		t.Errorf("monthly = %+v", meters[2])
	}
	if got := transport.requests[0].Header.Get("Authorization"); got != "Bearer test-key" {
		t.Errorf("Authorization = %q", got)
	}
}

func TestOpenCodeGoReadsAnObjectKeyedByMeter(t *testing.T) {
	client, _ := clientWith(map[string]fakeAnswer{OpenCodeGoUsageURL: {status: 200, body: `{"usage":{
		"fiveHour":{"remainingPercent":70,"resets_at":"2026-12-17T15:00:00Z"},
		"week":{"percent":10}}}`}})

	meters, err := client.OpenCodeGo(t.Context(), "test-key")

	if err != nil || len(meters) != 2 || meters[0].Name != "5h" || *meters[0].RemainingPercent != 70 || meters[1].Name != "weekly" {
		t.Fatalf("meters = %+v, %v", meters, err)
	}
}

func TestOpenCodeGoFailuresNeverNameTheKey(t *testing.T) {
	for name, answer := range map[string]fakeAnswer{
		"401":     {status: 401, body: `{"error":"bad key test-key"}`},
		"403":     {status: 403},
		"500":     {status: 500, body: "test-key"},
		"network": {err: errors.New("dial tcp: test-key")},
		"shape":   {status: 200, body: `{"hello":"test-key"}`},
		"garbage": {status: 200, body: `test-key`},
	} {
		client, _ := clientWith(map[string]fakeAnswer{OpenCodeGoUsageURL: answer})
		_, err := client.OpenCodeGo(t.Context(), "test-key")
		if err == nil || strings.Contains(err.Error(), "test-key") {
			t.Errorf("%s: error = %v", name, err)
		}
	}

	client, _ := clientWith(map[string]fakeAnswer{OpenCodeGoUsageURL: {status: 403}})
	if _, err := client.OpenCodeGo(t.Context(), "test-key"); !errors.Is(err, ErrRejected) {
		t.Errorf("403 error = %v, want ErrRejected", err)
	}
	client, _ = clientWith(map[string]fakeAnswer{OpenCodeGoUsageURL: {err: errors.New("offline")}})
	if _, err := client.OpenCodeGo(t.Context(), "test-key"); !errors.As(err, new(NetworkError)) {
		t.Errorf("network error = %v, want NetworkError", err)
	}
}

func TestOpenRouterReadsTheKeyLimitAndTheAccountCredits(t *testing.T) {
	client, transport := clientWith(map[string]fakeAnswer{
		OpenRouterKeyURL: {status: 200, body: `{"data":{"label":"sk-or-v1-test...","limit":20,"limit_remaining":7.5,"limit_reset":"monthly",
			"usage":40,"usage_daily":1,"usage_weekly":4,"usage_monthly":12.5,"is_free_tier":false}}`},
		OpenRouterCredsURL: {status: 200, body: `{"data":{"total_credits":50,"total_usage":42.25}}`},
	})

	answer, err := client.OpenRouter(t.Context(), "test-key")

	if err != nil || answer.Key == nil || answer.Credits == nil {
		t.Fatalf("answer = %+v, %v", answer, err)
	}
	if *answer.Key.Limit != 20 || *answer.Key.LimitRemaining != 7.5 || answer.Key.LimitReset != "monthly" || *answer.Key.UsageMonthly != 12.5 {
		t.Errorf("key = %+v", answer.Key)
	}
	if answer.Credits.Remaining() != 7.75 {
		t.Errorf("credits = %+v", answer.Credits)
	}
	for _, request := range transport.requests {
		if request.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("%s without the bearer", request.URL)
		}
	}
}

func TestOpenRouterKeyWithoutLimitAndCreditsRefusedKeepsTheOtherPart(t *testing.T) {
	client, _ := clientWith(map[string]fakeAnswer{
		OpenRouterKeyURL:   {status: 200, body: `{"data":{"limit":null,"limit_remaining":null,"limit_reset":null,"usage":3}}`},
		OpenRouterCredsURL: {status: 403},
	})

	answer, err := client.OpenRouter(t.Context(), "test-key")

	if err != nil || answer.Key == nil || answer.Key.Limit != nil || answer.Key.LimitReset != "" || !errors.Is(answer.CreditsErr, ErrRejected) {
		t.Fatalf("answer = %+v, %v", answer, err)
	}
}

func TestOpenRouterFailsWhenNeitherEndpointAnswers(t *testing.T) {
	client, _ := clientWith(map[string]fakeAnswer{OpenRouterKeyURL: {status: 401}, OpenRouterCredsURL: {status: 401}})

	if _, err := client.OpenRouter(t.Context(), "test-key"); !errors.Is(err, ErrRejected) {
		t.Fatalf("error = %v", err)
	}
}

func TestNextOpenRouterResetIsMidnightUTC(t *testing.T) {
	thursday := time.Date(2026, 12, 17, 15, 30, 0, 0, time.UTC)
	for period, want := range map[string]time.Time{
		"daily":   time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC),
		"weekly":  time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC),
		"monthly": time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		"":        {},
	} {
		if got := NextOpenRouterReset(period, thursday); !got.Equal(want) {
			t.Errorf("%q: %s, want %s", period, got, want)
		}
	}
	monday := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	if got := NextOpenRouterReset("weekly", monday); !got.Equal(time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("weekly from Monday = %s", got)
	}
}
