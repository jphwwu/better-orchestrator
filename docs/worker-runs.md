# Worker runs

Give related workers the same run label so you can identify them together in the worker list. Each worker keeps its own name, kind, and owner. You can label workers on different repositories or runs of the same repository.

## CLI

```sh
better-orchestrator start --repo . --task 'Inspect the checkout.' --run 'Release audit'
better-orchestrator rename --worker WORKER_ID --run 'Release follow-up'
better-orchestrator rename --worker WORKER_ID --run ''
better-orchestrator list
```

Supply `--name` to change the display name, `--run` to change the run label, or both in the same `rename` command. An empty `--run` clears the label. An empty `--name` restores the repository directory name.

## MCP

| Tool | Example arguments |
|---|---|
| `start_worker` | `{"repository":".","task":"Inspect the checkout.","run_label":"Release audit"}` |
| `rename_worker` | `{"worker_id":"WORKER_ID","run_label":"Release follow-up"}` |
| `rename_worker` | `{"worker_id":"WORKER_ID","run_label":""}` |

Pass `name`, `run_label`, or both to `rename_worker`. Each omitted field keeps its current value.

Worker list and status results include `run_label` when set. Better Orchestrator strips terminal escapes and control characters and collapses whitespace in labels. It saves the label across service restarts, follow-up requests, and owner transfers. Labels belong to individual workers, so changing one worker's label only updates that worker.

An independent reviewer copies the writer’s current label when Better Orchestrator creates the reviewer. Corrections run on the original writing worker, and each fresh reviewer copies the writer’s label at that point.

To replay a start receipt, use the same submission ID and the original start arguments, including the original run label. Any later label edit remains in effect.
