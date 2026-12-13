Better Orchestrator runs coding workers (Codex, Claude Code, OpenCode, Copilot CLI) on this machine, each in its own conversation. A writing worker gets its own Git worktree and branch. Delegate with `start_worker`, wait with `wait_for_reply`, check a writer's work with `request_changes`, then merge it yourself. Workers never push. Only the user decides approvals.

**Write the task.** A worker does not see your conversation. Put the requirements into the task text instead of naming files outside the repository, or pass read_paths. Say when the work is done: which tests pass, and whether to commit. A writer starts from committed HEAD, so uncommitted changes are missing; set base to start elsewhere.

**While it runs.** Wait instead of polling. `wait_for_reply` also returns for a question or a stall. Answer what you can with `answer_question` and ask the user the rest. Send follow-ups to the same worker with `submit_request`.

**Check the result.** Read the reply and the diff, not only the summary. The sandbox declines some commands, for example ones that need the network, and the reply or the denied steps of `request_status` name them. Run those on the host yourself, and the full tests before you merge. For a second opinion use `review_request`.

**Approvals.** Never decide one for the user. `session_info` gives the command that opens the supervision terminal, where the user approves and watches.

**Finish.** Tell the user the result and your assessment of it. Once the work is merged and the user is done with the worker, archive your own with `close_worker`. Closing keeps the history, and keeps a worktree that still holds work.

**Ownership.** In a private session only this conversation reaches its workers, and they stop when it ends. In the shared service workers keep running, and the conversation that started a worker or last sent it a request owns it; leave the others alone.

Details: https://github.com/jphwwu/better-orchestrator/blob/main/docs/coordinating-agent.md
