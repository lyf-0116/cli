#!/usr/bin/env python3
"""Black-box acceptance driver for the interrupt/finalization lifecycle.

It builds ``acceptance/scenario`` against the local ``github.com/urfave/cli/v3``
checkout and exercises the protocol described by the task:

* success, business-error and ExitCoder failure paths: every cleanup runs
  exactly once with a value-bearing, non-canceled context;
* SIGINT delivered at three staged points (before required checks, inside the
  action, inside cleanup), timed from signal send to process exit and ordered
  against timestamped trace markers;
* a batch of legacy commands that only call cleanup manually, plus a mixed
  command that calls the same idempotent cleanup from both the old path and
  the unified After hook: actual cleanup execution stays at exactly one;
* help and shell-completion paths never trigger cleanup;
* signal-to-exit latency <= 200 ms (300 ms concession reported) and peak
  resident memory <= 16 MiB.

The driver prints a human report and writes ``acceptance-report.json`` next
to this script. Exit code is non-zero when any hard assertion fails.
"""

from __future__ import annotations

import json
import os
import pathlib
import signal
import subprocess
import sys
import tempfile
import time

ROOT = pathlib.Path(__file__).resolve().parent.parent
SCENARIO_DIR = ROOT / "acceptance" / "scenario"
REPORT_PATH = pathlib.Path(__file__).resolve().parent / "acceptance-report.json"

LATENCY_HARD_MS = 200.0
LATENCY_CONCEDE_MS = 300.0
RSS_LIMIT_KB = 16 * 1024  # 16 MiB


class CheckFailure(Exception):
    pass


def build_binary() -> pathlib.Path:
    bin_dir = pathlib.Path(tempfile.mkdtemp(prefix="ops-accept-"))
    binary = bin_dir / "ops-platform"
    env = os.environ.copy()
    env.setdefault("CGO_ENABLED", "0")
    proc = subprocess.run(
        ["go", "build", "-o", str(binary), "./acceptance/scenario"],
        cwd=ROOT,
        env=env,
        capture_output=True,
        text=True,
        timeout=240,
    )
    if proc.returncode != 0:
        sys.stderr.write(proc.stdout)
        sys.stderr.write(proc.stderr)
        raise SystemExit("scenario build failed")
    return binary


def read_events(trace_path: pathlib.Path) -> list[dict]:
    if not trace_path.exists():
        return []
    events = []
    with trace_path.open("r", encoding="utf-8", errors="replace") as fh:
        for line in fh:
            line = line.strip()
            if not line:
                continue
            try:
                events.append(json.loads(line))
            except json.JSONDecodeError:
                # A marker line may be mid-write while polling; ignore it.
                pass
    return events


def wait_for_event(trace_path: pathlib.Path, predicate, timeout: float = 10.0,
                   poll_interval: float = 0.002) -> dict | None:
    deadline = time.monotonic() + timeout
    seen = 0
    while time.monotonic() < deadline:
        events = read_events(trace_path)
        if len(events) != seen:
            for event in events[seen:]:
                if predicate(event):
                    return event
            seen = len(events)
        else:
            seen = len(events)
        time.sleep(poll_interval)
    return None


def counts(events: list[dict], stage: str, key: str = "cleanup") -> dict[str, int]:
    out: dict[str, int] = {}
    for event in events:
        if event.get("stage") == stage:
            cid = event.get(key, "<none>")
            out[cid] = out.get(cid, 0) + 1
    return out


def run_process(binary: pathlib.Path, args: list[str], workdir: pathlib.Path,
                trace_name: str, extra_env: dict | None = None,
                signal_stage: dict | None = None,
                timeout: float = 20.0) -> dict:
    trace_path = workdir / f"{trace_name}.jsonl"
    stderr_path = workdir / f"{trace_name}.stderr"
    stdout_path = workdir / f"{trace_name}.stdout"
    env = os.environ.copy()
    env["OPS_TRACE"] = str(trace_path)
    if extra_env:
        env.update(extra_env)

    stderr_fh = stderr_path.open("wb")
    stdout_fh = stdout_path.open("wb")
    started = time.monotonic()
    proc = subprocess.Popen(
        [str(binary), *args],
        cwd=workdir,
        env=env,
        stdout=stdout_fh,
        stderr=stderr_fh,
    )

    signal_info = None
    try:
        if signal_stage is not None:
            marker = wait_for_event(
                trace_path,
                lambda e: e.get("stage") == signal_stage["marker"],
                timeout=signal_stage.get("marker_timeout", 12.0),
            )
            if marker is None:
                raise CheckFailure(
                    f"{trace_name}: timed out waiting for marker "
                    f"{signal_stage['marker']}; events={[e.get('stage') for e in read_events(trace_path)]}"
                )
            # Give the staged window a chance to open (e.g. cleanup sleep).
            pre_delay = signal_stage.get("pre_signal_delay_ms", 0) / 1000.0
            if pre_delay:
                time.sleep(pre_delay)
            send_wall_ns = time.time_ns()
            send_mono = time.monotonic()
            try:
                os.kill(proc.pid, signal.SIGINT)
            except ProcessLookupError:
                send_wall_ns = None
            try:
                rc = proc.wait(timeout=timeout)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
                raise CheckFailure(f"{trace_name}: process did not exit after SIGINT")
            latency_ms = (time.monotonic() - send_mono) * 1000.0 if send_wall_ns is not None else None
            signal_info = {
                "marker": marker,
                "send_wall_ns": send_wall_ns,
                "latency_ms": latency_ms,
            }
        else:
            try:
                rc = proc.wait(timeout=timeout)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
                raise CheckFailure(f"{trace_name}: process timed out")
    finally:
        stderr_fh.close()
        stdout_fh.close()

    events = read_events(trace_path)
    stderr_text = stderr_path.read_text(encoding="utf-8", errors="replace")
    stdout_text = stdout_path.read_text(encoding="utf-8", errors="replace")
    return {
        "name": trace_name,
        "args": args,
        "rc": rc,
        "elapsed_ms": (time.monotonic() - started) * 1000.0,
        "events": events,
        "stderr": stderr_text,
        "stdout": stdout_text,
        "signal": signal_info,
        "trace_path": str(trace_path),
    }


def check_cleanup_context(result: dict, cleaner_ids: list[str]) -> list[str]:
    """Every cleanup-done marker must carry no canceled ctx and both values."""
    problems = []
    for event in result["events"]:
        if event.get("stage") != "cleanup-done":
            continue
        cid = event.get("cleanup")
        if cid not in cleaner_ids:
            continue
        if event.get("ctx_err"):
            problems.append(f"{result['name']}/{cid}: cleanup ctx canceled: {event['ctx_err']}")
        values = event.get("values") or {}
        if values.get("parent") != "parent-lease-owner":
            problems.append(f"{result['name']}/{cid}: parent value missing/unusable: {values}")
        if not values.get("child"):
            problems.append(f"{result['name']}/{cid}: child value missing: {values}")
    return problems


def measure_rss(binary: pathlib.Path, workdir: pathlib.Path) -> tuple[int, str]:
    trace_path = workdir / "rss.jsonl"
    time_out = workdir / "rss-time.txt"
    env = os.environ.copy()
    env["OPS_TRACE"] = str(trace_path)
    cmd = [
        "/usr/bin/time", "-v", "-o", str(time_out),
        str(binary), "inspect", "--outcome", "success",
    ]
    proc = subprocess.run(cmd, cwd=workdir, env=env, capture_output=True, text=True, timeout=60)
    text = time_out.read_text(encoding="utf-8", errors="replace") if time_out.exists() else proc.stderr
    rss_kb = None
    for line in text.splitlines():
        if "Maximum resident set size" in line:
            digits = "".join(ch for ch in line.split(":")[-1] if ch.isdigit())
            if digits:
                rss_kb = int(digits)
    if proc.returncode != 0:
        raise CheckFailure(f"RSS measurement run failed rc={proc.returncode}: {proc.stderr or text}")
    if rss_kb is None:
        raise CheckFailure("could not parse Maximum resident set size from /usr/bin/time -v")
    return rss_kb, text


class Report:
    def __init__(self) -> None:
        self.rows: list[dict] = []
        self.failures: list[str] = []

    def check(self, name: str, ok: bool, detail: str = "") -> None:
        self.rows.append({"check": name, "ok": bool(ok), "detail": detail})
        if not ok:
            self.failures.append(f"{name}: {detail}")
            print(f"  FAIL  {name} -- {detail}")
        else:
            print(f"  ok    {name} -- {detail}")

    def add_result(self, name: str, result: dict, **extra) -> None:
        row = {"case": name, "rc": result["rc"], "elapsed_ms": round(result["elapsed_ms"], 1)}
        if result.get("signal"):
            row["signal_latency_ms"] = (
                round(result["signal"]["latency_ms"], 1)
                if result["signal"]["latency_ms"] is not None else None
            )
        row.update(extra)
        self.rows.append(row)


def main() -> int:
    rounds = int(os.environ.get("ACCEPT_ROUNDS", "1"))
    print(f"== building scenario against {ROOT} ==")
    binary = pathlib.Path(os.environ["OPS_BIN"]) if os.environ.get("OPS_BIN") else build_binary()
    print(f"binary: {binary}")

    workdir = pathlib.Path(tempfile.mkdtemp(prefix="ops-accept-run-"))
    print(f"workdir: {workdir}")
    report = Report()
    summary: dict = {"rounds": rounds, "cases": [], "metrics": {}}

    for round_idx in range(1, rounds + 1):
        prefix = f"r{round_idx}-" if rounds > 1 else ""
        print(f"\n== round {round_idx}/{rounds} ==")

        # --- Path 1: normal success -------------------------------------
        r = run_process(binary, ["inspect", "--outcome", "success"], workdir, prefix + "success")
        done = counts(r["events"], "cleanup-done")
        problems = check_cleanup_context(r, ["inspect", "root"])
        report.check(f"{prefix}success rc=0", r["rc"] == 0, f"rc={r['rc']}")
        report.check(f"{prefix}success cleanup exactly once each",
                     done.get("inspect") == 1 and done.get("root") == 1,
                     f"done={done}")
        report.check(f"{prefix}success cleanup ctx/values usable", not problems, "; ".join(problems))
        report.add_result("success", r, cleanup_done=done)
        summary["cases"].append({"case": "success", "rc": r["rc"], "done": done})
        if r["rc"] != 0 or done.get("inspect") != 1 or done.get("root") != 1 or problems:
            report.failures.append("success path failed")

        # --- Path 2a: plain business error ------------------------------
        r = run_process(binary, ["inspect", "--outcome", "error"], workdir, prefix + "failure-plain")
        done = counts(r["events"], "cleanup-done")
        problems = check_cleanup_context(r, ["inspect", "root"])
        report.check(f"{prefix}failure-plain rc=1", r["rc"] == 1, f"rc={r['rc']}")
        report.check(f"{prefix}failure-plain cleanup exactly once",
                     done.get("inspect") == 1 and done.get("root") == 1, f"done={done}")
        report.check(f"{prefix}failure-plain cleanup ctx/values usable", not problems, "; ".join(problems))
        report.add_result("failure-plain", r, cleanup_done=done)

        # --- Path 2b: ExitCoder mapping preserved + cleanup first --------
        r = run_process(binary, ["inspect", "--outcome", "exit", "--exit-code", "7"],
                        workdir, prefix + "failure-exit7")
        done = counts(r["events"], "cleanup-done")
        report.check(f"{prefix}failure-exit7 maps to code 7", r["rc"] == 7, f"rc={r['rc']}")
        report.check(f"{prefix}failure-exit7 message printed", "inspect coded failure" in r["stderr"],
                     r["stderr"].strip()[:120])
        report.check(f"{prefix}failure-exit7 cleanup ran before exit",
                     done.get("inspect") == 1 and done.get("root") == 1, f"done={done}")
        report.add_result("failure-exit7", r, cleanup_done=done)

        # --- Interrupt stage A: before required checks ------------------
        r = run_process(
            binary, ["precheck", "--token", "abc123"], workdir, prefix + "interrupt-before-required",
            extra_env={"OPS_CLEANUP_HOLD_MS": "20"},
            signal_stage={"marker": "stage-before-required"},
        )
        done = counts(r["events"], "cleanup-done")
        lat = r["signal"]["latency_ms"] if r.get("signal") else None
        problems = check_cleanup_context(r, ["precheck", "root"])
        noisy = ("Required flag" in r["stderr"] or "Incorrect Usage" in r["stderr"]
                 or "required" in r["stderr"].lower())
        ran_action = any(e.get("stage") == "ACTION_RAN_AFTER_INTERRUPT" for e in r["events"])
        report.check(f"{prefix}interrupt-before-required graceful exit (130)",
                     r["rc"] == 130, f"rc={r['rc']} stderr={r['stderr'].strip()[:160]!r}")
        report.check(f"{prefix}interrupt-before-required no missing-param noise", not noisy,
                     r["stderr"].strip()[:200])
        report.check(f"{prefix}interrupt-before-required action never ran", not ran_action, "")
        report.check(f"{prefix}interrupt-before-required cleanup once each",
                     done.get("precheck") == 1 and done.get("root") == 1, f"done={done}")
        report.check(f"{prefix}interrupt-before-required cleanup ctx/values usable",
                     not problems, "; ".join(problems))
        report.check(f"{prefix}interrupt-before-required latency <= 200ms",
                     lat is not None and lat <= LATENCY_HARD_MS,
                     f"latency={lat:.1f}ms" if lat is not None else "no signal timing")
        if lat is not None and lat > LATENCY_CONCEDE_MS:
            report.failures.append(f"{prefix}interrupt-before-required latency {lat:.1f}ms > concede {LATENCY_CONCEDE_MS}ms")
        report.add_result("interrupt-before-required", r, cleanup_done=done, latency_ms=lat)
        summary["cases"].append({"case": "interrupt-before-required", "rc": r["rc"], "latency_ms": lat, "done": done})

        # --- Interrupt stage B: inside the long action ------------------
        r = run_process(
            binary, ["release", "--channel", "stable"], workdir, prefix + "interrupt-action",
            signal_stage={"marker": "action-started"},
        )
        done = counts(r["events"], "cleanup-done")
        lat = r["signal"]["latency_ms"] if r.get("signal") else None
        problems = check_cleanup_context(r, ["release", "root"])
        stopped = any(e.get("stage") == "release-action-stopped" for e in r["events"])
        report.check(f"{prefix}interrupt-action graceful exit (130)", r["rc"] == 130,
                     f"rc={r['rc']} stderr={r['stderr'].strip()[:160]!r}")
        report.check(f"{prefix}interrupt-action action observed cancellation", stopped, "")
        report.check(f"{prefix}interrupt-action cleanup once each",
                     done.get("release") == 1 and done.get("root") == 1, f"done={done}")
        report.check(f"{prefix}interrupt-action parent/child values + live ctx in cleanup",
                     not problems, "; ".join(problems))
        report.check(f"{prefix}interrupt-action latency <= 200ms",
                     lat is not None and lat <= LATENCY_HARD_MS,
                     f"latency={lat:.1f}ms" if lat is not None else "no signal timing")
        if lat is not None and lat > LATENCY_CONCEDE_MS:
            report.failures.append(f"{prefix}interrupt-action latency {lat:.1f}ms > concede {LATENCY_CONCEDE_MS}ms")
        report.add_result("interrupt-action", r, cleanup_done=done, latency_ms=lat)
        summary["cases"].append({"case": "interrupt-action", "rc": r["rc"], "latency_ms": lat, "done": done})

        # --- Interrupt stage C: inside cleanup ---------------------------
        r = run_process(
            binary, ["cleanupstage"], workdir, prefix + "interrupt-cleanup",
            extra_env={"OPS_CLEANUP_HOLD_MS": "40"},
            signal_stage={"marker": "cleanup-start", "marker_predicate_cleanup": "cleanupstage"},
        )
        # The driver waits on any cleanup-start; for this command only the
        # cleanupstage cleaner emits one before the hold.
        done = counts(r["events"], "cleanup-done")
        lat = r["signal"]["latency_ms"] if r.get("signal") else None
        problems = check_cleanup_context(r, ["cleanupstage", "root"])
        ordering_ok = False
        order_detail = "missing timing markers"
        sig = r.get("signal")
        if sig and sig.get("send_wall_ns"):
            starts = [e["ts_ns"] for e in r["events"]
                      if e.get("stage") == "cleanup-start" and e.get("cleanup") == "cleanupstage"]
            finishes = [e["ts_ns"] for e in r["events"]
                        if e.get("stage") == "cleanup-done" and e.get("cleanup") == "cleanupstage"]
            if starts and finishes:
                ordering_ok = starts[0] <= sig["send_wall_ns"] <= finishes[0] + 5_000_000
                order_detail = (f"start={starts[0]} send={sig['send_wall_ns']} done={finishes[0]} "
                                f"send-before-done={(sig['send_wall_ns'] <= finishes[0])}")
        report.check(f"{prefix}interrupt-cleanup graceful exit (130)", r["rc"] == 130,
                     f"rc={r['rc']} stderr={r['stderr'].strip()[:160]!r}")
        report.check(f"{prefix}interrupt-cleanup finished exactly once",
                     done.get("cleanupstage") == 1 and done.get("root") == 1, f"done={done}")
        report.check(f"{prefix}interrupt-cleanup signal landed inside cleanup window",
                     ordering_ok, order_detail)
        report.check(f"{prefix}interrupt-cleanup cleanup ctx not canceled", not problems, "; ".join(problems))
        report.check(f"{prefix}interrupt-cleanup latency <= 200ms",
                     lat is not None and lat <= LATENCY_HARD_MS,
                     f"latency={lat:.1f}ms" if lat is not None else "no signal timing")
        if lat is not None and lat > LATENCY_CONCEDE_MS:
            report.failures.append(f"{prefix}interrupt-cleanup latency {lat:.1f}ms > concede {LATENCY_CONCEDE_MS}ms")
        report.add_result("interrupt-cleanup", r, cleanup_done=done, latency_ms=lat, ordering=order_detail)
        summary["cases"].append({"case": "interrupt-cleanup", "rc": r["rc"], "latency_ms": lat, "done": done})

        # --- Legacy old-path batch ---------------------------------------
        legacy_cases = [
            ("legacy-release", ["legacy-release"], 0, "legacy-release"),
            ("legacy-release-fail", ["legacy-release", "--fail"], 1, "legacy-release"),
            ("legacy-inspect", ["legacy-inspect"], 0, "legacy-inspect"),
            ("legacy-inspect-fail", ["legacy-inspect", "--fail"], 1, "legacy-inspect"),
            ("legacy-audit-fail", ["legacy-audit"], 1, "legacy-audit"),
        ]
        for case_name, args, expected_rc, cleaner_id in legacy_cases:
            r = run_process(binary, args, workdir, prefix + case_name)
            done = counts(r["events"], "cleanup-done")
            calls = counts(r["events"], "cleanup-call")
            via_manual = sum(1 for e in r["events"]
                             if e.get("stage") == "cleanup-call" and e.get("cleanup") == cleaner_id
                             and e.get("via") == "manual-defer")
            via_after = sum(1 for e in r["events"]
                             if e.get("stage") == "cleanup-call" and e.get("cleanup") == cleaner_id
                             and e.get("via") == "after")
            ok = (r["rc"] == expected_rc and done.get(cleaner_id) == 1
                  and calls.get(cleaner_id, 0) == 1 and via_manual == 1 and via_after == 0
                  and done.get("root") == 1)
            report.check(f"{prefix}legacy {case_name} old-path cleanup exactly once", ok,
                         f"rc={r['rc']} expected={expected_rc} done={done} calls={calls}")
            report.add_result(case_name, r, cleanup_done=done, calls=calls)

        # --- Trap: manual + unified After share one idempotent cleanup ---
        r = run_process(binary, ["trap-old-unified"], workdir, prefix + "trap-mixed")
        done = counts(r["events"], "cleanup-done")
        calls = counts(r["events"], "cleanup-call")
        report.check(f"{prefix}trap mixed path releases once",
                     r["rc"] == 0 and done.get("trap-old-unified") == 1
                     and calls.get("trap-old-unified") == 2 and done.get("root") == 1,
                     f"rc={r['rc']} done={done} calls={calls}")
        report.add_result("trap-mixed", r, cleanup_done=done, calls=calls)

        # --- Help and completion do not trigger cleanup ------------------
        for help_name, help_args in [("help-root", ["--help"]), ("help-release", ["release", "--help"])]:
            r = run_process(binary, help_args, workdir, prefix + help_name)
            cleanup_events = [e for e in r["events"] if e.get("stage", "").startswith("cleanup-")]
            report.check(f"{prefix}{help_name} no cleanup", r["rc"] == 0 and not cleanup_events,
                         f"rc={r['rc']} cleanup_events={len(cleanup_events)}")
            report.add_result(help_name, r)

        r = run_process(binary, ["--generate-shell-completion"], workdir, prefix + "completion")
        cleanup_events = [e for e in r["events"] if e.get("stage", "").startswith("cleanup-")]
        comp_ran = any(e.get("stage") == "completion-ran" for e in r["events"])
        report.check(f"{prefix}completion no cleanup but ran",
                     r["rc"] == 0 and not cleanup_events and comp_ran,
                     f"rc={r['rc']} cleanup={len(cleanup_events)} comp_ran={comp_ran}")
        report.add_result("completion", r)

    # --- Memory budget (single command resident) -------------------------
    print("\n== memory ==")
    rss_kb, _ = measure_rss(binary, workdir)
    rss_mb = rss_kb / 1024.0
    report.check("peak RSS <= 16 MiB", rss_kb <= RSS_LIMIT_KB,
                 f"RSS={rss_mb:.1f} MiB ({rss_kb} kB); baseline reference 14 MiB")
    summary["metrics"]["rss_kb"] = rss_kb
    summary["metrics"]["rss_mb"] = round(rss_mb, 2)

    summary["failures"] = report.failures
    summary["checks"] = report.rows
    REPORT_PATH.write_text(json.dumps(summary, ensure_ascii=False, indent=2), encoding="utf-8")
    print(f"\nreport written: {REPORT_PATH}")

    print("\n== signal latency summary ==")
    for row in report.rows:
        if "signal_latency_ms" in row:
            print(f"  {row['case']:<32} rc={row['rc']:>4} latency={row['signal_latency_ms']} ms")
    print(f"  RSS peak: {rss_mb:.1f} MiB")

    if report.failures:
        print(f"\nACCEPTANCE FAILED: {len(report.failures)} hard check(s)")
        for failure in report.failures:
            print(f"  - {failure}")
        return 1
    print("\nACCEPTANCE PASSED: all lifecycle guarantees verified")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
