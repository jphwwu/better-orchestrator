package copilot

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/processgroup"
	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Arguments starts Copilot CLI as an ACP agent. --no-auto-update keeps the
// binary at the pin while a worker runs; --disable-builtin-mcps disables
// every built-in server, including GitHub; --sandbox runs every command in
// Copilot's sandbox under the policy of settings.json (sandboxPolicy). No
// --allow-all, --allow-all-tools or --yolo is ever passed: every permission
// operation outside the allow list asks the service.
var Arguments = []string{"--acp", "--no-auto-update", "--disable-builtin-mcps", "--sandbox"}

// arguments allow tools of installed MCP servers without a permission
// request. A writer may also call the
// Git tool without a permission request, and its shell refuses the Git writes
// of the broker's list, also behind git -C and in a longer line (measured). A
// refusal by these rules does not end the turn. They are only the first
// barrier: a write that hides in a script or depends on its arguments is
// refused by the permission table or fails in the sandbox.
func arguments(role worker.Role, imported importedMCP) []string {
	arguments := slices.Clone(Arguments)
	for _, name := range imported.names {
		arguments = append(arguments, "--allow-tool="+name)
	}
	if role != worker.Writing {
		return arguments
	}
	arguments = append(arguments, "--allow-tool="+gitToolServer)
	for _, command := range sandbox.GitWrites() {
		arguments = append(arguments, "--deny-tool=shell(git "+command+")")
	}
	return arguments
}

// homeVariable is the environment variable of Copilot's state directory.
const homeVariable = "COPILOT_HOME"

// message is one JSON-RPC 2.0 message in either direction.
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return e.Message + " (ACP code " + strconv.Itoa(e.Code) + ")" }

type object map[string]any

// errDisconnected reports that Copilot's output ended: the process exited.
var errDisconnected = errors.New("the Copilot CLI process ended")

// errUnsent marks a disconnected write that handed no bytes to Copilot.
var errUnsent = fmt.Errorf("%w before a message was written", errDisconnected)

// connection is one copilot --acp process and its JSON-RPC stream.
type connection struct {
	process  *exec.Cmd
	input    *os.File
	messages chan message
	// outputEnded makes the connection unavailable before Wait closes
	// stdin. exited closes after process cleanup (finish).
	outputEnded atomic.Bool
	exited      chan struct{}
	exitStatus  atomic.Value

	sendMu  sync.Mutex
	nextID  int
	killed  atomic.Bool
	endOnce sync.Once

	// home is the worker's COPILOT_HOME, which notes the process group
	// (processFile); temporary is the root of its temporary directory, which
	// goes with the process. lease keeps the guard that ends both when the
	// service dies (guardProcessGroup).
	home        string
	temporary   string
	lease       *os.File
	guardExited <-chan struct{}

	// commands finds the commands Copilot started, and record is the note in
	// the home. finished is set once nothing of the ended process is left
	// (finish).
	commands *sandbox.ProcessMarker
	record   processRecord
	// attempt is the generic record of this process (runtimeowner); nil
	// without one.
	attempt  *runtimeowner.Attempt
	finished bool
	// gitRuns is launch.gitRuns.
	gitRuns func() bool
}

// launch is how one Copilot process starts. home is its COPILOT_HOME,
// temporary the root of its temporary directory, and environment its whole
// environment (workerEnvironment).
type launch struct {
	binary      string
	arguments   []string
	directory   string
	home        string
	temporary   string
	environment []string
	// gitRuns reports whether a command of the Git tool still runs, which may
	// read its message from the temporary directory.
	gitRuns func() bool
	// owner is where the worker's attempt saves its record.
	owner string
}

// start runs Copilot in its own process group. ctx bounds the process's whole
// life, not only its start. The connection keeps the temporary directory
// protected until every command has ended, including on startup failure.
func start(ctx context.Context, launch launch) (_ *connection, err error) {
	var attempt *runtimeowner.Attempt
	defer func() {
		if err != nil && attempt == nil {
			if left := endLeftCommands(launch.temporary); left != nil {
				log.Printf("the temporary directory %s of a Copilot CLI worker stays: %v", launch.temporary, left)
			}
		}
	}()
	commands, err := commandsOf(launch.temporary)
	if err != nil {
		return nil, err
	}
	// The record names the commands' sandbox before Copilot runs anything, and
	// Copilot's process only after its identity is saved. Without the record
	// nothing starts.
	if launch.owner != "" {
		var marker *runtimeowner.Marker
		if commands != nil {
			marker = &runtimeowner.Marker{
				Writable: filepath.Join(launch.temporary, writableDirectory), Protected: filepath.Join(launch.temporary, protectedDirectory),
			}
		}
		if attempt, err = runtimeowner.BeginWithTemporary(launch.owner, "copilot", marker, launch.temporary); err != nil {
			return nil, err
		}
	}
	process := exec.CommandContext(ctx, launch.binary, launch.arguments...)
	process.Dir = launch.directory
	process.Env = launch.environment
	process.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	process.Cancel = func() error { return syscall.Kill(-process.Process.Pid, syscall.SIGKILL) }
	process.WaitDelay = time.Second
	process.Stderr = io.Discard

	input, err := process.StdinPipe()
	if err != nil {
		if attempt != nil {
			err = errors.Join(err, attempt.Release())
		}
		return nil, fmt.Errorf("connect to the input of the Copilot CLI: %w", err)
	}
	output, err := process.StdoutPipe()
	if err != nil {
		_ = input.Close()
		if attempt != nil {
			err = errors.Join(err, attempt.Release())
		}
		return nil, fmt.Errorf("connect to the output of the Copilot CLI: %w", err)
	}
	startProcess := process.Start
	if attempt != nil {
		startProcess = func() error { return attempt.Start(process) }
	}
	if err := startProcess(); err != nil {
		_ = input.Close()
		return nil, fmt.Errorf("could not start the Copilot CLI %s: %w", launch.binary, err)
	}
	group := process.Process.Pid
	// The group is ended and reaped; the record may go when nothing is left of
	// it, and otherwise stays for the next service to settle.
	ended := func() {
		_ = process.Wait()
		// Both proofs, group and sandbox, or the record stays for settling.
		if attempt != nil {
			_ = attempt.ReleaseIfEnded()
		}
	}
	lease, guardExited, err := guardProcessGroup(group)
	if err != nil {
		_ = syscall.Kill(-group, syscall.SIGKILL)
		ended()
		return nil, err
	}
	if attempt == nil {
		err = recordProcess(launch.home, group, launch.temporary)
	} else {
		err = recordOwnedProcess(launch.home, group, launch.temporary, attempt.ID())
	}
	var record processRecord
	if err == nil {
		record, err = recordedProcess(launch.home)
	}
	if err != nil {
		_ = syscall.Kill(-group, syscall.SIGKILL)
		ended()
		releaseGuard(lease)
		<-guardExited
		return nil, err
	}

	c := &connection{
		process: process, input: input.(*os.File), messages: make(chan message, 64), exited: make(chan struct{}),
		home: launch.home, temporary: launch.temporary, lease: lease, guardExited: guardExited,
		commands: commands, record: record, gitRuns: launch.gitRuns, attempt: attempt,
	}
	go c.read(output, afterProcessWait)
	return c, nil
}

// exitGrace is how long a process may go on after its output ended, so that
// one that is exiting keeps its own exit status.
var exitGrace = 2 * time.Second

// afterProcessWait lets tests hold cleanup open after Wait closed the input.
var afterProcessWait = func() {}

func (c *connection) read(output io.Reader, afterWait func()) {
	defer func() {
		// Without output the process is of no use, so one that only closed
		// its output and lives on is ended too.
		linger := time.AfterFunc(exitGrace, c.endProcessGroup)
		err := c.process.Wait()
		linger.Stop()
		afterWait()
		status := "exited"
		if err != nil {
			status = err.Error()
		}
		c.exitStatus.Store(status)
		// Nothing of Copilot and its commands may outlive it, then the guard
		// can go.
		c.endProcessGroup()
		<-c.guardExited
		if err := c.finish(); err != nil && !errors.Is(err, errGitRuns) {
			log.Printf("Copilot CLI process %d: %v", c.process.Process.Pid, err)
		}
		close(c.exited)
	}()

	const maxMessageSize = 16 << 20
	scanner := bufio.NewScanner(output)
	scanner.Buffer(make([]byte, 64<<10), maxMessageSize)
	for scanner.Scan() {
		var event message
		if json.Unmarshal(scanner.Bytes(), &event) != nil || event.JSONRPC != "2.0" {
			continue
		}
		c.messages <- event
	}
	c.outputEnded.Store(true)
	close(c.messages)
}

// running reports whether the connection can still take requests.
func (c *connection) running() bool {
	return !c.outputEnded.Load() && !c.killed.Load()
}

// exitReason says how the process ended, after exited closed.
func (c *connection) exitReason() string {
	if status, ok := c.exitStatus.Load().(string); ok {
		return status
	}
	return "exited"
}

// kill ends Copilot's whole process group at once and waits for cleanup. It
// drops what Copilot still sent: only for a process whose session did not open
// (Session.endProcess).
func (c *connection) kill() {
	c.endProcessGroup()
	// Drain what is still buffered so the reader can finish.
	for range c.messages {
	}
	<-c.exited
}

func (c *connection) endProcessGroup() {
	c.endOnce.Do(func() {
		c.killed.Store(true)
		_ = c.input.Close()
		// EOF asks the armed member of the group to end its own group.
		_ = c.lease.Close()
		if c.record.group > 1 && c.record.started > 0 {
			// If the original guard exited early, reserve and recheck the
			// recorded group before asking a replacement guard to end it.
			<-c.guardExited
			if lease, exited, err := processgroup.GuardRecordedGroup(c.record.group, c.record.started); err == nil {
				_ = lease.Close()
				<-exited
			}
		}
	})
}

// send writes one message. A write that cannot finish within two seconds,
// such as one into a full pipe, ends the process: a partial line would
// corrupt the stream.
func (c *connection) send(event message) error {
	return c.sendWithin(context.Background(), event, nil)
}

// sendWithin is send that also gives up, and ends the process, when ctx
// ends while the write is blocked: a canceled request does not wait for a
// Copilot that stopped reading. guard, when not nil, runs under the send
// lock right before the write, so no other message can go out between the
// two; its error refuses the message without writing anything.
func (c *connection) sendWithin(ctx context.Context, event message, guard func() error) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if !c.running() {
		return errUnsent
	}
	if guard != nil {
		if err := guard(); err != nil {
			return err
		}
	}

	event.JSONRPC = "2.0"
	data, err := json.Marshal(event)
	if err != nil {
		return err
	}
	_ = c.input.SetWriteDeadline(time.Now().Add(2 * time.Second))
	var writing sync.Mutex
	active := true
	stop := context.AfterFunc(ctx, func() {
		writing.Lock()
		defer writing.Unlock()
		if active {
			_ = c.input.SetWriteDeadline(time.Now())
		}
	})
	written, err := c.input.Write(append(data, '\n'))
	writing.Lock()
	active = false
	writing.Unlock()
	stop()
	if err != nil {
		// Who reads the messages goes on until the output ends.
		c.endProcessGroup()
		if written == 0 && (errors.Is(err, os.ErrClosed) || errors.Is(err, syscall.EPIPE)) {
			return fmt.Errorf("%w: %w", errUnsent, err)
		}
		return fmt.Errorf("could not write to the Copilot CLI: %w", err)
	}
	return nil
}

// request sends a call and returns its ID.
func (c *connection) request(method string, params any) (json.RawMessage, error) {
	return c.requestWithin(context.Background(), method, params)
}

// requestWithin sends a call within ctx (sendWithin) and returns its ID.
func (c *connection) requestWithin(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.newID()
	return id, c.requestAs(ctx, id, method, params, nil)
}

// newID is the ID of the next call.
func (c *connection) newID() json.RawMessage {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	c.nextID++
	return json.RawMessage(strconv.Itoa(c.nextID))
}

// requestAs sends a call with an ID from newID, within ctx and after guard
// (sendWithin).
func (c *connection) requestAs(ctx context.Context, id json.RawMessage, method string, params any, guard func() error) error {
	data, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return c.sendWithin(ctx, message{ID: id, Method: method, Params: data}, guard)
}

// answer replies to a request Copilot sent.
func (c *connection) answer(id json.RawMessage, result any) error {
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return c.send(message{ID: id, Result: data})
}

// refuse replies to a request Copilot sent with an error.
func (c *connection) refuse(id json.RawMessage, code int, text string) error {
	return c.send(message{ID: id, Error: &rpcError{Code: code, Message: text}})
}

// call sends a request and waits for its answer, handing every other message
// to handle, which may be nil. It gives up when ctx ends or the process ends.
func (c *connection) call(ctx context.Context, method string, params, result any, handle func(message)) error {
	id, err := c.request(method, params)
	if err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case event, ok := <-c.messages:
			if !ok {
				return errDisconnected
			}
			if event.Method == "" && string(event.ID) == string(id) {
				if event.Error != nil {
					return event.Error
				}
				if result == nil {
					return nil
				}
				if err := json.Unmarshal(event.Result, result); err != nil {
					return fmt.Errorf("the Copilot CLI answered %s with an unreadable result: %w", method, err)
				}
				return nil
			}
			if handle != nil {
				handle(event)
			} else if event.Method != "" && len(event.ID) != 0 {
				_ = c.refuse(event.ID, -32601, "unsupported client operation")
			}
		}
	}
}
