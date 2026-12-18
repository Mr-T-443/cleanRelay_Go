# Direct reads and dashboard refresh

CleanRelay now reads from the selected target for every request. The local LRU,
directory and tree stores, watch roots, SSH result TTLs, background indexing
and dashboard snapshot store have been removed. File size and binary checks
still apply. Old INI keys are ignored. Remove the retired `-cache-mb` flag
from service commands. Reconnect MCP clients to discover the revised read
and search schemas. The application keeps history, authentication, SSH
connections, system identity and live chart samples. These serve separate
functions. The OS and toolchain still manage their own memory and build data.

## December 18, 2026 measurements

Baseline `99b0828` compared with the direct-read backend in this change.
Linux amd64 on archplab, AMD PRO A4-3350B, Go 1.27.5, GOMAXPROCS=4.
These are synthetic localhost HTTP tests, including a small temporary workspace
and JSONL history. No ARM performance or external SSH latency is inferred.

Three runs per build, 620 ms per scenario, one and four workers. Order was
baseline, candidate, candidate, baseline, baseline, candidate at each worker
count. Each program run starts a new server. We measured 432,168 requests
in total across 11 scenarios with no benchmark transport errors. This does
not measure the production failure rate.

| Four workers | Baseline req/s | Direct req/s | Direct range | p95 before / after (µs) |
| --- | ---: | ---: | ---: | ---: |
| Read | 10,256 | 8,626 | 8,372–8,920 | 741 / 947 |
| Four reads | 7,882 | 5,747 | 5,212–5,833 | 1,051 / 1,397 |
| Literal search | 8,868 | 7,441 | 7,382–7,609 | 848 / 1,072 |
| Write acknowledgement | 4,036 | 4,269 | 4,244–4,436 | 2,015 / 1,541 |
| Guidance loop | 5,166 | 5,128 | 5,094–5,203 | 1,679 / 1,722 |
| Full dashboard | 1,072 | 233 | 230–247 | 6,364 / 22,337 |
| Unchanged revision | 14,619 | 15,039 | 14,858–15,338 | 444 / 426 |

Values are medians of per-run rates and percentiles. One-worker reads fell
from 2,974 to 2,633 requests/s and full-state requests from 562 to 56/s.
The state benchmark repeatedly downloads the full payload under saturation.
The UI normally gets incremental events and can check a revision on reconnect.

## What the profiles showed

- Direct file access took 19% of sampled handler CPU in the first pass.
  Reusing metadata from path resolution within the same call removed a
  duplicate stat. Instructions are read with a 64 KiB bound plus one byte
  for truncation detection.
- On a fixed 400-call dataset, JSON encoding consumed 59% of CPU with only
  host probes shared. Coalescing simultaneous requests of the same revision
  until encoding completes reduced median allocations from 1,382 to 738
  per operation. Median wall time was 4.06 vs 4.03 ms, within variation.
  We kept the allocation reduction. No completed response is retained.
- File I/O and full-state encoding remain the main costs of fresh reads.
  The next useful experiment would be incremental delivery of large
  activity lists. Compiler or architecture changes were outside the
  evidence from this workload.

## Repeat the comparison

Build each revision in a separate checkout. Run `make web`, `make test`,
`make audit` and `make release`. Build the harness with
`go build -o cr-bench ./cmd/cr-bench`. Run the two builds in the order
above, using `GOMAXPROCS=4 ./cr-bench -workers 4 -duration 620ms -history=true`
and then repeat with one worker. For independent fixed-size samples run
`GOMAXPROCS=4 go test ./cmd/cr-bench -run '^$' -bench FixedState -benchmem -benchtime=1s -count=3`.
Profile separately with `-cpuprofile`, `-memprofile`, `-blockprofile` and
`-mutexprofile`, then inspect with `go tool pprof -top -cum`. Raw runs,
profiles, build logs and the experiment ledger live under
`perf-results/direct/` on the development host, outside Git.
