package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// unfilteredBuild is the last build that restores history without filtering
// the recorded output: the parent of the commit that added the filter.
const unfilteredBuild = "6079720b957a3c15818787625536df6e1c5ba500^"

const (
	startHistoryRequests = 64
	startHistorySecret   = "startFixtureSecret"
)

// BenchmarkServiceStartOnLargeHistory measures, on a synthetic history of 64
// requests with about 1 MiB of tool output each, three things apart: the
// history check an update runs, the start of the service up to its first
// valid response, and responses of the running service. Use -benchtime=10x
// for the median, nearest-rank p95 and maximum for each output variant.
func BenchmarkServiceStartOnLargeHistory(b *testing.B) {
	fixture, err := os.Executable()
	if err != nil {
		b.Fatal(err)
	}
	b.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", fixture)
	line := "Build task: right=12 Batch 25 finished at 19:45.\n"
	ordinary := strings.Repeat(line, 22_000)
	const marker = "password: " + startHistorySecret
	middle := len(ordinary) / 2

	for _, content := range []struct{ name, output string }{
		{"ordinary_output", ordinary},
		{"output_naming_a_credential", ordinary + marker},
		{"credential_at_start", marker + "\n" + ordinary},
		{"multiple_credentials", marker + "\n" + ordinary[:middle] + "\n" + marker + "\n" + ordinary[middle:] + "\n" + marker},
	} {
		for _, build := range []string{"this_build", "before_output_filtering"} {
			b.Run(content.name+"/"+build, func(b *testing.B) {
				binary := suiteBinary
				if build != "this_build" {
					var err error
					if binary, err = buildDeliveryRevision("unfiltered", unfilteredBuild); err != nil {
						b.Skipf("the checkout lacks the build before output filtering: %v", err)
					}
				}
				h := prepareHarness(b, http.NotFoundHandler(), binary, 10*time.Minute)
				writeStartHistory(b, h.stateDir, h.repo, content.output)
				before := startHistoryDigests(b, h.stateDir)
				want := content.output
				if build == "this_build" {
					want = strings.ReplaceAll(want, marker, "password=[redacted]")
				}
				measureServiceStart(b, h, want)
				if !maps.Equal(before, startHistoryDigests(b, h.stateDir)) {
					b.Fatal("the service rewrote previous history")
				}
			})
		}
	}
}

// writeStartHistory records one worker with finished, delivered requests.
func writeStartHistory(tb testing.TB, dir, repository, output string) {
	tb.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		tb.Fatal(err)
	}
	write := func(name string, record any) {
		data, err := json.Marshal(record)
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, name), data, 0600)
		}
		if err != nil {
			tb.Fatal(err)
		}
	}
	worker := core.Worker{ID: "worker_synthetic_start", Repository: repository, Role: "read-only", Runtime: core.RuntimeOpenCode}
	// A finished reader without this timestamp would start its archive
	// countdown on the first run, rewriting the last request.
	finished := time.Now()
	for i := 1; i <= startHistoryRequests; i++ {
		id := fmt.Sprintf("request_synthetic_%03d", i)
		worker.RequestIDs = append(worker.RequestIDs, id)
		worker.LatestRequestID = id
		write(id+".json", map[string]any{"delivered": true, "finished_since": finished, "request": core.Request{
			Receipt: core.Receipt{RequestID: id, WorkerID: worker.ID, Runtime: worker.Runtime},
			Sender:  core.Coordinator, Sequence: i, Status: "completed",
			ToolGroups: []core.ToolGroup{{Kind: "exec", Status: "completed", Output: output}},
		}})
	}
	write("worker."+worker.ID+".json", map[string]any{"worker": worker, "worker_owner": "synthetic-owner"})
}

// measureServiceStart times one history check, one start and warm responses
// per iteration. Process CPU includes startup through shutdown, including
// the two warm responses for the service.
func measureServiceStart(b *testing.B, h *harness, want string) {
	b.Helper()
	get := func(socket, path string) ([]byte, error) {
		client := &http.Client{Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(h.stateDir, socket))
			},
		}}
		request, err := http.NewRequestWithContext(h.context, http.MethodGet, "http://orchestrator"+path, nil)
		if err != nil {
			return nil, err
		}
		response, err := client.Do(request)
		if err != nil {
			return nil, err
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err == nil && response.StatusCode != http.StatusOK {
			err = fmt.Errorf("GET %s: %s: %s", path, response.Status, body)
		}
		return body, err
	}

	// What the TUI asks when the user opens the tool output of a request.
	openOutput := "/snapshot?" + url.Values{
		"view":   {"2"},
		"worker": {"worker_synthetic_start"},
		"output": {`{"key":{"request_id":"request_synthetic_064","turn_id":"","item_id":""}}`},
	}.Encode()

	var check, first, identity, output []time.Duration
	var checkCPU, serviceCPU []time.Duration
	for b.Loop() {
		probe := h.command("serve", "--check-history")
		began := time.Now()
		if report, err := probe.CombinedOutput(); err != nil {
			b.Fatalf("history check: %v\n%s", err, report)
		}
		check = append(check, time.Since(began))
		checkCPU = append(checkCPU, probe.ProcessState.UserTime()+probe.ProcessState.SystemTime())

		service := h.command("serve")
		began = time.Now()
		if err := service.Start(); err != nil {
			b.Fatal(err)
		}
		stop := func() {
			_ = service.Process.Signal(syscall.SIGTERM)
			_ = service.Wait()
		}
		// The socket accepts before the history is restored; only an answer
		// that names this process counts as the first valid response.
		for {
			body, err := get("coordinator.sock", "/service")
			var answer local.ServiceIdentity
			if err == nil {
				err = json.Unmarshal(body, &answer)
			}
			if err == nil && answer.PID == service.Process.Pid {
				break
			}
			if h.context.Err() != nil {
				stop()
				b.Fatalf("no valid response: %+v, %v", answer, err)
			}
			time.Sleep(time.Millisecond)
		}
		first = append(first, time.Since(began))

		began = time.Now()
		_, err := get("coordinator.sock", "/service")
		identity = append(identity, time.Since(began))
		began = time.Now()
		body, outputErr := get("tui.sock", openOutput)
		output = append(output, time.Since(began))
		stop()
		serviceCPU = append(serviceCPU, service.ProcessState.UserTime()+service.ProcessState.SystemTime())
		if err != nil || outputErr != nil {
			b.Fatalf("warm responses: %v, %v", err, outputErr)
		}
		var view core.TUISnapshotDelta
		if err := json.Unmarshal(body, &view); err != nil || len(view.Requests) != startHistoryRequests ||
			len(view.Outputs) != 1 || view.Outputs[0].RequestID != "request_synthetic_064" || view.Outputs[0].Text != want {
			b.Fatalf("incomplete or incorrectly filtered history (%d requests): %v", len(view.Requests), err)
		}
		if !strings.Contains(want, startHistorySecret) && strings.Contains(string(body), startHistorySecret) {
			b.Fatal("the snapshot exposed a credential")
		}
	}

	for _, phase := range []struct {
		name    string
		samples []time.Duration
	}{
		{"check-ms", check},
		{"first-reply-ms", first},
		{"check-cpu-ms", checkCPU},
		{"service-cpu-ms", serviceCPU},
		{"warm-identity-ms", identity},
		{"warm-output-ms", output},
	} {
		d := phase.samples
		b.Logf("%s: %v", phase.name, d)
		slices.Sort(d)
		n := len(d)
		median := (d[(n-1)/2] + d[n/2]) / 2
		b.ReportMetric(float64(median)/float64(time.Millisecond), phase.name)
		if phase.name == "first-reply-ms" || phase.name == "check-ms" {
			b.ReportMetric(float64(d[(95*n+99)/100-1])/float64(time.Millisecond), "p95-"+phase.name)
			b.ReportMetric(float64(d[n-1])/float64(time.Millisecond), "max-"+phase.name)
		}
	}
	b.ReportMetric(0, "ns/op")
}
