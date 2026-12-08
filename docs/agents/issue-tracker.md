# Local Markdown issue tracker

Specs and tickets live in the maintainer's private repository `better-orchestrator-tickets`, checked out next to the main checkout (the first path of `git worktree list`), that is at `<main checkout>/../better-orchestrator-tickets`. Contributors without access open GitHub issues instead. Security problems are reported as described in [`SECURITY.md`](../../SECURITY.md), never in a public issue.

Keep each feature in its own directory of that repository.

- Publish the spec at `<feature>/spec.md`.
- Publish each implementation ticket at `<feature>/issues/<NN>-<slug>.md`. Number tickets from `01` in dependency order.
- Near the top of each ticket, record `Status:` using a [triage label](triage-labels.md) and `Blocked by:` using ticket numbers or `None`.
- A ticket whose change hands events between processes lists the failure paths as acceptance criteria: the receiver exits, reads late or never answers, two receivers, an older build on one side. See "Delivery between processes" in [`CODING_STANDARDS.md`](../../CODING_STANDARDS.md).
- Fetch a ticket by its path or by its number within the feature. Append discussion under `## Comments` at the end of its file.
- To close an implemented ticket, check the verified acceptance criteria, record the verification under `## Comments`, and set `Status: resolved`. Resolve the spec after its tickets have landed and the integration review is complete.

When dispatching an implementation ticket with approved `Proposed model` and `Reasoning level` fields, pass both values explicitly when launching its fresh implementer. Use the same pair on retries. If the requested pair is unavailable, report the affected ticket and ask before substituting.
