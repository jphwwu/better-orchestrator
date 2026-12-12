package core

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// A family is one word of letters, such as astra. A name with a digit or a
// separator, such as a custom provider's my-model, stays an exact model ID that
// the catalog need not list.
const codexFamilyPattern = `[[:alpha:]]+`

var codexVersionedModel = regexp.MustCompile(`^gpt-([0-9]+(?:\.[0-9]+)*)-(` + codexFamilyPattern + `)$`)
var codexFamilyName = regexp.MustCompile(`^` + codexFamilyPattern + `$`)

func needsCodexFamily(runtime Runtime, model string) bool {
	return runtime.orDefault() == RuntimeCodex && codexFamilyName.MatchString(model)
}

type modelResolver func(Runtime, worker.ModelSettings) (worker.ModelSettings, error)

func (s *Service) resolveLaunchModels(ctx context.Context, launch *WorkerStartPreview) error {
	resolve := s.codexModelResolver(ctx)
	var err error
	launch.ModelSettings, err = resolve(launch.Runtime, launch.ModelSettings)
	if err != nil {
		return err
	}
	launch.Reviewer, err = launch.Reviewer.resolveModelFamilies(resolve)
	return err
}

// Each admission reads the current catalog at most once, even when the writer,
// reviewers and verifier all name families. The list_models cache is for display.
func (s *Service) codexModelResolver(ctx context.Context) modelResolver {
	var models []CatalogModel
	return func(runtime Runtime, settings worker.ModelSettings) (worker.ModelSettings, error) {
		if !needsCodexFamily(runtime, settings.Model) {
			return settings, nil
		}
		if models == nil {
			source, _ := s.modelSourceOf(RuntimeCodex)
			timeout, _ := s.models.limits()
			fetchContext, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			var err error
			models, err = source.Fetch(fetchContext)
			if err != nil {
				return settings, codexFamilyCatalogError(settings.Model, err)
			}
		}

		return resolveCodexFamily(settings, models)
	}
}

func codexFamilyCatalogError(family string, err error) error {
	return fmt.Errorf("resolve Codex model family %q: could not read the catalog: %w; available families: unavailable", family, err)
}

func resolveCodexFamily(settings worker.ModelSettings, models []CatalogModel) (worker.ModelSettings, error) {
	families := newestCodexFamilyModels(models)
	selected, ok := families[settings.Model]
	if !ok {
		// Codex can list exact model IDs that do not start with gpt-.
		if slices.ContainsFunc(models, func(model CatalogModel) bool { return model.Model == settings.Model }) {
			return settings, nil
		}
		available := strings.Join(slices.Sorted(maps.Keys(families)), ", ")
		return settings, fmt.Errorf("unknown Codex model family %q; available families: %s", settings.Model, cmp.Or(available, "none"))
	}
	if settings.Effort != "" && !slices.Contains(selected.model.Efforts, settings.Effort) {
		return settings, fmt.Errorf("unsupported reasoning effort %q for model %q (family %q); available efforts: %s",
			settings.Effort, selected.model.Model, settings.Model, cmp.Or(strings.Join(selected.model.Efforts, ", "), "none"))
	}
	settings.Model = selected.model.Model
	return settings, nil
}

type codexFamilyModel struct {
	model   CatalogModel
	version []string
}

func newestCodexFamilyModels(models []CatalogModel) map[string]codexFamilyModel {
	families := make(map[string]codexFamilyModel)
	for _, model := range models {
		parts := codexVersionedModel.FindStringSubmatch(model.Model)
		if parts == nil {
			continue
		}
		version, family := strings.Split(parts[1], "."), parts[2]
		previous, found := families[family]
		if !found || slices.CompareFunc(version, previous.version, compareVersionNumbers) > 0 {
			families[family] = codexFamilyModel{model: model, version: version}
		}
	}
	return families
}

func compareVersionNumbers(left, right string) int {
	left, right = strings.TrimLeft(left, "0"), strings.TrimLeft(right, "0")
	if order := cmp.Compare(len(left), len(right)); order != 0 {
		return order
	}
	return strings.Compare(left, right)
}
