# Refresh the TUI with incremental snapshots

**Accepted.** Ticket #66.

The TUI polled the user socket every 150 ms for the full JSON snapshot of each session it displayed. An idle service with accumulated history could send over 113 MB per response. Encoding, copying and decoding that data took CPU in the service and in every TUI. Session discovery fetched the same full history once a second.

## Decision

The TUI opts in with `GET /snapshot?view=2` on each session's user socket. It sends its previous revision and receives HTTP 204 with no body when the requested view has not changed. Changed responses carry worker and request summary upserts and, when needed, a new worker order. The order and each worker's request IDs tell the client what to remove. The TUI supplies the selected worker for tasks, replies, tool metadata, thinking and review details. It subscribes to output for open tool groups by request, turn and item ID. Request IDs distinguish steps that reuse an item ID, such as messages sent now. Reply text and subscribed tool output have their own revisions, so a change to a request's status or read state does not send its reply again. Session discovery requests summaries.

The service compares the projected rows under the state mutex and assigns a revision to a changed row before encoding the response. That covers in-memory changes before a checkpoint, persisted changes, and clock-driven worker fields such as model call age. The TUI keeps the existing refresh interval and evaluates the scope's idle cutoff against its clock. Each service starts a fresh revision sequence so a reconnect after restart resets the cached view.

The bare snapshot route and its run filter still serve the original JSON for older TUIs and `ps`. An older shared or private service ignores the new query parameters and returns the original snapshot, which a current TUI can read. The service still accepts the original `view=1` request for older TUIs. A current TUI against a service that only knows `view=1` reads the original full snapshot until the service is updated. The coordinator socket still has no snapshot route.

An incremental response with `no_live_workers: true` explicitly confirms that the unfiltered worker list is empty. The TUI uses this field from a successful refresh of its selected session for the first-run guide. An unchanged response preserves the confirmation from the last successful refresh. Clients still read older snapshots without this field for ordinary navigation.

Worker upserts can include `list_activity`, an optional projection of the active or next request and its activity evidence. It carries a restricted task label, occurrence times when available and whether the service knows a coordinator. Changing the selected conversation or refreshing a view leaves those times intact. An older client can ignore the field, and a response from an older service has no such projection.

## Measurement

`BenchmarkTUISnapshotRefresh` creates 11 workers with 44 completed requests and about 114 MB of reply and tool output. It exercises the real HTTP handler and client in memory. The busy fixture also runs a held turn for each worker through a scripted Codex App Server. Once the turns are ready, they stream no replies or tool output during the measurement. Run the benchmark and inspect the two profile labels to compare both refresh paths on the same histories.

```sh
BETTER_ORCHESTRATOR_COPILOT=/nonexistent/copilot nice -n 10 go test ./internal/local \
  -run '^$' -bench '^BenchmarkTUISnapshotRefresh$' -benchtime=12x \
  -cpuprofile "$TMPDIR/tui-refresh.pprof" -o "$TMPDIR/tui-refresh.test"

go tool pprof -top -tagfocus='refresh=service' "$TMPDIR/tui-refresh.test" "$TMPDIR/tui-refresh.pprof"
go tool pprof -top -tagfocus='refresh=client' "$TMPDIR/tui-refresh.test" "$TMPDIR/tui-refresh.pprof"
```

The benchmark counts response body bytes per refresh and reports process CPU time spent inside the handler and in the remaining client work. It excludes socket I/O and terminal rendering.

Measured on an Apple M5 Pro with Go 1.27.5. CPU values are totals for 12 refreshes per window. Each busy worker was inside a held turn throughout the measurement.

| Active workers | Windows | Original body bytes per refresh | Revised body bytes per refresh | Service CPU, original → revised | Client CPU, original → revised |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 0 | 1 | 114,422,302 | 0 | 969.927 → 1.157 ms | 1,718.307 → 0.072 ms |
| 0 | 2 | 114,422,302 | 0 | 1,923.307 → 1.671 ms | 3,517.074 → 0.085 ms |
| 11 | 1 | 114,427,614 | 0 | 1,053.434 → 1.251 ms | 1,637.839 → 0.062 ms |
| 11 | 2 | 114,427,614 | 0 | 1,756.812 → 3.473 ms | 3,078.854 → 0.173 ms |

The service profile attributes most handler time to JSON string quoting under `GET /snapshot`. Reading JSON strings dominates the client profile. At one refresh per 150 ms, the revised idle request path accounts for about 0.07% of one core with one window and 0.10% with two.

### One selected worker streaming tool output

`BenchmarkTUISnapshotStreamingRefresh` uses the same 114 MB history with 11 workers. One selected worker runs a scripted turn that emits a 256-byte tool output chunk every 150 ms. Its tool group is open. Each measured refresh follows a new chunk. The CPU measurements cover the refresh itself. The revised response carries the current output of the updated step.

```sh
BETTER_ORCHESTRATOR_COPILOT=/nonexistent/copilot nice -n 10 go test ./internal/local \
  -run '^$' -bench '^BenchmarkTUISnapshotStreamingRefresh$' -benchtime=12x
```

Measured on an Apple M5 Pro with Go 1.27.5. The values below are averages per refresh across 12 refreshes.

| Refresh path | Response body bytes | Service CPU | Client CPU |
| --- | ---: | ---: | ---: |
| Original | 114,425,040 | 80,430 µs | 119,323 µs |
| Incremental | 2,082 | 166 µs | 93.75 µs |
