Better Orchestrator runs coding workers (Codex, Claude Code, OpenCode, Copilot CLI) on this machine, each in its own conversation. Workers default to read-only. Role writing gets a Git worktree and branch. Delegate with `start_worker`, wait with `wait_for_reply`, check a writer's work with `request_changes`, then merge it yourself. Workers never push. Only the user decides approvals.

**Write the task.** A worker does not see your conversation. State requirements and tests. Pass read_paths for external files. Writers start from committed HEAD or base and commit unless told otherwise.

**While it runs.** Wait, do not poll. `wait_for_reply` also returns for a question or a stall. Answer what you can with `answer_question` and ask the user the rest. Send follow-ups to the same worker with `submit_request`.

**Confirm receipt.** After processing events, pass ack_id or bundle_id as ack on your next wait or as ack_id to `ack_delivery`. Deduplicate results by request_id. Status reads leave delivery pending.

**Check the result.** Read the reply and the diff. The sandbox has no network and blocks some commands: run denied and failed steps from `request_status` on the host, and the full tests before merging. For a review, start a read-only worker in the writer's worktree with diff_base: it sees the whole project. `review_request` shows only the diff.

**Approvals.** Never decide one for the user. `session_info` gives the command that opens the supervision terminal, where they approve and watch.

**Finish.** Tell the user the result and your assessment. Once the work is merged and the user is done, archive your worker with `close_worker`. Closing keeps the history and a worktree that holds work.

**Ownership.** Private workers stop with the session. Shared workers keep running. Only the conversation that started a worker or last sent it a request can confirm results.

Details: https://github.com/jphwwu/better-orchestrator/blob/main/docs/coordinating-agent.md
