# SQLite prototype for worker, request and delivery state

An isolated experiment for ticket #134. It is **not** part of the Go module, never reads a real state
directory and has no production dependency. The decision basis is [docs/sqlite-state-evaluation.md](../../docs/sqlite-state-evaluation.md).

Why Python: the Go module has no SQLite driver and the sandbox is offline, so a Go prototype could not be built.
Python 3 ships `sqlite3` (here SQLite 3.55). The prototype models the `requestState` seam (`writeRecord`,
`checkpoint`, bundle write/confirm, start recovery) for both formats. `sqlstate/jsonstore.py` follows
`internal/core/history_write.go`, `request_history.go` and `delivery_bundle_store.go`; `sqlstate/sqlitestore.py` is the alternative.

## Run

From this directory:

```sh
python3 -m unittest discover -s tests -t .        # 42 deterministic tests, a few seconds
python3 -I bench.py --workers 100 --requests 100 --reply-bytes 10000 --bundles 100 --confirmed 5000 \
  --out results/large-10k-requests.json            # about 40 s
python3 -I bench.py --workers 20 --requests 50 --reply-bytes 10000 --bundles 100 --confirmed 500 \
  --out results/small-1k-requests.json
```

All data is synthetic (seeded generator in `sqlstate/model.py`) or a fixture built by `sqlstate/legacy.py`.
Everything runs below a temporary directory. The only external program is `git`, in a throwaway repository with
`GIT_CONFIG_GLOBAL` and `GIT_CONFIG_SYSTEM` set to `/dev/null`.

## Layout

- `sqlstate/jsonstore.py`, `sqlitestore.py`: the two stores behind one small interface.
- `sqlstate/fsx.py`: durable writes (F_FULLFSYNC on macOS like Go's `File.Sync`) and crash/fault injection by step index.
- `sqlstate/legacy.py`: legacy fixture and the import (one transaction, never changes the legacy directory).
- `sqlstate/reconcile.py`: records against `git worktree list`.
- `tests/`: transactions and delivery contract, SIGKILL of real processes, git/OS boundary, import, backup/schema/damage/permissions/WAL, fixture equality.
- `bench.py`, `results/*.json`: measurements and their raw output.
