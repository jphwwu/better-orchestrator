// Package codexquota reads the plan limits of the Codex account without an
// open Codex session. It starts codex app-server for one call,
// account/rateLimits/read without a threadId, which answers the limits of the
// account (no thread, no prompt, no use of the plan), and ends the process.
package codexquota

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// DefaultTimeout bounds one start of the App Server, its handshake and the
// call.
const DefaultTimeout = 20 * time.Second

const (
	waitDelay      = 2 * time.Second
	maxMessageSize = 4 << 20
)

// ErrStart says the App Server did not start.
var ErrStart = errors.New("start Codex App Server")

// ErrNotSignedIn says Codex has no signed-in account.
var ErrNotSignedIn = errors.New("Codex is not signed in")

// ErrUsageUnavailable says Codex answered that the account's usage is not
// available.
var ErrUsageUnavailable = errors.New("Codex reports that the usage of this account is unavailable")

// Window is one plan window.
type Window struct {
	UsedPercent     float64
	DurationMinutes int64
	ResetsAt        time.Time
}

// Bucket is one entry of rateLimitsByLimitId: a separate pot of limits.
type Bucket struct {
	LimitID, LimitName, PlanType string
	Primary, Secondary           *Window
}

// Credits is the credits snapshot of the account. Balance is the text Codex
// sent, in the unit it uses.
type Credits struct {
	HasCredits, Unlimited bool
	Balance               string
}

// IndividualLimit is the account's own spending limit. The fields hold what
// Codex sent; Unit is its unit as delivered.
type IndividualLimit struct {
	Used, Limit, Remaining *float64
	Unit                   string
	ResetsAt               time.Time
}

// Limits is the answer of account/rateLimits/read.
type Limits struct {
	PlanType           string
	Primary, Secondary *Window
	Buckets            []Bucket
	Credits            *Credits
	Individual         *IndividualLimit
}

// HasValues reports whether the answer holds anything to show.
func (l Limits) HasValues() bool {
	return l.Primary != nil || l.Secondary != nil || len(l.Buckets) > 0 || l.Credits != nil || l.Individual != nil
}

// Reader starts the App Server of Binary.
type Reader struct {
	Binary string
	// Timeout bounds one read; zero is DefaultTimeout.
	Timeout time.Duration
	// Environment of the App Server; nil selects the runtime's variables
	// from the service's environment.
	Environment []string
}

// Read starts the App Server, asks for the account's limits and ends the
// process on every path: no process outlives the call.
func (r Reader) Read(ctx context.Context) (Limits, error) {
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	command := exec.CommandContext(ctx, r.Binary, "app-server", "--listen", "stdio://")
	// A fresh directory keeps Codex from loading the instructions of
	// whatever directory the service was started in.
	command.Dir = os.TempDir()
	command.Env = r.Environment
	if command.Env == nil {
		command.Env = sandbox.RuntimeEnvironment("CODEX_HOME")
	}
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error {
		err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	command.WaitDelay = waitDelay

	stdin, err := command.StdinPipe()
	if err != nil {
		return Limits{}, err
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		return Limits{}, err
	}
	if err := command.Start(); err != nil {
		return Limits{}, fmt.Errorf("%w: %w", ErrStart, err)
	}
	defer func() {
		_ = stdin.Close()
		// The whole process group goes, also when the App Server would exit
		// by itself: a helper it started must not stay.
		_ = command.Cancel()
		_ = command.Wait()
	}()

	lines := make(chan []byte)
	readDone := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64<<10), maxMessageSize)
		for scanner.Scan() {
			line := append([]byte(nil), scanner.Bytes()...)
			select {
			case lines <- line:
			case <-ctx.Done():
				return
			}
		}
		readDone <- errors.Join(scanner.Err(), io.ErrUnexpectedEOF)
	}()

	call := func(id int, method string, params any) (json.RawMessage, error) {
		body, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
		if err != nil {
			return nil, err
		}
		if _, err := stdin.Write(append(body, '\n')); err != nil {
			return nil, fmt.Errorf("%s: the App Server closed its input", method)
		}
		for {
			select {
			case <-ctx.Done():
				return nil, fmt.Errorf("%s: %w", method, ctx.Err())
			case err := <-readDone:
				return nil, fmt.Errorf("%s: the App Server ended before it answered: %w", method, err)
			case line := <-lines:
				var answer struct {
					ID     json.RawMessage `json:"id"`
					Method string          `json:"method"`
					Result json.RawMessage `json:"result"`
					Error  *rpcError       `json:"error"`
				}
				if json.Unmarshal(line, &answer) != nil || answer.Method != "" || string(answer.ID) != strconv.Itoa(id) {
					continue
				}
				if answer.Error != nil {
					return nil, classify(answer.Error)
				}
				return answer.Result, nil
			}
		}
	}

	initialize := map[string]any{
		"clientInfo":   map[string]string{"name": "better-orchestrator", "version": "0.1.0"},
		"capabilities": map[string]bool{"experimentalApi": true},
	}
	if _, err := call(1, "initialize", initialize); err != nil {
		return Limits{}, err
	}
	notification, _ := json.Marshal(map[string]string{"method": "initialized"})
	if _, err := stdin.Write(append(notification, '\n')); err != nil {
		return Limits{}, errors.New("initialized: the App Server closed its input")
	}
	result, err := call(2, "account/rateLimits/read", map[string]any{})
	if err != nil {
		return Limits{}, err
	}

	return Parse(result)
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// classify turns an error answer into ErrNotSignedIn, ErrUsageUnavailable or
// an error with the code only: the message can name the account.
func classify(problem *rpcError) error {
	text := strings.ToLower(problem.Message + " " + string(problem.Data))
	switch {
	case strings.Contains(text, "usageunavailable") || strings.Contains(text, "usage_unavailable") || strings.Contains(text, "usage unavailable"):
		return ErrUsageUnavailable
	case strings.Contains(text, "not logged in") || strings.Contains(text, "not signed in") || strings.Contains(text, "login") ||
		strings.Contains(text, "unauthorized") || strings.Contains(text, "authentication") || strings.Contains(text, "auth required"):
		return ErrNotSignedIn
	}
	return fmt.Errorf("Codex App Server answered error %d", problem.Code)
}

type wireWindow struct {
	UsedPercent  *float64 `json:"usedPercent"`
	DurationMins int64    `json:"windowDurationMins"`
	ResetsAt     int64    `json:"resetsAt"`
}

type wireSnapshot struct {
	LimitID         string          `json:"limitId"`
	LimitName       string          `json:"limitName"`
	PlanType        string          `json:"planType"`
	Primary         *wireWindow     `json:"primary"`
	Secondary       *wireWindow     `json:"secondary"`
	Credits         *wireCredits    `json:"credits"`
	IndividualLimit json.RawMessage `json:"individualLimit"`
}

type wireCredits struct {
	HasCredits bool            `json:"hasCredits"`
	Unlimited  bool            `json:"unlimited"`
	Balance    json.RawMessage `json:"balance"`
}

// Parse reads the result of account/rateLimits/read: rateLimits, the
// rateLimitsByLimitId next to it, credits and individualLimit. An answer
// with nothing of it, or one that says usageUnavailable, is
// ErrUsageUnavailable.
func Parse(result []byte) (Limits, error) {
	var answer struct {
		RateLimits          *wireSnapshot           `json:"rateLimits"`
		RateLimitsByLimitID map[string]wireSnapshot `json:"rateLimitsByLimitId"`
		Credits             *wireCredits            `json:"credits"`
		IndividualLimit     json.RawMessage         `json:"individualLimit"`
		UsageUnavailable    json.RawMessage         `json:"usageUnavailable"`
	}
	if err := json.Unmarshal(result, &answer); err != nil {
		return Limits{}, errors.New("the Codex App Server answered in a shape this build does not read")
	}
	if unavailable := strings.TrimSpace(string(answer.UsageUnavailable)); unavailable != "" && unavailable != "null" && unavailable != "false" {
		return Limits{}, ErrUsageUnavailable
	}

	var limits Limits
	credits, individual := answer.Credits, answer.IndividualLimit
	if snapshot := answer.RateLimits; snapshot != nil {
		limits.PlanType = snapshot.PlanType
		limits.Primary, limits.Secondary = snapshot.Primary.window(), snapshot.Secondary.window()
		if credits == nil {
			credits = snapshot.Credits
		}
		if len(individual) == 0 {
			individual = snapshot.IndividualLimit
		}
	}
	for id, snapshot := range answer.RateLimitsByLimitID {
		if snapshot.LimitID == "" {
			snapshot.LimitID = id
		}
		limits.Buckets = append(limits.Buckets, Bucket{LimitID: snapshot.LimitID, LimitName: snapshot.LimitName, PlanType: snapshot.PlanType,
			Primary: snapshot.Primary.window(), Secondary: snapshot.Secondary.window()})
		if credits == nil {
			credits = snapshot.Credits
		}
	}
	sort.Slice(limits.Buckets, func(i, j int) bool { return limits.Buckets[i].LimitID < limits.Buckets[j].LimitID })
	if credits != nil {
		limits.Credits = &Credits{HasCredits: credits.HasCredits, Unlimited: credits.Unlimited, Balance: looseText(credits.Balance)}
	}
	limits.Individual = parseIndividual(individual)

	if !limits.HasValues() {
		return Limits{}, ErrUsageUnavailable
	}

	return limits, nil
}

func (w *wireWindow) window() *Window {
	if w == nil || w.UsedPercent == nil {
		return nil
	}
	window := &Window{UsedPercent: *w.UsedPercent, DurationMinutes: w.DurationMins}
	if w.ResetsAt > 0 {
		window.ResetsAt = time.Unix(w.ResetsAt, 0).UTC()
	}
	return window
}

// parseIndividual reads individualLimit in the spellings an amount can take:
// a number, or a number as text.
func parseIndividual(raw json.RawMessage) *IndividualLimit {
	var fields map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &fields) != nil || len(fields) == 0 {
		return nil
	}

	amount := func(keys ...string) *float64 {
		for _, key := range keys {
			if value, ok := looseNumber(fields[key]); ok {
				return &value
			}
		}
		return nil
	}
	limit := &IndividualLimit{
		Used:      amount("used", "usedAmount", "spent", "usage"),
		Limit:     amount("limit", "limitAmount", "amount", "cap"),
		Remaining: amount("remaining", "remainingAmount", "balance"),
	}
	for _, key := range []string{"unit", "currency"} {
		if text := looseText(fields[key]); text != "" {
			limit.Unit = text
			break
		}
	}
	for _, key := range []string{"resetsAt", "resetAt"} {
		if value, ok := looseNumber(fields[key]); ok && value > 0 {
			limit.ResetsAt = time.Unix(int64(value), 0).UTC()
			break
		}
		var at time.Time
		if json.Unmarshal(fields[key], &at) == nil && !at.IsZero() {
			limit.ResetsAt = at.UTC()
			break
		}
	}
	if limit.Used == nil && limit.Limit == nil && limit.Remaining == nil {
		return nil
	}
	return limit
}

func looseNumber(raw json.RawMessage) (float64, bool) {
	var number float64
	if json.Unmarshal(raw, &number) == nil {
		return number, true
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		if value, err := strconv.ParseFloat(strings.TrimSpace(text), 64); err == nil {
			return value, true
		}
	}
	return 0, false
}

func looseText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	if number, ok := looseNumber(raw); ok {
		return strconv.FormatFloat(number, 'f', -1, 64)
	}
	return ""
}
