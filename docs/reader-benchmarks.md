# Resident readers

Run the offline comparison with cached Go dependencies. Allow at least 20 minutes for the four idle windows. Use the same hardware, tasks, fake models and background load on both revisions.

```sh
GOPROXY=off go test -count=1 -run '^$' -bench '^BenchmarkResidentReaders$' -benchtime=1x -timeout=40m ./integration
```

Prefix the command with `BO_READER_SMOKE=1` for a functional check. Only `idle=5m0s` measures five minutes of uninterrupted readiness. Each group of 1, 2, 4 or 8 readers uses its own temporary service and checkout. Readers alternate between the Codex App Server and Copilot CLI test adapters, starting with Codex. Each learns a different marker, recalls it five times under parallel load, then waits without keepalive requests.

Read the process counts, cumulative CPU time and RSS for the service, fake runtimes and other descendants (including guards) at the sampled peak of total RSS during load, at readiness, halfway through idle, after idle and after close. Idle CPU percentages use the change in CPU time over the idle interval. Summed RSS is approximate and can count shared pages more than once. Sampling can miss short-lived processes and peaks.

The first-return p95 covers one request per reader after idle. The follow-up p95 covers all 30 sequential requests including those first returns, from submit through receipt of the reply. Each reply must carry the original marker on the expected worker. The run also checks ownership, checkout contents and process continuity, then closes the readers and checks for surviving processes.

`BenchmarkIdleReaders` and `BenchmarkReaderFollowUp` separately compare a live service with a restarted one. A restart can lose native context. None of these synthetic measurements establishes native memory savings or safe suspension.
