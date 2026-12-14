package copilotquota

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// queryTimeout bounds one start of the CLI, its handshake and one call.
	queryTimeout = 20 * time.Second
	waitDelay    = 2 * time.Second
	// maxMessageSize bounds one response; a quota answer is a few hundred bytes.
	maxMessageSize = 1 << 20
)

// callMethod runs one JSON-RPC call against a fresh Copilot CLI process and
// returns the raw result. The CLI speaks JSON-RPC 2.0 with Content-Length
// framing, the framing of the Language Server Protocol, on stdin and stdout
// when started with --headless --stdio. It signs in by itself (its stored
// login or gh auth); this code passes no token and reads no credential file.
// A nil environment is this process's own.
func callMethod(ctx context.Context, binary string, environment []string, method string) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	command := exec.CommandContext(ctx, binary, "--headless", "--no-auto-update", "--stdio")
	// A fresh directory keeps the CLI from loading the project instructions
	// of whatever directory the service was started in.
	command.Dir = os.TempDir()
	command.Env = environment
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGKILL) }
	command.WaitDelay = waitDelay

	stdin, err := command.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := command.Start(); err != nil {
		return nil, fmt.Errorf("start Copilot CLI: %w", err)
	}
	defer func() {
		cancel()
		_ = command.Wait()
	}()

	reader := bufio.NewReader(stdout)
	// The handshake comes first; its answer carries the protocol version.
	if _, err := roundTrip(ctx, stdin, reader, 1, "connect"); err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}

	result, err := roundTrip(ctx, stdin, reader, 2, method)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}

	return result, nil
}

func roundTrip(ctx context.Context, stdin io.Writer, reader *bufio.Reader, id int, method string) (json.RawMessage, error) {
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": map[string]any{}})
	if err != nil {
		return nil, err
	}
	if _, err := fmt.Fprintf(stdin, "Content-Length: %d\r\n\r\n%s", len(body), body); err != nil {
		return nil, err
	}

	for ctx.Err() == nil {
		message, err := readMessage(reader)
		if err != nil {
			return nil, errors.Join(ctx.Err(), err)
		}

		var response struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		// Notifications and requests from the CLI carry a method; only the
		// response to this call matters.
		if json.Unmarshal(message, &response) != nil || response.Method != "" || response.ID == nil || *response.ID != id {
			continue
		}
		if response.Error != nil {
			return nil, fmt.Errorf("error %d: %s", response.Error.Code, response.Error.Message)
		}

		return response.Result, nil
	}

	return nil, ctx.Err()
}

func readMessage(reader *bufio.Reader) ([]byte, error) {
	length := -1
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}

		line = strings.TrimSpace(line)
		if line == "" {
			break
		}
		if name, value, found := strings.Cut(line, ":"); found && strings.EqualFold(name, "Content-Length") {
			if length, err = strconv.Atoi(strings.TrimSpace(value)); err != nil {
				return nil, fmt.Errorf("bad Content-Length %q", value)
			}
		}
	}
	if length < 0 || length > maxMessageSize {
		return nil, fmt.Errorf("unusable message length %d", length)
	}

	message := make([]byte, length)
	_, err := io.ReadFull(reader, message)

	return message, err
}
