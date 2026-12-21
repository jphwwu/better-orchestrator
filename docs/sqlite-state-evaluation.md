# SQLite against the JSON history: measurements and recommendation

Ticket #134. This is a decision basis, not a migration. The prototype and its data live in
[`experiments/sqlite-state/`](../experiments/sqlite-state/README.md); nothing in the Go module, the state directory or the service changed.

## Recommendation

**Recommendation: keep the current JSON format for 1.0.0.** SQLite speeds up bundle confirmation, indexed lookups and startup in this prototype. Migration adds a dependency and changes backup, repair and recovery. Batched confirmation improves the largest measured gap within the existing format ([details](#alternative-that-keeps-the-format)). Revisit SQLite if startup exceeds the required latency or indexed cross-record queries become a feature.

## What was built and what could not be

- A Python 3 prototype (SQLite 3.55 from the standard library) with both formats behind the `requestState` operations:
  pair commit of worker and request (`writeRecord`), request checkpoint, bundle write, bundle confirmation, start recovery.
  The JSON side follows `history_write.go` (stage directory, rename to `.history-pending`, finish), `writeState`
  (temp file, fsync, rename) and `delivery_bundle_store.go`.
- **No Go prototype.** The module has no SQLite driver, the worker sandbox has no network and `go build` is blocked here:
  `runtime/cgo: _cgo_export.c:3:10: fatal error: 'stdlib.h' file not found` (the sandbox exposes no C SDK headers; the current
  tree needs cgo on macOS already for `internal/keychain` and `internal/sandbox`). A future Go prototype would need a separate driver selection and dependency review.
- Consequence for the numbers: JSON parsing and object building run in Python (slower than Go), so absolute startup times
  overstate both formats. Syscall and fsync costs are the same as in Go because both stores issue F_FULLFSYNC (macOS) like
  `File.Sync`. Treat the ratios as estimates from the prototype rather than Go production measurements. Caches are warm; dropping the page cache needs root.

Test run: `python3 -m unittest discover -s tests -t .` in `experiments/sqlite-state` (42 tests, all passing).

## Measurements

Apple M5 Pro, macOS, APFS, SSD, Python 3.15.3, SQLite 3.55.0, strict durability for both (`F_FULLFSYNC`; SQLite `journal_mode=WAL`,
`synchronous=FULL`, `fullfsync=ON`, `checkpoint_fullfsync=ON`). Raw output: `experiments/sqlite-state/results/*.json`.
Input: 100 workers, 10,000 requests, mean reply 10 kB (88 MB of JSON in 10,301 files; 92 MB database), 100 unconfirmed bundles of 20 results,
5,000 confirmed IDs. A 1,000-request / 8.9 MB input is in `small-1k-requests.json` and shows the same ratios.

| Measurement (10,000 requests) | JSON files | SQLite (WAL) |
|---|---|---|
| Start: recover and load all workers, requests, bundles (median of 5) | 0.357 s | 0.165 s |
| Start, summaries only (not what the service does today) | n/a, needs every file | 0.007 s |
| Read one request by ID, median / p95 | 0.029 / 0.048 ms | 0.017 / 0.040 ms |
| Undelivered finished requests of one owner | 0.45 s (reads all files) | 0.6 ms (index) |
| Streaming: 300 checkpoints, reply grows to 300 kB, total | 1.08 s | 1.35 s |
| Streaming: per checkpoint median / p95 | 3.9 / 4.7 ms | 4.0 / 6.8 ms |
| Streaming: bytes written for 300 kB of reply | 47.6 MB (155x) | 52.2 MB WAL frames (170x) |
| Streaming with append-only chunk rows instead (SQLite only) | n/a | 3.4 MB (11x), 3.0 ms median |
| Confirm a bundle of 20 results, median / p95, idle | 78 / 93 ms | 4.8 / 7.6 ms |
| Same, while another request streams checkpoints (one lock, as `Service.mu`) | 89 / 107 ms | 5.0 / 9.8 ms |
| Same lock wait of the streaming side, p95 | 4.8 ms | 4.6 ms |
| JSON with one staged batch for the 20 delivered flags (no SQLite) | 27.8 / 33.7 ms idle, 28.0 / 44.7 ms under streaming | |

Reading the numbers:

- **Streaming is a tie.** Each checkpoint costs one full sync either way; SQLite rewrites the page(s) of the row, JSON the file.
  Both are quadratic in the reply length. Only a changed data model (append-only chunks) removes that, and it would work
  on JSON as well (append to a log file) at the price of a new record format.
- **Confirmation is where SQLite wins**: 20 per-request checkpoints with a full sync each against one commit. The same 20 results
  committed as one staged batch in the current layout take about 28 ms, so most of the gap needs no database.
- **Start** is about 2x faster for SQLite in the prototype. Once the loader is lazy it would be 50x faster, but the service restores
  everything into memory today, so that part is potential, not current.
- Request access by ID is irrelevant today (the service holds requests in memory); it matters for the archive and `serve --check-history`.

## Fault behaviour (deterministic tests)

All in `experiments/sqlite-state/tests`. The crash points are injected between durable steps; the process crash tests `SIGKILL` a child.

| Case | JSON (current) | SQLite |
|---|---|---|
| Successful save | same logical state as SQLite (`test_successful_saves_give_the_same_logical_state`) | same |
| Error or crash at every step of a worker+request pair | before or after, never half; error after the rename is not reported | before or after |
| Crash at every step of a bundle confirmation | 4 distinct states after a crash for a bundle of 2 results (none, one, both delivered, confirmed with the bundle file still there); one more per result; retrying the ack converges | only before or after (1 commit) |
| Repeated or late ack of a confirmed bundle | no-op, other owner's or unknown ack refused, nothing changes | same |
| Receiver exits, never acks | bundle and undelivered flags survive a restart | same |
| Two waits confirm the same ack | serialised by `Service.mu` (not tested at file level) | two connections: one `True`, one `False` |
| Old client without an ack | no confirmation, results stay for the next bundle | same |
| `SIGKILL` mid-save | stage dir discarded at start; nothing visible | transaction discarded, lock gone |
| `SIGKILL` just after commit | pair present after recovery | pair present |
| Live process holds the write lock | not applicable (service.lock) | second writer fails fast: `database is locked` |
| Older build on migrated state | sees an empty history; what it writes makes the directory mixed and the new build refuses it (`LegacyMixed`) | |

The delivery rule of `CODING_STANDARDS.md` (never zero, never twice, the confirmation comes from the receiver) is kept by both,
because the receiver's ack is the only thing that sets `delivered`. SQLite shrinks the window in which a crash leaves a
half-confirmed bundle from several files to none, and the JSON prototype converges when the receiver retries the same ack ID. Production behavior must remain covered by its existing delivery tests.

### Transactions end at the process and git border

`test_boundaries.py` uses a throwaway git repository. For both formats: a crash after the receipt and before `git worktree add` leaves a record
without a checkout; the reverse order leaves a checkout without a record; **rolling back a transaction does not remove a checkout
that was created before it failed**. SQLite therefore does not remove the need for the current ordering (receipt first) and the
recovery's reconciliation with git; it only makes the record side atomic, which the staged rename already is.

## Legacy import, backup, schema, damage, permissions, WAL

Legacy fixture (`legacy.py`): separate and combined records, a committed `.history-pending` batch (wins), an abandoned stage (ignored),
a cut-off request file, a missing request, unknown fields, an unconfirmed bundle, a confirmed bundle file (dropped), a bundle with a wrong name and
a broken bundle, plus `confirmed.json`.

- **Import** is complete and comparable: the logical dump of the legacy directory and of the database are byte-identical
  (workers, requests, bundles, confirmed IDs, problem names). Unreadable files go to a `quarantine` table with their raw bytes. The import
  is one transaction (a crash at any step leaves an empty database and untouched legacy files), never changes the legacy directory
  (digest compared) and refuses a second run. A directory holding JSON records next to a database is refused.
- **Backup/restore**: the SQLite backup API gives a consistent copy while the writer runs. **Copying only `state.db` silently loses the
  commits still in the WAL** (tested); every script that today copies files (`history-v1-backup`, the rollback steps in
  [coordinating-agent.md](coordinating-agent.md#worker-records-and-rollback)) would have to change. A destroyed header makes the whole
  database unreadable until a backup is restored. The JSON backup stays a directory copy.
- **Schema compatibility**: `user_version` newer than the build refuses to open and leaves the file unchanged; unknown record fields
  survive in the `body` column, so field additions need no migration; a dropped table is found by `verify`.
- **Damaged records**: a broken row sets only that record aside (like a broken file). A flipped byte inside a text value is **not detected**
  (no page checksums; same as JSON). A damaged page structure or header is detected by `integrity_check` or on open but costs
  everything, where JSON costs one record.
- **Permissions**: the prototype creates `state.db` with 0600 itself; `-wal` and `-shm` inherit it (tested under umask 022; with the library's own
  creation it would be 0644). A database with other access is refused, like `readPrivateFile`. A read-only database fails the write and keeps
  its data; a read-only directory fails a JSON save before anything is published.
- **WAL/durability**: `journal_mode=WAL` persists in the file, but `synchronous` and `fullfsync` do not: a second connection (a debugging
  tool, another code path) writes with the library defaults (`fullfsync=0` verified). A long-lived reader blocks checkpoints, so the WAL
  kept growing (400 kB+ in the test) until the reader ended. Acknowledged commits survive without a clean close. **Not testable here:** power
  loss (the harness cannot cut power), so `synchronous=NORMAL` was only left out, not measured; WAL needs a local file system (shared memory file),
  not a network share.

## Effort and Go integration

The estimates are based on the Go source. A migration would affect about 1,400 lines across history, archive, recovery and delivery stores and about 62 file-layout-dependent tests. The estimated implementation and verification effort is two to three weeks, including legacy import, backup, `serve --check-history` and rollback.

A production Go integration needs driver, dependency, binary-size, macOS code signing and cross-platform build measurements. Private/shared service isolation and connection-specific durability must be preserved. WAL checkpoints, backup/repair procedures and power-loss behavior need verification before migration.

## Alternative that keeps the format

The measured gap is bundle confirmation (78 ms vs 5 ms). `confirm_bundle_batched` in the prototype commits the delivered flags of all results through the
existing staged-rename mechanism with one full sync (28 ms) and passes the same crash tests (both flags land together or not at all; the retried ack
converges). That is a few dozen lines in `confirmBundleLocked` and `commitHistory`, no format change. Also cheap: stop rewriting the whole `confirmed.json`
on each confirmation (at 5,000 IDs it was not visible next to the sync cost, but it grows with the retention).

## Decision needed before any production change

Maintainer decides: (1) keep JSON and take the batched confirmation as a separate small ticket, or (2) open a migration ticket and first build a Go prototype
with the chosen driver on the maintainer's host, repeating `bench.py`'s workload as a Go benchmark. This report supports (1).
