package core

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/claudecode"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/opencode"
)

// list_models names its source per runtime. Codex lists its models only
// through its App Server (model/list) and OpenCode through opencode models in
// the read-only worker sandbox; both start a program, so the answer is cached
// for a few minutes and a runtime that does not answer in time is listed with
// the timeout as its reason. Claude Code has no catalog.

const (
	// modelCatalogTime is how long a fetched list is trusted.
	modelCatalogTime = 5 * time.Minute
	// modelCatalogTimeout bounds one fetch.
	modelCatalogTimeout = 20 * time.Second
)

// claudeCodeNoCatalog is what list_models says of Claude Code instead of a list.
const claudeCodeNoCatalog = "no catalog: accepts the aliases and model IDs Claude Code accepts; " +
	"default from settings; efforts not supported by this backend"

// ModelCatalogInput selects what list_models lists; an empty runtime lists all.
type ModelCatalogInput struct {
	Runtime Runtime `json:"runtime,omitempty" jsonschema:"List only this runtime's models: codex, opencode, claude-code or copilot. By default all four"`
}

// ModelCatalogReport answers list_models.
type ModelCatalogReport struct {
	Runtimes []RuntimeModels `json:"runtimes"`
}

// RuntimeModels is what list_models knows of one runtime.
type RuntimeModels struct {
	Runtime Runtime `json:"runtime"`
	Name    string  `json:"name"`
	// Source says where the list comes from, or why there is none.
	Source string `json:"source"`
	// Catalog is false for a runtime that has no list of models.
	Catalog bool `json:"catalog"`
	// Models are the models a worker can start with, in the runtime's order.
	Models []CatalogModel `json:"models,omitempty"`
	// DefaultModel is the model a worker runs with when the start names none,
	// where the runtime says it.
	DefaultModel string `json:"default_model,omitempty"`
	// Note explains the list or the lack of one.
	Note string `json:"note,omitempty"`
	// Reason says why there is no list: not signed in, no answer in time, or
	// the failure.
	Reason string `json:"reason,omitempty"`
	// Cached is true when the list is an earlier answer; AsOf is when the
	// runtime gave it.
	Cached bool       `json:"cached,omitempty"`
	AsOf   *time.Time `json:"as_of,omitempty"`
}

// CatalogModel is one model of a catalog.
type CatalogModel struct {
	Model string `json:"model"`
	// Default marks the model the runtime starts with.
	Default       bool     `json:"default,omitempty"`
	DefaultEffort string   `json:"default_effort,omitempty"`
	Efforts       []string `json:"efforts,omitempty"`
}

// modelSource fetches a runtime's catalog.
type modelSource struct {
	Name  string
	Fetch func(ctx context.Context) ([]CatalogModel, error)
	// Note explains what the list leaves out.
	Note string
}

// modelCatalogs holds the fetched lists. override, timeout and cacheTime
// replace the real sources and limits in tests.
type modelCatalogs struct {
	mu      sync.Mutex
	entries map[Runtime]*catalogEntry

	override  map[Runtime]modelSource
	timeout   time.Duration
	cacheTime time.Duration
	// claudeDefault reads Claude Code's configured model.
	claudeDefault func() (string, error)
}

// catalogEntry is the cached list of one runtime; fetch serializes the
// fetches, so a second caller finds the first one's answer.
type catalogEntry struct {
	fetch  sync.Mutex
	models []CatalogModel
	at     time.Time
	filled bool
}

func (c *modelCatalogs) entry(runtime Runtime) *catalogEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[Runtime]*catalogEntry)
	}
	if c.entries[runtime] == nil {
		c.entries[runtime] = &catalogEntry{}
	}
	return c.entries[runtime]
}

func (c *modelCatalogs) limits() (timeout, cacheTime time.Duration) {
	timeout, cacheTime = c.timeout, c.cacheTime
	if timeout == 0 {
		timeout = modelCatalogTimeout
	}
	if cacheTime == 0 {
		cacheTime = modelCatalogTime
	}
	return timeout, cacheTime
}

func (s *Service) modelSourceOf(runtime Runtime) (modelSource, bool) {
	if source, ok := s.models.override[runtime]; ok {
		return source, true
	}
	switch runtime {
	case RuntimeCodex:
		return modelSource{
			Name:  "codex app-server, method model/list",
			Fetch: s.fetchCodexModels,
			Note:  "prefer --model FAMILY (such as astra) for the latest version, or pass the exact ID to pin it; --effort LEVEL must be supported by that model",
		}, true
	case RuntimeOpenCode:
		return modelSource{
			Name:  "opencode models, run in the read-only worker sandbox with the credentials a worker would use",
			Fetch: s.fetchOpenCodeModels,
			Note:  "the list names provider/model only; better-orchestrator models --runtime opencode --check PROVIDER/MODEL shows the effort variants of one",
		}, true
	case RuntimeCopilot:
		return modelSource{
			Name:  "copilot --acp, the catalog of a session/new in an empty home (no prompt)",
			Fetch: s.fetchCopilotModels,
			Note:  "start a worker with --model ID, a bare model ID such as gpt-6.2-sol, or auto to let Copilot pick per request",
		}, true
	default:
		return modelSource{}, false
	}
}

// copilotScratch is the directory below the state directory that holds
// the throwaway sessions of Copilot's model list and model check.
const copilotScratch = "copilot-scratch"

// copilotBackend is the Copilot CLI backend of the service.
func (s *Service) copilotBackend() copilot.Backend {
	return copilot.Backend{Scratch: filepath.Join(s.stateDir, copilotScratch), StateDirectories: s.stateDirectories()}
}

// reportCopilotScratch preserves old scratch directories. Their names do not
// establish ownership, and an absent process note does not prove non-use.
func (s *Service) reportCopilotScratch() {
	scratch := filepath.Join(s.stateDir, copilotScratch)
	info, err := os.Lstat(scratch)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err == nil && info.IsDir() {
		if entries, err := os.ReadDir(scratch); err == nil && len(entries) == 0 {
			return
		}
	}
	log.Printf("keep unregistered Copilot CLI scratch at %s; inspect its files and check for open files with lsof +D %q", scratch, scratch)
}

func (s *Service) fetchCopilotModels(ctx context.Context) ([]CatalogModel, error) {
	names, err := s.copilotBackend().Models(ctx)
	if err != nil {
		return nil, err
	}

	models := make([]CatalogModel, 0, len(names))
	for _, name := range names {
		models = append(models, CatalogModel{Model: name})
	}
	return models, nil
}

func (s *Service) fetchCodexModels(ctx context.Context) ([]CatalogModel, error) {
	// The App Server needs a working directory, and the list does not depend
	// on a repository.
	directory, err := os.MkdirTemp("", "better-orchestrator-models-")
	if err != nil {
		return nil, fmt.Errorf("create the model list directory: %w", err)
	}
	defer os.RemoveAll(directory)

	options, err := codex.ModelOptions(ctx, s.binary, directory)
	if err != nil {
		return nil, err
	}

	return codexCatalogModels(options), nil
}

func codexCatalogModels(options []codex.ModelOption) []CatalogModel {
	models := make([]CatalogModel, 0, len(options))
	for _, option := range options {
		model := CatalogModel{Model: option.Model, Default: option.IsDefault, DefaultEffort: option.DefaultEffort}
		for _, effort := range option.SupportedEfforts {
			model.Efforts = append(model.Efforts, effort.Effort)
		}
		models = append(models, model)
	}
	return models
}

func (s *Service) fetchOpenCodeModels(ctx context.Context) ([]CatalogModel, error) {
	names, err := opencode.ListModels(ctx, "", s.stateDirectories())
	if err != nil {
		return nil, err
	}

	models := make([]CatalogModel, 0, len(names))
	for _, name := range names {
		models = append(models, CatalogModel{Model: name})
	}
	return models, nil
}

// ListModels lists the models of each runtime with the source of the list. A
// runtime that is not signed in is listed with the reason and no list.
func (s *Service) ListModels(ctx context.Context, input ModelCatalogInput) (ModelCatalogReport, error) {
	selected, err := s.selectRuntimes(input.Runtime)
	if err != nil {
		return ModelCatalogReport{}, err
	}

	report := ModelCatalogReport{Runtimes: make([]RuntimeModels, len(selected))}
	var group sync.WaitGroup
	for index, runtime := range selected {
		group.Go(func() { report.Runtimes[index] = s.listRuntimeModels(ctx, Runtime(runtime)) })
	}
	group.Wait()

	return report, nil
}

func (s *Service) listRuntimeModels(ctx context.Context, runtime Runtime) RuntimeModels {
	result := RuntimeModels{Runtime: runtime, Name: runtime.Label()}
	if signIn := s.signInOf(ctx, runtime); signIn.State == SignInNo {
		result.Source = "none: " + runtime.Label() + " is not signed in"
		result.Reason = signIn.Reason
		return result
	}

	if runtime == RuntimeClaudeCode {
		return s.describeClaudeCodeModels(result)
	}

	source, ok := s.modelSourceOf(runtime)
	if !ok {
		result.Source = "none"
		result.Reason = "no model list for runtime " + string(runtime)
		return result
	}
	result.Source, result.Catalog, result.Note = source.Name, true, source.Note

	timeout, cacheTime := s.models.limits()
	entry := s.models.entry(runtime)
	entry.fetch.Lock()
	defer entry.fetch.Unlock()
	if entry.filled && s.currentTime().Sub(entry.at) < cacheTime {
		at := entry.at
		result.Models, result.Cached, result.AsOf = entry.models, true, &at
		return result
	}

	fetchContext, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	models, err := source.Fetch(fetchContext)
	switch {
	case err == nil:
		at := s.currentTime()
		entry.models, entry.at, entry.filled = models, at, true
		result.Models, result.AsOf = models, &at
	case errors.Is(fetchContext.Err(), context.DeadlineExceeded) && ctx.Err() == nil:
		result.Reason = fmt.Sprintf("%s did not answer within %s", runtime.Label(), timeout)
	default:
		result.Reason = err.Error()
	}
	return result
}

// describeClaudeCodeModels says that Claude Code has no catalog and what
// default its settings give.
func (s *Service) describeClaudeCodeModels(result RuntimeModels) RuntimeModels {
	result.Source = "none: Claude Code has no model catalog"
	result.Note = claudeCodeNoCatalog

	read := s.models.claudeDefault
	if read == nil {
		read = claudecode.ConfiguredModel
	}
	model, err := read()
	switch {
	case err != nil:
		result.Reason = "could not read the default model from the Claude Code settings: " + err.Error()
	case model == "":
		result.Note += "; the settings name no model, so Claude Code picks its own default"
	default:
		result.DefaultModel = model
	}
	return result
}
