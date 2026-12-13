#!/usr/bin/env python3
"""Write a release assignment's report (its report_path) from acceptance runs.

usage: python3 scripts/release/write_report.py PHASE_DIR [--task ID] [--extra notes.json]

The assignment (default release; release-certification for a tagged release) in
docs/build/tasks.json names its acceptance_ids and a phase_acceptance map. PHASE_DIR holds,
for every phase in that map, <phase>.json (the results.json of
`TOGAVSU_ACCEPTANCE_IDS=<its ids> sh scripts/ci/full-acceptance.sh`) and <phase>.exit (that
run's exit code). Every phase must have run exactly its mapped ids in subset mode at one
clean revision, except that for a full_acceptance assignment the phase covering all
assigned ids must be the full run (`sh scripts/ci/full-acceptance.sh`, every criterion and
every release gate). The phase covering all assigned ids decides the partition of the
assigned ids into passed_acceptance_ids and pending_acceptance_ids; the report's status is
pass only when every phase run exited 0 with status pass and nothing is pending.
--extra adds supplemental fields (notes, CI links), never computed evidence.
"""
import json
import os
import re
import subprocess
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
DESKTOP_PLATFORMS = ("windows", "macos")


def assignment(task_id="release"):
    with open(os.path.join(ROOT, "docs", "build", "tasks.json")) as f:
        tasks = json.load(f)
    tasks = tasks["tasks"] if isinstance(tasks, dict) else tasks
    found = [t for t in tasks if t["id"] == task_id]
    if not found:
        raise SystemExit("no assignment " + task_id + " in docs/build/tasks.json")
    return found[0]


def configured_gates():
    """Release gates that docs/release/acceptance-evidence.json requires of a full run."""
    with open(os.path.join(ROOT, "docs", "release", "acceptance-evidence.json")) as f:
        return list(json.load(f)["release_gates"])


def release_tag_from_run(run):
    if "release_tag" in run:
        return run["release_tag"]

    # The published alpha records its verified tag in the signature check output.
    signature = run["checks"].get("release-signature", {})
    tail = signature.get("tail", [])
    if signature.get("status") != "pass" or type(signature.get("exit_code")) is not int or signature["exit_code"] != 0 or not tail:
        return None
    verified = re.fullmatch(
        r"release (v[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.]+)?): all 18 images and 15 packages verify "
        r"on the core and module releases; the supervisor ships the release key; the install zip is complete",
        tail[-1],
    )
    if not verified:
        return None
    tag = verified[1]
    revision = subprocess.run(
        ["git", "rev-parse", "--verify", f"refs/tags/{tag}^{{commit}}"],
        cwd=ROOT, capture_output=True, text=True,
    )
    return tag if revision.returncode == 0 and revision.stdout.strip() == run["tested_revision"] else None


def desktop_platform_results(phase_dir, tag, revision):
    results = {}
    for platform in DESKTOP_PLATFORMS:
        filename = f"desktop-install-{platform}.json"
        path = os.path.join(phase_dir, filename)
        if not os.path.isfile(path):
            results[platform] = {"status": "pending", "reason": f"missing {filename}"}
            continue
        with open(path, encoding="utf-8") as f:
            run = json.load(f)
        if (not tag or run.get("release_tag") != tag or run.get("tested_revision") != revision
                or run.get("desktop_platform") != platform or run.get("working_tree_dirty") is not False):
            results[platform] = {"status": "pending", "reason": "evidence does not match platform, tag and clean revision"}
            continue
        check = run.get("checks", {}).get("desktop-install", {})
        if (run.get("mode") != "subset" or run.get("acceptance_ids") != ["AC-001"]
                or run.get("passed_acceptance_ids") != ["AC-001"] or run.get("pending_acceptance_ids") != []
                or run.get("status") != "pass" or type(run.get("run_exit_code")) is not int or run["run_exit_code"] != 0
                or check.get("status") != "pass" or type(check.get("exit_code")) is not int or check["exit_code"] != 0):
            results[platform] = {"status": "pending", "reason": "clean Docker Desktop install did not pass"}
            continue
        results[platform] = {"status": "pass", "evidence": filename}
    return results


def build(task, phase_dir):
    assigned = task["acceptance_ids"]
    full = bool(task.get("full_acceptance"))
    cases, runs = [], {}
    for phase, mapped in task.get("phase_acceptance", {}).items():
        with open(os.path.join(phase_dir, phase + ".json")) as f:
            res = json.load(f)
        with open(os.path.join(phase_dir, phase + ".exit")) as f:
            code = int(f.read().strip())
        whole_run = full and sorted(mapped) == sorted(assigned)
        if whole_run:
            if res.get("mode") != "full" or sorted(res.get("acceptance_ids", [])) != sorted(mapped):
                raise SystemExit(phase + " must be the full run of every criterion and release gate")
            command = "sh scripts/ci/full-acceptance.sh"
        else:
            if res.get("mode") != "subset" or res.get("acceptance_ids") != mapped:
                raise SystemExit(phase + " did not run exactly its mapped criteria in subset mode")
            command = "TOGAVSU_ACCEPTANCE_IDS=" + ",".join(mapped) + " sh scripts/ci/full-acceptance.sh"
        if res["working_tree_dirty"]:
            raise SystemExit(phase + " ran on a dirty working tree")
        runs[phase] = res
        cases.append({
            "id": phase, "acceptance_ids": mapped,
            "status": "pass" if code == 0 and res["status"] == "pass" else "fail",
            "command": command,
            "exit_code": code, "revision": res["tested_revision"],
            "passed_acceptance_ids": res["passed_acceptance_ids"],
            "pending_acceptance_ids": res["pending_acceptance_ids"],
        })
    if not cases:
        raise SystemExit(task["id"] + " has no acceptance report phases")
    revisions = {r["tested_revision"] for r in runs.values()}
    if len(revisions) != 1:
        raise SystemExit("phase runs were made at different revisions: " + ", ".join(sorted(revisions)))
    whole = [p for p, m in task["phase_acceptance"].items() if sorted(m) == sorted(assigned)]
    if len(whole) != 1:
        raise SystemExit("exactly one phase must cover every assigned criterion")
    main_case = next(c for c in cases if c["id"] == whole[0])
    main_run = runs[whole[0]]
    passed, pending = main_run["passed_acceptance_ids"], main_run["pending_acceptance_ids"]
    if sorted(passed + pending) != sorted(assigned) or set(passed) & set(pending):
        raise SystemExit("results do not partition the assigned criteria")
    tests = []
    for cid, r in main_run["checks"].items():
        t = {"id": cid, "command": r["command"], "exit_code": r["exit_code"], "status": r["status"]}
        for k in ("seconds", "problems", "reason"):
            if k in r:
                t[k] = r[k]
        tests.append(t)
    ok = all(c["status"] == "pass" for c in cases)
    report = {
        "task_id": task["id"],
        "status": "pass" if ok and not pending else "pending",
        "tested_revision": revisions.pop(),
        "exit_code": main_case["exit_code"],
        "command": main_case["command"],
        "tests": tests,
        "phase_cases": cases,
        "passed_acceptance_ids": passed,
        "pending_acceptance_ids": pending,
        "pending_reasons": {i: main_run["criteria"][i]["reasons"] for i in pending},
    }
    if full:
        gates = main_run.get("release_gates", {})
        report["release_tag"] = release_tag_from_run(main_run)
        report["release_gates"] = gates
        missing = sorted(set(configured_gates()) - set(gates))
        if missing:
            report["missing_release_gates"] = missing
        if task["id"] == "release-certification":
            report["desktop_platform_evidence"] = desktop_platform_results(
                phase_dir, report["release_tag"], report["tested_revision"],
            )
            if any(item["status"] != "pass" for item in report["desktop_platform_evidence"].values()):
                report["release_gates"] = {**gates, "docker-desktop": "pending"}
        if not report["release_tag"] or missing or any(v != "pass" for v in report["release_gates"].values()):
            report["status"] = "pending"
    return report


def add_extra(report, extra):
    if not isinstance(extra, dict):
        raise SystemExit("supplemental report fields must be a JSON object")
    reserved = set(report) | {"release_tag", "release_gates", "missing_release_gates", "desktop_platform_evidence"}
    collisions = sorted(reserved & set(extra))
    if collisions:
        raise SystemExit("supplemental fields cannot replace computed evidence: " + ", ".join(collisions))
    return dict(report, **extra)


def main(argv):
    if len(argv) < 2:
        raise SystemExit(__doc__)
    task = assignment(argv[argv.index("--task") + 1] if "--task" in argv else "release")
    report = build(task, argv[1])
    if "--extra" in argv:
        with open(argv[argv.index("--extra") + 1]) as f:
            report = add_extra(report, json.load(f))
    out = os.path.join(ROOT, task.get("report_path", "docs/build/reports/" + task["id"] + ".json"))
    with open(out, "w") as f:
        json.dump(report, f, indent=2)
        f.write("\n")
    print("wrote %s: status %s, %d passed, %d pending" % (
        os.path.relpath(out, ROOT), report["status"], len(report["passed_acceptance_ids"]),
        len(report["pending_acceptance_ids"])))


if __name__ == "__main__":
    main(sys.argv)
