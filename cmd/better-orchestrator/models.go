package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/opencode"
)

// modelCatalog is where `models` gets its answers: OpenCode's own model list
// and its ACP check of one model.
type modelCatalog interface {
	List(ctx context.Context, provider string) ([]string, error)
	Check(ctx context.Context, model string) (opencode.ModelInfo, error)
}

type openCodeCatalog struct{}

// The checks run in the worker sandbox, which denies reading the shared
// service's state directory like every worker's.
func (openCodeCatalog) List(ctx context.Context, provider string) ([]string, error) {
	state, err := local.StateDirectory()
	if err != nil {
		return nil, err
	}
	return opencode.ListModels(ctx, provider, []string{state})
}

func (openCodeCatalog) Check(ctx context.Context, model string) (opencode.ModelInfo, error) {
	state, err := local.StateDirectory()
	if err != nil {
		return opencode.ModelInfo{}, err
	}
	return opencode.CheckModel(ctx, model, []string{state})
}

type modelsOptions struct {
	runtime  string
	provider string
	check    string
	asJSON   bool
}

func modelsFlags(options *modelsOptions) *flag.FlagSet {
	flags := flag.NewFlagSet("models", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&options.runtime, "runtime", "", "runtime whose models to show; only opencode lists models")
	flags.StringVar(&options.provider, "provider", "", "list only the models of this provider")
	flags.StringVar(&options.check, "check", "", "check this provider/model over ACP and show its effort variants")
	flags.BoolVar(&options.asJSON, "json", false, "print JSON")
	return flags
}

// runModels lists the models OpenCode offers or checks one of them. It talks
// to OpenCode directly in the read-only sandbox, so it needs no service and
// starts none.
func runModels(ctx context.Context, args []string, out io.Writer, catalog modelCatalog) error {
	var options modelsOptions
	flags := modelsFlags(&options)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || options.runtime == "" || options.check != "" && options.provider != "" {
		return commandUsageError("models")
	}
	if options.runtime != "opencode" {
		return fmt.Errorf("models lists models for --runtime opencode only, not %q", options.runtime)
	}

	if options.check != "" {
		return checkModel(ctx, out, catalog, options)
	}

	models, err := catalog.List(ctx, options.provider)
	if err != nil {
		return err
	}
	if models == nil {
		models = []string{}
	}
	if options.asJSON {
		return json.NewEncoder(out).Encode(modelList{Runtime: options.runtime, Provider: options.provider, Models: models})
	}

	for _, model := range models {
		if _, err := fmt.Fprintln(out, model); err != nil {
			return err
		}
	}

	return nil
}

type modelList struct {
	Runtime  string   `json:"runtime"`
	Provider string   `json:"provider,omitempty"`
	Models   []string `json:"models"`
}

type modelCheck struct {
	Runtime string `json:"runtime"`
	opencode.ModelInfo
}

// checkModel prints what OpenCode confirmed for the model. A rejection is
// the command's error, so scripts see a failed exit status.
func checkModel(ctx context.Context, out io.Writer, catalog modelCatalog, options modelsOptions) error {
	info, err := catalog.Check(ctx, options.check)
	if err != nil {
		return err
	}
	if info.Efforts == nil {
		info.Efforts = []string{}
	}
	if options.asJSON {
		return json.NewEncoder(out).Encode(modelCheck{Runtime: options.runtime, ModelInfo: info})
	}

	variants := "none (the model offers no reasoning effort variants)"
	if len(info.Efforts) != 0 {
		variants = strings.Join(info.Efforts, ", ")
	}
	_, err = fmt.Fprintf(out, "OpenCode accepted model %s\nEffort variants: %s\n", info.Model, variants)
	if err == nil && info.DefaultEffort != "" {
		_, err = fmt.Fprintf(out, "Default effort: %s\n", info.DefaultEffort)
	}

	return err
}
