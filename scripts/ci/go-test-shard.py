#!/usr/bin/env python3
"""Run one shard of a Go test suite, so CI can spread the suite over parallel jobs.

Every shard lists the same tests and computes the same plan, so the shards together run
every listed test exactly once and none twice. The plan balances by the recorded
durations in scripts/ci/test-durations.json: a package that runs in under SPLIT_SECONDS
stays whole, a larger one is split by top-level test (its subtests stay with their test).
Per suite, the file holds each package's total ("_package"), and for split packages the
seconds of every test that takes a second or more, with "_default" for the rest. A package
the file does not know counts as DEFAULT_PACKAGE_SECONDS and stays whole, so a new package
or test only makes the balance a little worse; it is never skipped. Regenerate the file
from `go test -json` output with --record.

  go-test-shard.py --suite go   --shard 1 --total 6 [go test flags ...] -- PACKAGES...
  go-test-shard.py --suite race --shard 1 --total 6 -race -short -- ./internal/core/ ...

--plan prints the whole plan and checks that it covers every test once, without running.
"""
import argparse
import json
import os
import re
import subprocess
import sys
import tempfile
import threading
import time
from pathlib import Path

MODULE = "github.com/CharitonMedia/togavsu"
SPLIT_SECONDS = 90.0
DEFAULT_TEST_SECONDS = 2.0
DEFAULT_PACKAGE_SECONDS = 10.0
ROOT = Path(__file__).resolve().parents[2]
DURATIONS = ROOT / "scripts" / "ci" / "test-durations.json"


def list_tests(flags, pkgs):
    """Return {import path: [test names]} for pkgs, compiled with flags (so the run reuses the build)."""
    out = subprocess.run(["go", "test", *flags, "-list", "."] + pkgs, cwd=ROOT,
                         capture_output=True, text=True)
    if out.returncode != 0:
        sys.stdout.write(out.stdout)
        sys.stderr.write(out.stderr)
        sys.exit("go test -list failed")
    tests, pending = {}, []
    for line in out.stdout.splitlines():
        if line.startswith("ok ") or line.startswith("ok\t"):
            tests[line.split()[1]] = pending
            pending = []
        elif line.startswith("?"):
            tests[line.split()[1]] = []
            pending = []
        elif re.match(r"^(Test|Example|Fuzz)\w*$", line):
            pending.append(line)
        elif line.strip():
            sys.exit(f"unexpected go test -list output: {line}")
    return tests


def plan(tests, durations, total):
    units = []  # (estimate, package, tests or None for the whole package)
    for pkg, names in sorted(tests.items()):
        if not names:
            continue
        known = durations.get(pkg.removeprefix(MODULE + "/"), {})
        default = float(known.get("_default", DEFAULT_TEST_SECONDS))
        cost = {n: float(known.get(n, default)) for n in names}
        pkg_total = float(known.get("_package", DEFAULT_PACKAGE_SECONDS))
        if pkg_total <= SPLIT_SECONDS:
            units.append((pkg_total, pkg, None))
        else:
            units.extend((cost[n], pkg, n) for n in names)
    units.sort(key=lambda u: (-u[0], u[1], u[2] or ""))
    load = [0.0] * total
    shards = [[] for _ in range(total)]
    for est, pkg, name in units:
        i = min(range(total), key=lambda k: (load[k], k))
        load[i] += est
        shards[i].append((pkg, name))
    # Coverage check: every listed test lands in exactly one shard.
    seen = {}
    for i, units_i in enumerate(shards):
        for pkg, name in units_i:
            for n in ([name] if name else tests[pkg]):
                key = (pkg, n)
                if key in seen:
                    sys.exit(f"plan error: {pkg} {n} is in shards {seen[key]} and {i}")
                seen[key] = i
    missing = [(p, n) for p, ns in tests.items() for n in ns if (p, n) not in seen]
    if missing:
        sys.exit(f"plan error: not planned: {missing[:5]}")
    return shards, load


def commands(units, flags):
    whole, partial = [], {}
    for pkg, name in units:
        if name is None:
            whole.append(pkg)
        else:
            partial.setdefault(pkg, []).append(name)

    def base(limit):
        return ["go", "test", "-count=1", "-timeout", limit, *flags]

    cmds = []
    for limit in sorted({timeout(pkg) for pkg in whole}):
        cmds.append(base(limit) + [pkg for pkg in whole if timeout(pkg) == limit])
    for pkg, names in sorted(partial.items()):
        cmds.append(base(timeout(pkg)) + ["-run", "^(" + "|".join(sorted(names)) + ")$", pkg])
    return cmds


# Supervisor test runs stop after 30 minutes, so a hung test fails
# (docs/decisions/2026-12-12-supervisor-test-time-limit.md)
# instead of holding the runner; every other package keeps no test-time limit.
SUPERVISOR_PACKAGES = ("/internal/supervisor", "/cmd/supervisor")


def timeout(pkg):
    return "30m" if pkg.rstrip("/").endswith(SUPERVISOR_PACKAGES) else "0"



# These are the former strict-run requirements. Go's JSON evidence lets the
# ordinary Postgres shards prove the same tests ran without repeating them.
STRICT_PACKAGES = set("core practice identity audit db ledgerseal modules trust billing calendar doctender".split())
STRICT_TESTS = re.compile(
    r"PG|Postgres|Durable|Core|FirstRun|Contract|Roles|Bearer|Practice|Fresh|Setup|Finance|Trust|Billing"
    r"|DocumentsCalendar|DocumentsStorage|DocumentsLawCraft|DocumentsDocTender|PurgedFile|DTCorpus"
    r"|ExtensionsModule|ExtensionsMarketplace|ExtensionsAI|ExtensionsUI"
)
REQUIRED_POSTGRES = {
    "TestDocumentsCalendarDeadlines", "TestDocumentsStorageVersionsMoves",
    "TestDocumentsLawCraftEditor", "TestDocumentsDocTenderCorpus", "TestDocumentsDocTenderTokensAndMCP",
    "TestExtensionsModuleLifecycle", "TestExtensionsMarketplaceAlerts", "TestExtensionsAIMediation",
    "TestExtensionsUIModules", "TestPostgresScriptConcurrentFromFreshRoles",
    "TestPostgresSealLedgersConcurrentAcrossDatabases", "TestPostgresScriptConcurrentWritersFromHardenedOwner",
    "TestPostgresInstallPrivilegesConcurrentFromAbsentRole", "TestPostgresInstallAILogConcurrentFromAbsentRole",
}


def render_evidence(log):
    passed, skipped = set(), set()
    for line in log.splitlines(keepends=True):
        if not line.startswith("{"):
            print(line, end="")
            continue
        event = json.loads(line)
        print(event.get("Output", ""), end="")
        test = event.get("Test")
        if not test:
            continue
        package = event["Package"]
        if event["Action"] == "pass":
            passed.add((package, test))
        if (event["Action"] == "skip" and package.removeprefix(MODULE + "/internal/") in STRICT_PACKAGES
                and STRICT_TESTS.search(test.split("/", 1)[0])):
            skipped.add((package, test))
    return passed, skipped


def run_all(cmds, required=None):
    results = [None] * len(cmds)

    def run(i, cmd):
        start = time.time()
        with tempfile.TemporaryFile("w+") as log:
            rc = subprocess.run(cmd, cwd=ROOT, stdout=log, stderr=subprocess.STDOUT).returncode
            log.seek(0)
            results[i] = (rc, log.read(), time.time() - start)

    threads = [threading.Thread(target=run, args=(i, c)) for i, c in enumerate(cmds)]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    failed = 0
    passed, skipped = set(), set()
    for cmd, (rc, text, secs) in zip(cmds, results):
        shown = " ".join(cmd if len(" ".join(cmd)) < 400 else cmd[:8] + ["..."] + cmd[-1:])
        print(f"::group::{shown} ({secs:.0f}s, exit {rc})")
        if required is None:
            print(text, end="")
        else:
            run_passed, run_skipped = render_evidence(text)
            passed.update(run_passed)
            skipped.update(run_skipped)
        print("::endgroup::")
        if rc != 0:
            failed += 1
            print(text, end="")  # failures also outside the fold, so the log shows them first
    if required is not None:
        for package, name in sorted(skipped | (required - passed)):
            print(f"Required Postgres test did not pass: {package} {name}", file=sys.stderr)
            failed += 1
    return failed


def record(suite, logs):
    """Write one suite's durations into DURATIONS from `go test -json` output files."""
    seconds = {}
    for log in logs:
        for line in Path(log).read_text().splitlines():
            if not line.startswith("{"):
                continue
            ev = json.loads(line)
            test = ev.get("Test", "")
            if ev.get("Action") in ("pass", "fail") and test and "/" not in test:
                pkg = ev["Package"].removeprefix(MODULE + "/")
                seconds.setdefault(pkg, {})[test] = float(ev.get("Elapsed", 0))
    entries = {}
    for pkg, tests in sorted(seconds.items()):
        total = sum(tests.values())
        entry = {"_package": round(total)}
        if total > SPLIT_SECONDS:
            small = [t for t in tests.values() if t < 1.0]
            entry["_default"] = round(sum(small) / len(small), 2) if small else 0
            entry.update({n: round(t) for n, t in sorted(tests.items()) if t >= 1.0})
        entries[pkg] = entry
    data = json.loads(DURATIONS.read_text()) if DURATIONS.exists() else {}
    data[suite] = entries
    text = json.dumps(data, indent=1, sort_keys=True)
    DURATIONS.write_text(text + "\n")
    print(f"recorded {suite}: {len(entries)} packages, {sum(len(t) for t in seconds.values())} tests")
    return 0


def main():
    argv = sys.argv[1:]
    if argv[:1] == ["--record"]:
        if len(argv) < 3:
            sys.exit("usage: go-test-shard.py --record SUITE GO_TEST_JSON...")
        return record(argv[1], argv[2:])
    if "--" not in argv:
        sys.exit("usage: go-test-shard.py --suite NAME --shard I --total N [flags] -- PACKAGES")
    split = argv.index("--")
    head, pkgs = argv[:split], argv[split + 1:]
    ap = argparse.ArgumentParser(allow_abbrev=False)
    ap.add_argument("--suite", required=True)
    ap.add_argument("--shard", type=int, required=True)
    ap.add_argument("--total", type=int, required=True)
    ap.add_argument("--plan", action="store_true")
    ap.add_argument("--postgres-evidence", action="store_true")
    args, flags = ap.parse_known_args(head)
    if not 1 <= args.shard <= args.total:
        sys.exit("--shard must be between 1 and --total")
    if len(pkgs) == 1 and pkgs[0] == "./...":
        pkgs = subprocess.run(["go", "list", "./..."], cwd=ROOT, capture_output=True,
                              text=True, check=True).stdout.split()
    if args.postgres_evidence:
        # The separate container runs these packages with sshd, a non-root user
        # and the engine. Running them on the host only repeats partial coverage.
        pkgs = [pkg for pkg in pkgs if not pkg.endswith(SUPERVISOR_PACKAGES)]
    recorded = json.loads(DURATIONS.read_text()) if DURATIONS.exists() else {}
    # A suite with no recording of its own (say, a new one) balances by the plain go run's.
    durations = recorded.get(args.suite) or recorded.get("go", {})
    tests = list_tests(flags, pkgs)
    if args.postgres_evidence:
        listed = {name for package, names in tests.items()
                  if package.removeprefix(MODULE + "/internal/") in STRICT_PACKAGES
                  for name in names}
        missing = REQUIRED_POSTGRES - listed
        if missing:
            sys.exit(f"Required Postgres tests are missing from the inventory: {sorted(missing)}")
    shards, load = plan(tests, durations, args.total)
    if args.plan:
        for i, units in enumerate(shards, 1):
            print(f"shard {i}: ~{load[i - 1]:.0f}s")
            for cmd in commands(units, flags):
                print("   ", " ".join(cmd)[:300])
        return 0
    mine = shards[args.shard - 1]
    print(f"{args.suite} shard {args.shard}/{args.total}: {len(mine)} units, ~{load[args.shard - 1]:.0f}s by the recorded durations")
    required = None
    if args.postgres_evidence:
        required = {(pkg, test) for pkg, name in mine for test in ([name] if name else tests[pkg])
                    if test in REQUIRED_POSTGRES}
        flags.append("-json")
    cmds = commands(mine, flags)
    if not cmds:
        print("nothing to run in this shard")
        return 0
    failed = run_all(cmds, required)
    if failed:
        print(f"{args.suite} shard {args.shard}/{args.total}: {failed} go test run(s) failed", file=sys.stderr)
        return 1
    print(f"{args.suite} shard {args.shard}/{args.total} passed")
    return 0


if __name__ == "__main__":
    sys.exit(main())
