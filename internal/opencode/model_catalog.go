package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// ValidateModel uses the read-only reviewer's configuration to query the
// OpenCode catalog without creating a stored session or sending a prompt.
func (Backend) ValidateModel(ctx context.Context, repository string, settings worker.ModelSettings) error {
	launch, err := sandboxedCommand(ctx, ctx, WorkerPolicy{Checkout: repository}, "", "")
	if err != nil {
		return err
	}
	defer launch.cleanup()

	return validateCatalogModel(ctx, launch.process, settings)
}

type catalogModel struct {
	ID         string
	ProviderID string
	Variants   []struct{ ID string }
}

func validateCatalogModel(ctx context.Context, process *exec.Cmd, settings worker.ModelSettings) error {
	var selected catalogModel
	if settings.Model == "" {
		if err := readModelCatalog(ctx, process, "/api/model/default", &selected); err != nil {
			return err
		}
	} else {
		var models []catalogModel
		if err := readModelCatalog(ctx, process, "/api/model", &models); err != nil {
			return err
		}
		index := slices.IndexFunc(models, func(model catalogModel) bool {
			return model.ProviderID+"/"+model.ID == settings.Model
		})
		if index >= 0 {
			selected = models[index]
		} else if len(models) != 0 {
			return fmt.Errorf("unsupported OpenCode model %q", settings.Model)
		}
	}
	if selected.ID == "" && selected.ProviderID == "" {
		selected = configuredReviewerModel(ctx, process, settings.Model)
	}
	if selected.ID == "" || selected.ProviderID == "" {
		return errors.New("OpenCode did not identify the selected model")
	}
	if settings.Effort == "" {
		return nil
	}

	var efforts []string
	for _, variant := range selected.Variants {
		efforts = append(efforts, variant.ID)
	}
	if len(efforts) > 0 {
		// ACP also offers "default" for every model that has effort variants.
		efforts = append(efforts, "default")
	}

	return validateEffort(selected.ProviderID+"/"+selected.ID, settings.Effort, efforts)
}

func validateEffort(model, effort string, offered []string) error {
	if len(offered) == 0 {
		return fmt.Errorf("OpenCode model %s does not offer reasoning effort variants; drop --effort to use its configured default", model)
	}
	if !slices.Contains(offered, effort) {
		return fmt.Errorf("unsupported reasoning effort %q for model %s; choose one of: %s", effort, model, strings.Join(offered, ", "))
	}
	return nil
}

func readModelCatalog(ctx context.Context, process *exec.Cmd, path string, result any) error {
	output, err := standaloneCommand(ctx, process, "api", "GET", path).Output()
	if err != nil {
		return fmt.Errorf("read OpenCode model catalog: %w", err)
	}
	var response struct{ Data json.RawMessage }
	if json.Unmarshal(output, &response) != nil || json.Unmarshal(response.Data, result) != nil {
		return errors.New("OpenCode returned an invalid model catalog")
	}
	return nil
}

// A standalone catalog can be empty for a locally configured provider.
// Only accept a model explicitly defined in OpenCode's resolved settings.
func configuredReviewerModel(ctx context.Context, process *exec.Cmd, requested string) catalogModel {
	var sources []openCodeConfigSource
	if !readMetadata(ctx, process, &sources, "debug", "config") {
		return catalogModel{}
	}

	var selection modelSelection
	if requested != "" {
		selection.ProviderID, selection.Model, _ = strings.Cut(requested, "/")
	} else {
		for i := len(sources) - 1; i >= 0; i-- {
			if raw, ok := sources[i].Info["model"]; ok {
				if json.Unmarshal(raw, &selection) != nil {
					return catalogModel{}
				}
				break
			}
		}
	}

	provider := configuredProviders(sources, selection)[selection.ProviderID]
	var models map[string]catalogModel
	if json.Unmarshal(provider["models"], &models) != nil {
		return catalogModel{}
	}
	model, ok := models[selection.Model]
	if !ok {
		return catalogModel{}
	}
	model.ID, model.ProviderID = selection.Model, selection.ProviderID
	return model
}
