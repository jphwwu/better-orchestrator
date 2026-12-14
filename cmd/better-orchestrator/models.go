package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/opencode"
)

// modelCatalog is where `models` gets its answers: OpenCode's own model list
// and its ACP check of one model, and the shared service's list for the
// runtimes it lists (the MCP tool list_models).
type modelCatalog interface {
	List(ctx context.Context, provider string) ([]string, error)
	Check(ctx context.Context, model string) (opencode.ModelInfo, error)
	// Listed asks the shared service for one runtime's models.
	Listed(ctx context.Context, runtime string) (core.RuntimeModels, error)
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

// Listed asks the shared service, which caches the list and names its source:
// the same answer as the MCP tool list_models.
func (openCodeCatalog) Listed(ctx context.Context, runtime string) (core.RuntimeModels, error) {
	client, err := sharedClient(ctx)
	if err != nil {
		return core.RuntimeModels{}, err
	}

	report, err := client.ListModels(ctx, core.ModelCatalogInput{Runtime: core.Runtime(runtime)})
	if err != nil {
		return core.RuntimeModels{}, err
	}
	if len(report.Runtimes) != 1 {
		return core.RuntimeModels{}, fmt.Errorf("the service listed %d runtimes for %s", len(report.Runtimes), runtime)
	}
	return report.Runtimes[0], nil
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
	flags.StringVar(&options.runtime, "runtime", "", "runtime whose models to show: opencode, codex, claude-code or copilot")
	flags.StringVar(&options.provider, "provider", "", "list only the models of this provider")
	flags.StringVar(&options.check, "check", "", "check this provider/model over ACP and show its effort variants")
	flags.BoolVar(&options.asJSON, "json", false, "print JSON")
	return flags
}

// runModels lists the models OpenCode offers or checks one of them. It talks
// to OpenCode directly in the read-only sandbox, so it needs no service and
// starts none. The other runtimes use the shared service,
// the source of the MCP tool list_models.
func runModels(ctx context.Context, args []string, out io.Writer, catalog modelCatalog) error {
	var options modelsOptions
	flags := modelsFlags(&options)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || options.runtime == "" || options.check != "" && options.provider != "" {
		return commandUsageError("models")
	}
	switch options.runtime {
	case "opencode":
	case "codex", "claude-code", "copilot":
		if options.check != "" || options.provider != "" {
			return fmt.Errorf("--check and --provider apply to --runtime opencode only, not %q", options.runtime)
		}
		return listServiceModels(ctx, out, catalog, options)
	default:
		return fmt.Errorf("models lists models for --runtime opencode, codex, claude-code or copilot, not %q", options.runtime)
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

// listServiceModels prints what the shared service lists for a runtime. A
// runtime with a catalog that is not signed in, or that did not answer, is the
// command's error with the reason, so scripts see a failed exit status.
func listServiceModels(ctx context.Context, out io.Writer, catalog modelCatalog, options modelsOptions) error {
	models, err := catalog.Listed(ctx, options.runtime)
	if err != nil {
		return err
	}
	// A reason with nothing to list is a failure; Claude Code's note about its
	// own settings is not.
	if models.Reason != "" && len(models.Models) == 0 && (models.Catalog || models.Note == "") {
		return fmt.Errorf("%s: %s", models.Source, models.Reason)
	}
	if options.asJSON {
		return json.NewEncoder(out).Encode(models)
	}

	lines := []string{"Source: " + models.Source}
	if models.DefaultModel != "" {
		lines = append(lines, "Default model: "+models.DefaultModel)
	}
	if models.Reason != "" {
		lines = append(lines, "Note: "+models.Reason)
	}
	if models.Note != "" {
		lines = append(lines, "Note: "+models.Note)
	}
	for _, model := range models.Models {
		line := model.Model
		var details []string
		if model.Default {
			details = append(details, "default")
		}
		if model.DefaultEffort != "" {
			details = append(details, "default effort "+model.DefaultEffort)
		}
		if len(model.Efforts) != 0 {
			details = append(details, "efforts "+strings.Join(model.Efforts, ", "))
		}
		if len(details) != 0 {
			line += " (" + strings.Join(details, "; ") + ")"
		}
		lines = append(lines, line)
	}

	_, err = fmt.Fprintln(out, strings.Join(lines, "\n"))
	return err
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
