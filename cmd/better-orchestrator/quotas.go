package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/keychain"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/quotaview"
	"golang.org/x/sys/unix"
)

// quotaSource answers the plan limits of every account: the shared service,
// which is also where the MCP tool account_quotas asks.
type quotaSource interface {
	AccountQuotas(context.Context) (core.AccountQuotaReport, error)
}

func quotasFlags(table *bool) *flag.FlagSet {
	flags := flag.NewFlagSet("quotas", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(table, "table", false, "Print a table for people instead of JSON.")
	return flags
}

// runQuotas prints the plan limits of every account: as JSON, the same answer
// as the MCP tool account_quotas, or with --table as a table for people.
func runQuotas(ctx context.Context, args []string, out io.Writer, source quotaSource) error {
	var table bool
	flags := quotasFlags(&table)
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return commandUsageError("quotas")
	}

	report, err := source.AccountQuotas(ctx)
	if err != nil {
		return err
	}
	if table {
		return quotaview.WriteTable(out, quotaview.Groups(report, time.Now(), time.Local))
	}
	return json.NewEncoder(out).Encode(report)
}

// reportClaudeCommand is the subcommand of quotas that a Claude Code
// statusline script runs.
const reportClaudeCommand = "report-claude"

// maxStatuslineInput bounds what the reporter reads from standard input.
const maxStatuslineInput = 1 << 20

// runReportClaude reads the JSON Claude Code passes to a statusline command
// and writes its rate_limits to plan-limits.json in the state directory. It
// needs no running service, prints nothing and never fails: a statusline
// must not break because of it. A failure goes to service.log of the state
// directory when that exists, else nowhere.
func runReportClaude(stdin io.Reader, now time.Time) {
	input, err := io.ReadAll(io.LimitReader(stdin, maxStatuslineInput))
	if err != nil {
		return
	}
	dir, err := local.StateDirectory()
	if err != nil {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}

	if _, err := core.ReportClaudeStatusline(dir, input, now); err != nil && !errors.Is(err, core.ErrNoRateLimits) {
		quietServiceLog(dir, fmt.Sprintf("quotas report-claude: %v", err))
	}
}

// quietServiceLog appends one line to service.log in dir if the file exists.
func quietServiceLog(dir, line string) {
	file, err := os.OpenFile(filepath.Join(dir, "service.log"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return
	}
	defer file.Close()
	log.New(file, "", log.LstdFlags).Println(line)
}

// Subcommands of quotas that keep a provider's API key in the Keychain.
const (
	setKeyCommand    = "set-key"
	removeKeyCommand = "remove-key"
)

// maxKeyInput bounds what set-key reads; an API key is far shorter.
const maxKeyInput = 64 << 10

// keyStore keeps the provider keys; keychain.Store does, in the Keychain of
// this Mac, from this process.
type keyStore interface {
	SetKey(ctx context.Context, service, key string) error
	RemoveKey(ctx context.Context, service string) error
}

func providerService(args []string, command string) (string, string, error) {
	if len(args) != 1 {
		return "", "", fmt.Errorf("usage: better-orchestrator quotas %s <%s>", command, strings.Join(keychain.Providers, "|"))
	}
	service, ok := keychain.ServiceFor(args[0])
	if !ok {
		return "", "", fmt.Errorf("unknown provider %q: use %s", args[0], strings.Join(keychain.Providers, " or "))
	}
	return args[0], service, nil
}

// runSetKey stores a provider's API key in the Keychain. The key comes from
// standard input only, never from an argument or a variable: from a terminal
// after a prompt, without echo, else the whole input. Nothing prints the key.
func runSetKey(ctx context.Context, args []string, stdin *os.File, out, prompt io.Writer, store keyStore) error {
	provider, service, err := providerService(args, setKeyCommand)
	if err != nil {
		return err
	}

	key, err := readKey(stdin, prompt, provider)
	if err != nil {
		return err
	}
	if err := store.SetKey(ctx, service, key); err != nil {
		return err
	}
	fmt.Fprintf(out, "Stored the %s key in the Keychain; only this binary may read it without asking. The next quotas call reads it.\n", provider)
	return nil
}

// runRemoveKey deletes a provider's API key from the Keychain.
func runRemoveKey(ctx context.Context, args []string, out io.Writer, store keyStore) error {
	provider, service, err := providerService(args, removeKeyCommand)
	if err != nil {
		return err
	}

	switch err := store.RemoveKey(ctx, service); {
	case errors.Is(err, keychain.ErrNotFound):
		fmt.Fprintf(out, "No %s key was set up.\n", provider)
	case err != nil:
		return err
	default:
		fmt.Fprintf(out, "Removed the %s key from the Keychain.\n", provider)
	}
	return nil
}

// readKey reads the key from stdin: on a terminal after a prompt on prompt,
// with echo off, one line; otherwise the whole input, which must be one line.
func readKey(stdin *os.File, prompt io.Writer, provider string) (string, error) {
	fd := int(stdin.Fd())
	if state, err := unix.IoctlGetTermios(fd, getTermios); err == nil {
		return readKeyFromTerminal(stdin, fd, state, prompt, provider)
	}

	input, err := io.ReadAll(io.LimitReader(stdin, maxKeyInput+1))
	if err != nil {
		return "", errors.New("could not read the key from standard input")
	}
	defer clear(input)
	if len(input) > maxKeyInput {
		return "", errors.New("the input is too long for an API key")
	}
	return oneKey(string(input))
}

func readKeyFromTerminal(stdin *os.File, fd int, state *unix.Termios, prompt io.Writer, provider string) (string, error) {
	silent := *state
	silent.Lflag &^= unix.ECHO
	silent.Lflag |= unix.ICANON
	if err := unix.IoctlSetTermios(fd, setTermios, &silent); err != nil {
		return "", errors.New("could not turn off the terminal echo")
	}
	restore := func() { _ = unix.IoctlSetTermios(fd, setTermios, state) }
	defer restore()
	// An interrupt while the echo is off restores it before the process ends.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	go func() {
		if _, ok := <-signals; ok {
			restore()
			fmt.Fprintln(prompt)
			os.Exit(130)
		}
	}()

	fmt.Fprintf(prompt, "%s API key (input hidden): ", provider)
	line, err := bufio.NewReader(io.LimitReader(stdin, maxKeyInput)).ReadString('\n')
	fmt.Fprintln(prompt)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", errors.New("could not read the key from the terminal")
	}
	return oneKey(line)
}

// oneKey checks that the input is one non-empty line and returns it trimmed.
func oneKey(input string) (string, error) {
	key := strings.TrimSpace(input)
	switch {
	case key == "":
		return "", errors.New("no key on standard input")
	case strings.ContainsAny(key, "\r\n"):
		return "", errors.New("the input holds more than one line; give the key alone")
	}
	return key, nil
}
