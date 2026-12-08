# Security policy

Better Orchestrator is a prototype. Only the latest commit on `main` is supported; there are no releases.

## Report a vulnerability

Please report security problems privately through GitHub: open the repository's **Security** tab and choose **Report a vulnerability**. This needs private vulnerability reporting to be enabled on the repository. If the button is missing, open an issue that asks for a private contact, without any details of the problem. Do not describe the vulnerability in a public issue.

Include what you ran, what you expected the sandbox or the approval flow to prevent, and what happened instead. Reports are answered on a best-effort basis.

## What counts

Better Orchestrator runs coding agents under your login. Reports are most useful when a worker gets more than it should, for example:

- a worker writes outside its worktree, or reaches the network, without an approval;
- a command runs with more rights than the approval the user saw;
- something other than the user decides an approval or a worker question;
- a coordinating agent reaches another conversation's workers.

Out of scope: programs that already run under your login, since they can reach the local sockets like the TUI does (see "Approval trust boundary" in the [README](README.md)), and anything a worker does within the rights the user saw and allowed in the approval. The sandbox limits are described in [docs/worktree-commands.md](docs/worktree-commands.md).
