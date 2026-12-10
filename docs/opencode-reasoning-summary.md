# Reasoning summaries of OpenAI models in OpenCode workers

OpenAI models never return their raw reasoning, only a summary, and only over the Responses API when the request asks for one (`reasoning.summary`). Without the summary an OpenCode worker shows tool calls but no thinking. This page records what OpenCode 2.5.1 does for the `github-copilot` and `openai` providers, what Better Orchestrator changes, and what you can set yourself.

Researched in OpenCode 2.5.1 (`anomalyco/opencode`, tag `v2.5.1`, December 10, 2026), paths relative to `packages/`.

## What OpenCode does

| Question | Answer | Source |
|---|---|---|
| Which API serves a Copilot GPT model? | The Responses API. Copilot's live model list names the endpoints per model, and OpenCode prefers `/v1/messages`, then `/responses`, then `/chat/completions`. Without a list, GPT-5 and later (except GPT-5 mini), Grok and MAI Code use `/responses`; the rest use `/chat/completions`. | `core/src/github-copilot/models.ts` (`endpoint`, `fallbackEndpoint`, `routeFor`) |
| And for the `openai` provider? | The Responses API (`@opencode/ai/providers/openai`). | `ai/src/providers/openai.ts` |
| Is the summary requested by default for Copilot? | No. The Copilot Responses route sets only `store: false` and `include: ["reasoning.encrypted_content"]`. | `ai/src/providers/open-responses-options.ts` (`statelessResponses`) |
| Where does Copilot get it? | Only from the effort variants (`low`, `medium`, `high`, ...) that OpenCode builds from `reasoning_effort` in Copilot's model list. Each carries `reasoningSummary: "auto"`. A session without a selected variant sends no summary request. | `core/src/github-copilot/models.ts` (`variants`), `core/src/variant.ts` (`responsesEffort`) |
| Is it requested by default for `openai`? | Yes, for GPT-5 models except `gpt-5-chat` and `gpt-5-pro`: `reasoningEffort: "medium"`, `reasoningSummary: "auto"`. | `ai/src/providers/openai-options.ts` (`gpt5DefaultOptions`) |
| Does the setting reach the request? | Yes. `reasoningSummary` becomes `reasoning: { effort, summary }` in the Responses body. A GPT model that reasons is forced on with it. | `ai/src/protocols/open-responses.ts`, `core/src/aisdk.ts` (`mapBodyToProviderOptions`) |
| Does ACP forward reasoning? | Yes. `session.reasoning.delta` becomes `agent_thought_chunk`, which Better Orchestrator shows as thinking (`internal/opencode/events.go`). | `cli/src/acp/translate.ts` |

Copilot models on the Chat Completions API (Gemini, GPT-5 mini by fallback, models whose list entry lacks `/responses`) redact their reasoning; no setting changes that.

## How a user sets it

OpenCode reads the same fields from its configuration files, from the legacy `provider` key and from the current `providers` key:

- One model: `provider.github-copilot.models.gpt-5.5.options.reasoningSummary` (legacy spelling), or `providers.github-copilot.models.gpt-5.5.settings.reasoningSummary`.
- Every model of a provider: `provider.github-copilot.options.reasoningSummary`, or `providers.github-copilot.settings.reasoningSummary`. A model that does not reason rejects the field, so prefer the per-model setting for Copilot, whose list mixes GPT, Claude and Gemini.
- One effort variant: `variants` of the model, with `reasoningSummary` in the variant's settings (Copilot already does this).

The values are `auto`, `concise` and `detailed`. Source: `core/src/v1/config/migrate.ts` (`migrateModel`), `schema/src/config/provider.ts`, `core/src/config/plugin/provider.ts` (`overlay`).

## What Better Orchestrator does

- **Writing workers:** the worker configuration gets `reasoningSummary: "auto"` in the settings of the selected model when the provider is `github-copilot` or `openai` (also through a user's provider with one of them as `canonical`) and the model is a reasoning GPT model: `gpt-5` and later, or an o-series model, but no `-chat` alias. Your own `reasoningSummary` wins: if the provider or the model already sets it in your configuration, nothing is added. A variant you select still overrides the model setting.
- **Read-only workers:** unchanged. They read your OpenCode configuration as it is, and Better Orchestrator does not resolve which model a read-only worker ends up with before it starts, so it cannot tell whether your configuration already sets the summary. To get thinking from a read-only Copilot GPT worker, set `reasoningSummary` for the model in your own OpenCode configuration as above, or choose an effort (`--effort`), which selects a variant that carries it.
- **What the TUI shows:** the summary appears as a Thinking block, in separate blocks before and after a tool call. OpenAI summarizes in pieces, so a short step may produce no block. A block that finishes empty shows **Thinking (hidden by the provider)**.

Not yet checked against a real Copilot account; the owner checks this on the work Mac.
