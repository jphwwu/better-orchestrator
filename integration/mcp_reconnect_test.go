package integration

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// withAutostart is the harness environment without the switch that stops
// clients from starting the service. A coordinating agent's session has it.
func withAutostart(h *harness) []string {
	return slices.DeleteFunc(slices.Clone(h.env), func(entry string) bool {
		return strings.HasPrefix(entry, "BETTER_ORCHESTRATOR_NO_AUTOSTART=")
	})
}

// connectSharedMCPWithAutostart runs `mcp --shared` the way a coordinating
// agent's session does: it may start the shared service itself.
func connectSharedMCPWithAutostart(h *harness) *mcp.ClientSession {
	h.t.Helper()
	command := h.command("mcp", "--shared")
	command.Env = withAutostart(h)
	client := mcp.NewClient(&mcp.Implementation{Name: "orchestrator-test", Version: "0.1.0"}, nil)
	session, err := client.Connect(h.context, &mcp.CommandTransport{Command: command}, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = session.Close() })
	return session
}

// stopStartedService stops, when the test ends, a service that a client
// started on its own in the test's state directory.
func stopStartedService(h *harness) {
	h.t.Cleanup(func() {
		if pid, ok := servicePID(h); ok && pid != h.service.Process.Pid {
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
	})
}

func servicePID(h *harness) (int, bool) {
	data, err := os.ReadFile(filepath.Join(h.stateDir, "service.pid"))
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	return pid, err == nil
}

func processAlive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// stopService signals the service of the state directory and waits until it is gone.
func stopService(h *harness, signal syscall.Signal) {
	h.t.Helper()
	pid, ok := servicePID(h)
	if !ok {
		h.t.Fatal("no service pid")
	}
	if err := syscall.Kill(pid, signal); err != nil {
		h.t.Fatal(err)
	}
	deadline := time.Now().Add(eventDeadline)
	for processAlive(pid) {
		// The harness's own service is a child of the test and stays a zombie until waited for.
		if h.service.Process.Pid == pid {
			var status syscall.WaitStatus
			if done, err := syscall.Wait4(pid, &status, syscall.WNOHANG, nil); err != nil || done == pid {
				return
			}
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("service %d did not stop after %v", pid, signal)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func mcpText(response *mcp.CallToolResult) string {
	var text strings.Builder
	for _, block := range response.Content {
		if content, ok := block.(*mcp.TextContent); ok {
			text.WriteString(content.Text)
		}
	}
	return text.String()
}

func TestSharedMCPStartsTheServiceItselfAfterTheServiceWasKilled(t *testing.T) {
	h := newSessionFixture(t)
	session := connectSharedMCPWithAutostart(h)
	stopStartedService(h)
	mcpJSON[map[string]any](h, session, "list_workers", map[string]any{})
	before, _ := servicePID(h)

	stopService(h, syscall.SIGKILL)

	mcpJSON[map[string]any](h, session, "list_workers", map[string]any{})
	after, ok := servicePID(h)
	if !ok || after == before || !processAlive(after) {
		t.Fatalf("service pid %d -> %d, want a new running service", before, after)
	}
}

func TestSharedMCPUsesTheServiceThatACLICallStartedInBetween(t *testing.T) {
	h := newSessionFixture(t)
	session := connectSharedMCPWithAutostart(h)
	stopStartedService(h)
	stopService(h, syscall.SIGKILL)

	command := h.command("list")
	command.Env = withAutostart(h)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("list: %v\n%s", err, output)
	}
	started, _ := servicePID(h)

	mcpJSON[map[string]any](h, session, "list_workers", map[string]any{})
	if now, _ := servicePID(h); now != started || !processAlive(now) {
		t.Fatalf("service pid changed from %d to %d: the MCP process started a second service", started, now)
	}
}

func TestTwoSharedMCPProcessesStartTheServiceOnce(t *testing.T) {
	h := newSessionFixture(t)
	first := connectSharedMCPWithAutostart(h)
	second := connectSharedMCPWithAutostart(h)
	stopStartedService(h)
	stopService(h, syscall.SIGKILL)

	var wait sync.WaitGroup
	for _, session := range []*mcp.ClientSession{first, second} {
		wait.Add(1)
		go func() {
			defer wait.Done()
			response, err := session.CallTool(h.context, &mcp.CallToolParams{Name: "list_workers", Arguments: map[string]any{}})
			if err != nil || response.IsError {
				t.Errorf("list_workers = %v, %v", err, response)
			}
		}()
	}
	wait.Wait()

	pid, ok := servicePID(h)
	if !ok || !processAlive(pid) {
		t.Fatalf("service pid %d is not running", pid)
	}
}

func TestWaitForReplyCutOffByAServiceStopSaysToWaitAgain(t *testing.T) {
	for _, signal := range []syscall.Signal{syscall.SIGKILL, syscall.SIGTERM} {
		t.Run(signal.String(), func(t *testing.T) {
			h := newSessionFixture(t)
			session := connectSharedMCPWithAutostart(h)
			stopStartedService(h)
			started := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
				"repository": h.repo, "task": missingAckTask,
			})
			pollUntil(t, func() bool {
				return cliJSON[testRequest](h, "status", started.RequestID).Reply == partialReply
			})

			type outcome struct {
				text    string
				isError bool
				err     error
			}
			done := make(chan outcome, 1)
			go func() {
				response, err := session.CallTool(h.context, &mcp.CallToolParams{
					Name: "wait_for_reply", Arguments: map[string]any{"request_id": started.RequestID},
				})
				result := outcome{err: err}
				if err == nil {
					result.text, result.isError = mcpText(response), response.IsError
				}
				done <- result
			}()
			time.Sleep(500 * time.Millisecond)
			stopService(h, signal)

			select {
			case result := <-done:
				if result.err != nil || !result.isError || !strings.Contains(result.text, "service restarted; call wait_for_reply again") ||
					strings.Contains(result.text, "better-orchestrator serve") {
					t.Fatalf("wait_for_reply = %+v", result)
				}
			case <-time.After(eventDeadline):
				t.Fatalf("wait_for_reply did not return within %v after %v", eventDeadline, signal)
			}

			// Waiting again starts the service. It marks the cut-off request
			// interrupted and keeps the partial reply.
			again := mcpJSON[testRequest](h, session, "wait_for_reply", map[string]any{"request_id": started.RequestID})
			if again.Status != "interrupted" || again.Reply != partialReply {
				t.Fatalf("wait again = %+v, want interrupted with the partial reply", again)
			}
		})
	}
}
