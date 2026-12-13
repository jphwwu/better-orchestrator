Better Orchestrator runs coding workers (Codex, Claude Code, OpenCode, Copilot CLI) on this machine, each in its own conversation. A worker only reads unless you start it with role writing; a writer gets its own Git worktree and branch. Delegate with `start_worker`, wait with `wait_for_reply`, check a writer's work with `request_changes`, then merge it yourself. Workers never push. Only the user decides approvals.

**Write the task.** A worker does not see your conversation. Put the requirements into the task text instead of naming files outside the repository, or pass read_paths. Say when it is done, for example which tests pass. A writer starts from committed HEAD, without your uncommitted changes, or from base, and commits on its branch unless you say otherwise.

**While it runs.** Wait, do not poll. `wait_for_reply` also returns for a question or a stall. Answer what you can with `answer_question` and ask the user the rest. Send follow-ups to the same worker with `submit_request`.

**Check the result.** Read the reply and the diff. The sandbox has no network and blocks some commands: run denied and failed steps from `request_status` on the host, and the full tests before merging. For a review, start a read-only worker in the writer's worktree with diff_base: it sees the whole project. `review_request` shows only the diff.

**Approvals.** Never decide one for the user. `session_info` gives the command that opens the supervision terminal, where they approve and watch.

**Finish.** Tell the user the result and your assessment. Once the work is merged and the user is done, archive your worker with `close_worker`. Closing keeps the history and a worktree that holds work.

**Ownership.** In a private session only this conversation reaches its workers, and they stop when it ends. In the shared service workers keep running, and the conversation that started a worker or last sent it a request owns it; leave the others alone.

Details: https://github.com/jphwwu/better-orchestrator/blob/main/docs/coordinating-agent.md
