# Issue tracker

Specs and tickets live in the maintainer's private repository
[`jphwwu/better-orchestrator-tickets`](https://github.com/jphwwu/better-orchestrator-tickets), checked out next to the
main checkout (the first path of `git worktree list`), that is at `<main checkout>/../better-orchestrator-tickets`.
Contributors without access open GitHub issues in this repository instead. Security problems are reported as described
in [`SECURITY.md`](../../SECURITY.md), never in a public issue.

Since December 12, 2026, open tickets are **GitHub Issues** in `jphwwu/better-orchestrator-tickets`; use `gh` with
`-R jphwwu/better-orchestrator-tickets`.

- Specs stay files at `<feature>/spec.md` in the tickets repository. Closed Markdown tickets under
  `<feature>/issues/` are the archive; `releases/mapping.md` there maps old ticket IDs to issues.
- Create a ticket with `gh issue create -R jphwwu/better-orchestrator-tickets --title "…" --body-file <file>` and one
  [triage label](triage-labels.md). Hard dependencies are GitHub's "Blocked by" relation, not a line in the text.
- An epic is an issue titled `Epic: <outcome>` with the label `epic`; its stories are sub-issues. Epics and stories
  are in the maintainer's Releases project, where the `Release` field groups them.
- A ticket whose change hands events between processes lists the failure paths as acceptance criteria: the receiver
  exits, reads late or never answers, two receivers, an older build on one side. See "Delivery between processes" in
  [`CODING_STANDARDS.md`](../../CODING_STANDARDS.md).
- Fetch a ticket with `gh issue view <number> -R jphwwu/better-orchestrator-tickets --comments`. Discuss in issue
  comments.
- To close an implemented ticket, check the verified acceptance criteria, record the verification in a comment, and
  close the issue. Close the epic after its stories have landed and the integration review is complete.

When dispatching an implementation ticket with approved `Proposed model` and `Reasoning level` fields, pass both values explicitly when launching its fresh implementer. Use the same pair on retries. If the requested pair is unavailable, report the affected ticket and ask before substituting.
