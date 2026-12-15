#!/usr/bin/env python3
"""Full release acceptance (PRD 12): run every check in docs/release/acceptance-evidence.json
once and decide each of the 52 criteria from the results.

A criterion passes only when it has at least one check, every one of its checks exited 0,
and it lists no gap. A criterion with operator evidence (a manual check no runner can make,
recorded in the repository) passes only while that evidence still holds at HEAD: its record
and artifact exist, the artifact has the recorded SHA-256, the recorded revision is an
ancestor of HEAD, and nothing under its watched paths has changed since that revision, or, when
the entry names a reproduction check (reproduced_by), that check passed in this run: it shows the
tested revision makes the same artifact the manual check ran on, so the manual verdict still holds
for it. A go test check passes only when each test its -run pattern names
printed "--- PASS" and none was skipped, so a pattern that matches nothing never passes.
The full run passes only when all 52 criteria pass and every release gate's check passed.
The exit code is 0 only then; anything not executed or not proven is pending, never pass.

Usage:
  python3 scripts/release/full_acceptance.py [--out DIR] [--ids AC-003,AC-004 ...] [--check ID ...] [--list]

--ids (scripts/ci/full-acceptance.sh passes TOGAVSU_ACCEPTANCE_IDS here) runs the checks of
exactly the listed criteria and decides only those; release gates belong to the full run and
are not decided. It exits 0 only when every listed criterion passes, and 2 on an empty list
or an id that is not in docs/build/acceptance.json.
"""
import argparse
import datetime
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import subprocess
import sys
import time
from uuid import uuid4

from acceptance_requirements import PERF_WORKLOAD, rollback_cases_mapped
from word_review_evidence import word_evidence_is_bound, word_review_passed

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
EVIDENCE = os.path.join(ROOT, "docs", "release", "acceptance-evidence.json")
CRITERIA = os.path.join(ROOT, "docs", "build", "acceptance.json")

NEEDS = {
    "db": lambda: bool(os.environ.get("TOGAVSU_TEST_DATABASE_URL")),
    "db_b": lambda: bool(os.environ.get("TOGAVSU_TEST_DATABASE_URL_B")),
    "pg_tools": lambda: bool(os.environ.get("TOGAVSU_PG_DUMP")) and bool(os.environ.get("TOGAVSU_PSQL")),
    "docker": lambda: subprocess.run(["docker", "info"], capture_output=True).returncode == 0,
    "wordcraft": lambda: bool(os.environ.get("TOGAVSU_WORDCRAFT_CLI")),
}


def load():
    with open(EVIDENCE) as f:
        ev = json.load(f)
    with open(CRITERIA) as f:
        ids = [c["id"] for c in json.load(f)]
    problems = []
    if sorted(ev["criteria"]) != sorted(ids):
        problems.append("evidence map does not list exactly the criteria in docs/build/acceptance.json")
    for cid, c in ev["criteria"].items():
        if not c.get("checks"):
            problems.append(cid + " has no check")
        for ch in c.get("checks", []):
            if ch not in ev["checks"]:
                problems.append(cid + " names unknown check " + ch)
        if "operator_evidence" in c:
            oe = c["operator_evidence"]
            problems += [cid + " operator_evidence: " + p for p in operator_shape(oe)]
            rb = oe.get("reproduced_by") if isinstance(oe, dict) else None
            if rb is not None and rb not in c.get("checks", []):
                problems.append(cid + " operator_evidence: reproduced_by must be one of its own checks")
    for gid, g in ev["release_gates"].items():
        if not g.get("checks"):
            problems.append("gate " + gid + " has no check")
        for ch in g.get("checks", []):
            if ch not in ev["checks"]:
                problems.append("gate " + gid + " names unknown check " + ch)
    return ev, ids, problems


OPERATOR_KEYS = ("record", "artifact", "sha256", "tested_revision", "watch")
OPERATOR_OPTIONAL = ("reproduced_by",)
EVIDENCE_DIR = "docs/release/evidence/"


def operator_shape(oe):
    """Problems with an operator_evidence entry's shape; it must name everything the runner checks."""
    if not isinstance(oe, dict):
        return ["must be an object"]
    out = ["missing " + k for k in OPERATOR_KEYS if k not in oe]
    out += ["unknown key " + k for k in oe if k not in OPERATOR_KEYS + OPERATOR_OPTIONAL]
    if "reproduced_by" in oe and (not isinstance(oe["reproduced_by"], str) or not oe["reproduced_by"]):
        out.append("reproduced_by must name a check")
    if not re.fullmatch(r"[0-9a-f]{64}", str(oe.get("sha256", ""))):
        out.append("sha256 must be 64 lowercase hex digits")
    if not re.fullmatch(r"[0-9a-f]{40}", str(oe.get("tested_revision", ""))):
        out.append("tested_revision must be a full 40-character commit SHA")
    for k in ("record", "artifact"):
        v = oe.get(k)
        if not isinstance(v, str) or not v.startswith(EVIDENCE_DIR) or ".." in v.split("/"):
            out.append(k + " must be a file under " + EVIDENCE_DIR)
    w = oe.get("watch")
    if not isinstance(w, list) or not w or not all(isinstance(x, str) and x for x in w):
        out.append("watch must list the paths whose change makes the evidence stale")
    return out


def operator_reasons(oe, results=None, notes=None, criterion=None):
    """Why operator evidence does not hold at HEAD; empty when it does. Anything unproven is a reason.

    A change under the watched paths makes the evidence stale unless the entry's reproduction
    check (reproduced_by) passed in this run, showing HEAD still makes the artifact that was checked."""
    why = []
    for k in ("record", "artifact"):
        # Only what HEAD records counts: an untracked or ignored local file proves nothing.
        if subprocess.run(["git", "cat-file", "-e", "HEAD:" + oe[k]], cwd=ROOT, capture_output=True).returncode != 0:
            why.append("operator evidence " + k + " " + oe[k] + " is not tracked at HEAD")
    art = subprocess.run(["git", "show", "HEAD:" + oe["artifact"]], cwd=ROOT, capture_output=True)
    if art.returncode == 0:
        got = hashlib.sha256(art.stdout).hexdigest()
        if got != oe["sha256"]:
            why.append("operator evidence artifact " + oe["artifact"] + " has sha256 " + got + ", not the recorded one")
        if criterion == "AC-041":
            record = subprocess.run(["git", "show", "HEAD:" + oe["record"]], cwd=ROOT, capture_output=True)
            if record.returncode or not word_review_passed(record.stdout, oe, len(art.stdout)):
                why.append("operator evidence does not record a passing Word run for the committed DOCX")
    rev = oe["tested_revision"]
    anc = subprocess.run(["git", "merge-base", "--is-ancestor", rev, "HEAD"], cwd=ROOT, capture_output=True)
    if anc.returncode != 0:
        why.append("operator evidence revision " + rev + " is not an ancestor of HEAD (or is not fetched)")
        return why
    changed = subprocess.run(["git", "diff", "--name-only", rev, "HEAD", "--"] + oe["watch"], cwd=ROOT,
                             capture_output=True, text=True)
    if changed.returncode != 0:
        why.append("could not compare the watched paths with " + rev)
    elif changed.stdout.strip():
        files = changed.stdout.split()
        rb = oe.get("reproduced_by")
        r = (results or {}).get(rb) if rb else None
        if r is not None and r.get("status") == "pass":
            if notes is not None:
                notes.append(", ".join(files[:5]) + (" and more" if len(files) > 5 else "") + " changed since "
                             + rev[:12] + "; the manual verdict holds because " + rb + " reproduced the artifact")
            return why
        if rb:
            why.append("reproduction check " + rb + " did not pass (" + (r["status"] if r else "not run") + ")")
        why.append("operator evidence is stale: " + ", ".join(files[:5]) + (" and more" if len(files) > 5 else "")
                   + " changed since " + rev[:12] + "; repeat the manual check and update the record")
    return why


def go_expectations(command):
    """The test names each go test -run pattern requires, and whether it is a prefix pattern."""
    out = []
    for m in re.finditer(r"go test[^&;|]*?-run\s+'([^']+)'", command):
        pat = m.group(1)
        lit = re.fullmatch(r"\^\(?([A-Za-z0-9_|]+)\)?\$", pat)
        if lit:
            out.append((lit.group(1).split("|"), False))
        else:
            out.append(([pat], True))
    return out


def verbose(command):
    return re.sub(r"\bgo test (?!-v\b)", "go test -v ", command)


def run_check(cid, spec, logdir, release_tag=None):
    missing = [n for n in spec.get("needs", []) if not NEEDS[n]()]
    if missing:
        return {"id": cid, "command": spec["command"], "status": "not_run", "exit_code": None,
                "reason": "prerequisites missing: " + ", ".join(missing)}
    command = verbose(spec["command"])
    log = os.path.join(logdir, cid + ".log")
    start = time.time()
    compose = Path(ROOT, "compose.yaml")
    compose_inputs = set(re.findall(r"\$\{?([A-Za-z_][A-Za-z0-9_]*)", compose.read_text())) if compose.is_file() else set()
    env = {key: value for key, value in os.environ.items() if key not in compose_inputs and not key.startswith("COMPOSE_")}
    env.update(TOGAVSU_RELEASE_ACCEPTANCE="1", GOFLAGS="", GOENV="off", GOWORK="off", GOTOOLCHAIN="local")
    env.pop("TOGAVSU_CI_BASE", None)
    project_suffix = uuid4().hex
    # The backup test refuses to run unless its project starts with "bk-".
    ci_prefix = "bk" if cid == "backup-e2e" else "togavsu"
    env["TOGAVSU_CI_PROJECT"] = f"{ci_prefix}-acceptance-{project_suffix}"
    env["TOGAVSU_UPD_PROJECT"] = f"togavsu-update-{project_suffix}"
    env["TOGAVSU_MODSTACK_PROJECT"] = f"togavsu-module-{project_suffix}"
    if cid == "perf-p95":
        env = {key: value for key, value in env.items() if not key.startswith("TOGAVSU_PERF_")}
        env.update(TOGAVSU_PERF_N=str(PERF_WORKLOAD["samples_per_endpoint"]),
                   TOGAVSU_PERF_CONCURRENCY=str(PERF_WORKLOAD["concurrency"]))
    env.pop("TOGAVSU_RELEASE_VERIFICATION_RESULT", None)
    evidence_path = None
    if release_tag is not None:
        env["TOGAVSU_RELEASE_TAG"] = release_tag
        evidence_path = Path(logdir, cid + ".verified-release.json").resolve()
        evidence_path.unlink(missing_ok=True)
        env["TOGAVSU_RELEASE_VERIFICATION_RESULT"] = str(evidence_path)
    with open(log, "w") as f:
        proc = subprocess.run(command, shell=True, cwd=ROOT, stdout=f, stderr=subprocess.STDOUT, env=env)
    took = round(time.time() - start, 1)
    with open(log, errors="replace") as f:
        text = f.read()
    result = {"id": cid, "command": spec["command"], "exit_code": proc.returncode, "seconds": took,
              "log": os.path.relpath(log, ROOT) if log.startswith(ROOT) else log}
    problems = []
    if evidence_path is not None and proc.returncode == 0:
        try:
            result["verified_release"] = json.loads(evidence_path.read_text())
        except (OSError, ValueError):
            problems.append("signed-release verification did not record the published artifacts")
    if "go test" in command:
        if re.search(r"^\s*--- SKIP", text, re.M):
            problems.append("a test was skipped")
        for names, prefix in go_expectations(spec["command"]):
            if prefix:
                if not re.search(r"^\s*--- PASS: " + names[0].lstrip("^"), text, re.M):
                    problems.append("no test matching " + names[0] + " passed")
                continue
            for n in names:
                if not re.search(r"^\s*--- PASS: " + re.escape(n) + r" ", text, re.M):
                    problems.append(n + " did not pass")
    if re.search(r"^PENDING\b", text, re.M):
        problems.append("the check reported PENDING")
    if cid == "perf-p95" and proc.returncode == 0:
        sizes = set(re.findall(r"^[ \t]*AC-017 n=(\d+) concurrency=(\d+)[ \t]*$", text, re.M))
        measured = set(re.findall(r"^[ \t]*AC-017 measured min_samples=(\d+)[ \t]*$", text, re.M))
        expected = str(PERF_WORKLOAD["samples_per_endpoint"]), str(PERF_WORKLOAD["concurrency"])
        if sizes == {expected} and measured == {expected[0]}:
            result["perf_workload"] = PERF_WORKLOAD
        else:
            problems.append("AC-017 did not record the required sample size and concurrency")
    if cid == "tagged-product-ci" and proc.returncode == 0:
        try:
            result["product_ci_run"] = json.loads(text)
        except ValueError:
            problems.append("Product CI did not record the tagged workflow run")
    result["status"] = "pass" if proc.returncode == 0 and not problems else "fail"
    if problems:
        result["problems"] = problems
    tail = text.strip().splitlines()[-8:]
    result["tail"] = tail
    return result


def reusable_pass(check, cid, command):
    return (isinstance(check, dict) and check.get("id") == cid and check.get("command") == command
            and check.get("status") == "pass" and type(check.get("exit_code")) is int and check["exit_code"] == 0
            and check.get("problems", []) == [] and not check.get("reason"))


def revision():
    head = subprocess.check_output(["git", "rev-parse", "--verify", "HEAD"], cwd=ROOT, text=True).strip()
    status = subprocess.check_output(
        ["git", "status", "--porcelain", "--untracked-files=no"], cwd=ROOT, text=True,
    ).strip()
    return head, bool(status)


def tagged_editor_tools(head):
    receipt_name = os.environ.get("TOGAVSU_TAGGED_IMAGE_RECEIPT")
    if not receipt_name:
        return None
    try:
        receipt = Path(receipt_name).resolve()
        tag, revision, image_id = receipt.read_text().splitlines()
        tools = receipt.parent / "tools"
        wordcraft = tools / "wordcraft-cli"
        editor = tools / "editor"
        if (revision != head or tag != os.environ.get("TOGAVSU_RELEASE_TAG")
                or not re.fullmatch(r"sha256:[0-9a-f]{64}", image_id)
                or Path(os.environ.get("TOGAVSU_WORDCRAFT_CLI", "")).resolve() != wordcraft
                or Path(os.environ.get("TOGAVSU_EDITOR_DIST", "")).resolve() != editor):
            return None
        with wordcraft.open("rb") as cli, (editor / "index.html").open("rb") as index:
            return {"release_tag": tag, "tested_revision": revision, "image_id": image_id,
                    "wordcraft_sha256": hashlib.file_digest(cli, "sha256").hexdigest(),
                    "editor_index_sha256": hashlib.file_digest(index, "sha256").hexdigest()}
    except (OSError, ValueError):
        return None


def full_run_host():
    host = {"system": sys.platform, "kernel": platform.release(), "architecture": platform.machine()}
    if (host["system"] == "linux" and host["architecture"] == "x86_64"
            and "microsoft" in host["kernel"].lower() and "wsl2" in host["kernel"].lower()):
        from record_desktop_install import local_docker

        docker = os.environ.get("DOCKER", "docker")
        try:
            if local_docker():
                host["local_docker_engine"] = subprocess.check_output(
                    [docker, "info", "--format", "{{.OperatingSystem}}"], text=True,
                ).strip()
        except (OSError, subprocess.CalledProcessError):
            pass
    return host


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", default=os.path.join(os.environ.get("TMPDIR", "/tmp"), "togavsu-acceptance"))
    ap.add_argument("--ids", help="comma-separated criteria to run instead of all 52 and the release gates")
    ap.add_argument("--check", action="append", default=[])
    ap.add_argument("--list", action="store_true")
    ap.add_argument("--reuse", help="decide from the check results in this results.json instead of running them again; "
                    "it must have been recorded at this same revision with a clean working tree")
    args = ap.parse_args()
    ev, ids, problems = load()
    if args.list:
        for cid, spec in ev["checks"].items():
            print(cid + ": " + spec["command"])
        return 0
    if problems:
        print("\n".join(problems), file=sys.stderr)
        return 2
    want_ids, want_gates = ids, list(ev["release_gates"])
    if args.ids is not None:
        want_ids = []
        for i in args.ids.split(","):
            i = i.strip()
            if i and i not in want_ids:
                want_ids.append(i)
        unknown = [i for i in want_ids if i not in ids]
        if not want_ids or unknown:
            print("--ids must list criteria from docs/build/acceptance.json; unknown: " + ", ".join(unknown or ["(empty list)"]),
                  file=sys.stderr)
            return 2
        want_gates = []
    checks = []
    for cid in want_ids:
        checks += [c for c in ev["criteria"][cid]["checks"] if c not in checks]
    for g in want_gates:
        checks += [c for c in ev["release_gates"][g]["checks"] if c not in checks]
    if args.check:
        checks = [c for c in checks if c in args.check]
    os.makedirs(args.out, exist_ok=True)
    try:
        head, dirty = revision()
    except (OSError, subprocess.CalledProcessError):
        print("Could not establish the tested revision and working-tree status", file=sys.stderr)
        return 2
    release_tag = None
    signature_checks = ev["release_gates"]["signed-release"]["checks"] if "signed-release" in want_gates else []
    if signature_checks:
        release_tag = os.environ.get("TOGAVSU_RELEASE_TAG") or subprocess.run(
            ["git", "describe", "--tags", "--exact-match", head], cwd=ROOT, capture_output=True, text=True
        ).stdout.strip()
    desktop_checks = ev["release_gates"].get("docker-desktop", {}).get("checks", [])
    fresh_checks = set(signature_checks) | set(desktop_checks) | {"perf-p95", "tagged-product-ci"}
    results = {}
    if args.reuse:
        try:
            with open(args.reuse) as f:
                prior = json.load(f)
        except (OSError, ValueError):
            print("--reuse results could not be read", file=sys.stderr)
            return 2
        if (not isinstance(prior, dict) or prior.get("tested_revision") != head
                or prior.get("working_tree_dirty") is not False or dirty):
            print("--reuse results were not recorded at this clean revision", file=sys.stderr)
            return 2
        previous_checks = prior.get("checks")
        if not isinstance(previous_checks, dict):
            print("--reuse results are missing check records", file=sys.stderr)
            return 2
        # Signatures and assets can change at a tag. Desktop evidence depends on this host.
        results = {cid: previous_checks[cid] for cid in checks
                   if cid not in fresh_checks and reusable_pass(previous_checks.get(cid), cid, ev["checks"][cid]["command"])}
    reused_checks = sorted(results)
    editor_tools = tagged_editor_tools(head)
    for cid in [c for c in checks if c not in results]:
        print("== " + cid + ": " + ev["checks"][cid]["command"], flush=True)
        results[cid] = run_check(cid, ev["checks"][cid], args.out, release_tag if cid in signature_checks else None)
        r = results[cid]
        if cid in signature_checks:
            r["release_tag"] = release_tag or None
        print("   " + r["status"] + " exit=" + str(r["exit_code"]) + " " + "; ".join(r.get("problems", [])) + r.get("reason", ""), flush=True)
    passed, pending, decided = [], [], {}
    for cid in want_ids:
        c = ev["criteria"][cid]
        why = []
        for ch in c["checks"]:
            r = results.get(ch)
            if r is None:
                why.append(ch + " not run")
            elif r["status"] != "pass":
                why.append(ch + " " + r["status"])
        why += ["gap: " + g for g in c.get("gaps", [])]
        if cid == "AC-016" and not c.get("gaps") and not rollback_cases_mapped(c):
            why.append("AC-016 requires tagged checks for rollback cases F2, F3 and F4")
        notes = []
        if cid == "AC-041" and not word_evidence_is_bound(c.get("operator_evidence"), c["checks"]):
            why.append("Word evidence requires a recorded review for the DOCX used by its reproduction check")
        if "operator_evidence" in c:
            why += operator_reasons(c["operator_evidence"], results, notes, cid)
        decided[cid] = {"status": "pass" if not why else "pending", "checks": c["checks"], "reasons": why}
        if "operator_evidence" in c and not why:
            decided[cid]["operator_evidence"] = c["operator_evidence"]
        if notes:
            decided[cid]["notes"] = notes
        (passed if not why else pending).append(cid)
    gates = {}
    for g in want_gates:
        rs = [results.get(c) for c in ev["release_gates"][g]["checks"]]
        gates[g] = "pass" if all(r and r["status"] == "pass" for r in rs) else "pending"
    ok = not pending and all(v == "pass" for v in gates.values()) and not dirty
    summary = {
        "tested_revision": head, "working_tree_dirty": dirty,
        "finished_at": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "mode": "subset" if args.ids is not None else "full", "acceptance_ids": want_ids,
        "status": "pass" if ok else "pending",
        "passed_acceptance_ids": passed, "pending_acceptance_ids": pending,
        "release_gates": gates, "criteria": decided, "checks": results,
        "tagged_editor_tools": editor_tools, "reused_checks": reused_checks,
    }
    if args.ids is None:
        summary["full_run_host"] = full_run_host()
    if signature_checks:
        summary["release_tag"] = release_tag or None
    with open(os.path.join(args.out, "results.json"), "w") as f:
        json.dump(summary, f, indent=2)
        f.write("\n")
    print("passed %d, pending %d; gates %s; status %s" % (len(passed), len(pending), json.dumps(gates), summary["status"]))
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
