# Named worker profiles

Save settings you use regularly under a profile name. The shared service and private MCP sessions use the same `worker-profiles.json` in your private state directory, normally `~/.better-orchestrator`. Profiles can store the runtime, role, kind, and model and reasoning effort settings supported by that runtime. The file accepts only these settings and the profile name. The service reads it from the private state directory.

## CLI

```sh
better-orchestrator profile save implementer --runtime codex --role writing --kind implementer --model gpt-6.2-sol --effort high
better-orchestrator profile save reviewer --runtime claude-code --role read-only --kind reviewer
better-orchestrator profile list
better-orchestrator profile show implementer
better-orchestrator start --preview --profile implementer
better-orchestrator start --profile implementer --repo /path/to/repo --task "Implement the feature."
better-orchestrator start --preview --profile reviewer
better-orchestrator start --profile reviewer --repo /path/to/repo --task "Review the current changes."
better-orchestrator profile edit implementer --effort medium
better-orchestrator profile remove reviewer
```

Nonempty start options override the corresponding profile settings. For example, `start --preview --profile implementer --role read-only` resolves to a read-only worker. Omitted settings fall through to the existing defaults. The preview reports the role, kind, runtime, model, effort and approval behavior without contacting a runtime or opening a checkout. Empty model and effort values in the preview defer to runtime configuration. The runtime checks model availability and model-specific effort support when it opens a session.

Use `profile edit` to change only the supplied fields. Pass an empty value such as `--effort ""` to clear a saved setting. The TUI worker details and the CLI and MCP list and status results show the selected profile and worker settings. Edits and removal apply to future starts. Retrying an accepted submission ID returns its original receipt even after the profile changes.

## MCP

| Tool | Arguments |
|---|---|
| `save_worker_profile` | `name` and any of `runtime`, `role`, `kind`, `model`, `effort` |
| `list_worker_profiles` | None |
| `inspect_worker_profile` | `name` |
| `edit_worker_profile` | `name` and the settings to change. An empty string clears a saved setting. |
| `remove_worker_profile` | `name` |
| `preview_worker_start` | `profile` and any explicit overrides |
| `start_worker` | `profile`, `repository`, `task` and any explicit overrides |

For example, call `preview_worker_start` with `{"profile":"reviewer"}`. Use the same profile in `start_worker` with `{"profile":"reviewer","repository":"/path/to/repo","task":"Review the current changes."}`.
