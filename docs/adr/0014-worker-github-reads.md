# GitHub reads through the service

**Accepted for ticket #29, December 12, 2026.**

The coordinator can grant a worker read access to named github.com repositories at start. The service runs its own gh executable from the filesystem root. Each tool operation selects a fixed GraphQL query. Repository names, item numbers and page cursors travel as variables. The service checks the repository identity in the reply and removes related issues belonging to repositories outside the grant.

Codex receives a dynamic tool. Claude Code uses SDK-hosted MCP over its control pipes. OpenCode uses the existing per-worker authenticated HTTP MCP channel and checks the session and active request. All three use the same query implementation. The service keeps GitHub credentials and gh diagnostics on the host. A Codex worker receiving the tool must confirm its named filesystem permission profile, which denies reading the GitHub CLI configuration and linked credential files.

A network-enabled host step would let worker-edited code use the owner's credentials. GitHub writes stay with the coordinator. The worker's shell keeps its existing network policy. [Worker commands](../worktree-commands.md#github-reads)
