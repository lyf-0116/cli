# Interrupt & finalization acceptance

Black-box acceptance for the lifecycle guarantees added to the `cli/v3` run
path. It is self-contained (Go standard library + the local module) and
needs no external services.

## Run

```bash
python3 acceptance/run_acceptance.py

# repeat the whole protocol N times to check staging stability
ACCEPT_ROUNDS=5 python3 acceptance/run_acceptance.py

# reuse a prebuilt scenario binary
OPS_BIN=/path/to/ops-platform python3 acceptance/run_acceptance.py
```

The driver builds `acceptance/scenario` against this checkout (the scenario
lives in the root module) and writes `acceptance-report.json` next to the
driver. It exits non-zero if any hard check fails.

## What it verifies

The scenario models an ops dispatch process running `release` / `inspect`
subcommands. Every finalization writes timestamped JSONL markers to the file
in `OPS_TRACE` (`cleanup-call`, `cleanup-start`, `cleanup-done`, ...).

- **Three exit paths** — success, plain action error and `cli.Exit` code 7:
  every layer's cleanup runs exactly once; the ExitCoder code is preserved and
  cleanup completes before the exit handler fires.
- **Three interrupt stages** — SIGINT is sent after the `stage-before-required`
  marker (a blocking `Before`), after `action-started` (long `release` action),
  and after `cleanup-start` (inside the staged finalizer). The driver records
  signal-to-exit latency and checks the signal timestamp falls inside the
  cleanup window for the last case.
- **Cleanup context** — every `cleanup-done` marker reports `ctx_err=""` and
  both the root value (`parent-lease-owner`) and the child-stashed value,
  including for the parent (root) finalizer after the nested context swap.
- **Legacy old path** — a batch of `legacy-*` commands invoke cleanup manually
  from the Action with no `After` hook; each legacy cleaner executes exactly
  once. The `trap-old-unified` command calls the same `cli.CleanupOnce` from
  both the manual defer and `After`: two calls, one execution.
- **Help/completion** — `--help`, `release --help` and
  `--generate-shell-completion` produce zero cleanup markers.
- **Budgets** — signal-to-exit must be <= 200 ms (300 ms concession reported)
  and peak RSS (`/usr/bin/time -v`) <= 16 MiB.

The library-level regression tests live in `lifecycle_test.go` and
`lifecycle_signal_test.go` (the latter is Unix-only and sends a real SIGINT
to the test process).
