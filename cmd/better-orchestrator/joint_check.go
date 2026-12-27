package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

const jointCheckRunnerCommand = "__joint-check-runner"

func runJointCheckClient(ctx context.Context, args []string, out io.Writer) error {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGHUP)
	defer stop()
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	lifetime, owner, err := os.Pipe()
	if err != nil {
		return err
	}
	defer lifetime.Close()
	defer owner.Close()
	stopCancel := context.AfterFunc(ctx, func() { _ = owner.Close() })
	defer stopCancel()

	// The separate session survives terminal hangup and process-group signals.
	// Closing the pipe cancels the runner even if this process receives SIGKILL.
	runner := exec.Command(executable, append([]string{jointCheckRunnerCommand}, args...)...)
	runner.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	runner.Stdin = lifetime
	result, err := runner.Output()
	if len(result) != 0 {
		if _, writeErr := out.Write(result); writeErr != nil {
			return writeErr
		}
		if err != nil {
			return errReported
		}
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) != 0 {
		return errors.New(strings.TrimSpace(string(exit.Stderr)))
	}
	return err
}

func runJointCheckRunner(ctx context.Context, args []string, lifetime *os.File, out io.Writer) error {
	info, err := lifetime.Stat()
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		return errors.New("joint-check runner requires a client lifetime pipe")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		var signal [1]byte
		_, _ = lifetime.Read(signal[:])
		cancel()
	}()
	return runJointCheck(ctx, args, out)
}

func runJointCheck(ctx context.Context, args []string, out io.Writer) error {
	var options core.JointReviewOptions
	flags, repository := jointCheckFlags(&options)
	if err := flags.Parse(args); err != nil || flags.NArg() < 2 || *repository == "" {
		return commandUsageError("joint-check")
	}
	if options.Reviewer != (core.ReviewerSpec{}) && (options.Reviewer.Runtime == "" || strings.TrimSpace(options.SubmissionID) == "") {
		return errors.New("requesting a joint review requires --submission-id and --reviewer-runtime")
	}
	seen := make(map[string]bool)
	for _, id := range flags.Args() {
		if id == "" || strings.HasPrefix(id, "-") || seen[id] {
			return fmt.Errorf("select distinct writer IDs from list: %q is invalid or repeated", id)
		}
		seen[id] = true
	}
	path, err := filepath.Abs(*repository)
	if err != nil {
		return err
	}
	client, err := local.CoordinatorClient()
	if err != nil {
		return err
	}
	report, err := client.JointCheck(ctx, path, flags.Args(), options)
	if report.Blocker == "" && err != nil {
		return err
	}
	if writeErr := json.NewEncoder(out).Encode(report); writeErr != nil {
		return writeErr
	}
	if err != nil {
		return errReported
	}
	return nil
}

func jointCheckFlags(options *core.JointReviewOptions) (*flag.FlagSet, *string) {
	flags := flag.NewFlagSet("joint-check", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Func("submission-id", "inspect or request a combined review by name", func(value string) error {
		if strings.TrimSpace(value) == "" {
			return errors.New("submission ID is required")
		}
		options.SubmissionID = value
		return nil
	})
	flags.Func("reviewer-runtime", "request one independent review", func(value string) error {
		if value == "" {
			return errors.New("reviewer runtime is required")
		}
		options.Reviewer.Runtime = core.Runtime(value)
		return nil
	})
	flags.StringVar(&options.Reviewer.Model, "reviewer-model", "", "model for the combined review")
	flags.StringVar(&options.Reviewer.Effort, "reviewer-effort", "", "reviewer reasoning effort")
	return flags, flags.String("repo", ".", "clean target checkout")
}
