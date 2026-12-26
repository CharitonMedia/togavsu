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
Release certification runs each phase through scripts/ci/run-tagged-acceptance.sh.
--extra adds supplemental fields (notes, CI links), never computed evidence.
"""
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

from acceptance_requirements import PERF_WORKLOAD, rollback_cases_mapped
from integrated_release import integrated_release
from product_ci_evidence import verified_product_ci
from word_review_evidence import word_evidence_is_bound, word_review_passed

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
DESKTOP_PLATFORMS = ("windows", "macos")
INSTALL_IMAGES = {"togavsu-core", "togavsu-supervisor", "togavsu-postgres", "togavsu-caddy", "togavsu-laya"}
GUIDE_TESTS = {"TestEveryScreenAndAdminTabHasAGuideTopic", "TestHelpIconTopicForEachScreenPath", "TestUIHelp"}


def assignment(task_id="release"):
    with open(os.path.join(ROOT, "docs", "build", "tasks.json")) as f:
        tasks = json.load(f)
    tasks = tasks["tasks"] if isinstance(tasks, dict) else tasks
    found = [t for t in tasks if t["id"] == task_id]
    if not found:
        raise SystemExit("no assignment " + task_id + " in docs/build/tasks.json")
    return found[0]


def configured_acceptance():
    with open(os.path.join(ROOT, "docs", "release", "acceptance-evidence.json")) as f:
        return json.load(f)


def configured_gates():
    """Release gates that docs/release/acceptance-evidence.json requires of a full run."""
    return list(configured_acceptance()["release_gates"])


def certification_tag_matches(tag, revision):
    if not isinstance(tag, str) or not tag:
        return False
    tagged = subprocess.run(
        ["git", "rev-parse", "--verify", "--end-of-options", f"refs/tags/{tag}^{{commit}}"],
        cwd=ROOT, capture_output=True, text=True,
    )
    if tagged.returncode or tagged.stdout.strip() != revision:
        return False
    if subprocess.run(
        ["git", "cat-file", "-e", f"{revision}:scripts/ci/run-tagged-acceptance.sh"],
        cwd=ROOT, capture_output=True,
    ).returncode != 0:
        return False
    public = subprocess.run(
        ["sh", os.path.join(ROOT, "scripts", "release", "published-tag-revision.sh"), tag],
        cwd=ROOT, capture_output=True, text=True,
    )
    return public.returncode == 0 and public.stdout.strip() == revision and integrated_release(revision, ROOT)


def published_for_tag(release, tag):
    return (isinstance(release, dict) and release.get("tagName") == tag and release.get("isDraft") is False
            and isinstance(release.get("publishedAt"), str) and bool(release["publishedAt"]))


def image_digests_match_shape(digests):
    return (isinstance(digests, dict) and set(digests) == INSTALL_IMAGES
            and all(re.fullmatch(r"sha256:[0-9a-f]{64}", str(value)) for value in digests.values()))


def desktop_platform_results(phase_dir, tag, revision):
    results = {}
    for platform in DESKTOP_PLATFORMS:
        filename = f"desktop-install-{platform}.json"
        path = os.path.join(phase_dir, filename)
        if not os.path.isfile(path):
            results[platform] = {"status": "pending", "reason": f"missing {filename}"}
            continue
        try:
            with open(path, encoding="utf-8") as f:
                run = json.load(f)
        except (OSError, ValueError):
            run = None
        if not isinstance(run, dict):
            results[platform] = {"status": "pending", "reason": f"invalid {filename}"}
            continue
        if (not tag or run.get("release_tag") != tag or run.get("tested_revision") != revision
                or run.get("desktop_platform") != platform or run.get("working_tree_dirty") is not False):
            results[platform] = {"status": "pending", "reason": "evidence does not match platform, tag and clean revision"}
            continue
        digests = run.get("verified_image_digests", {})
        archive = run.get("install_zip_sha256", "")
        if (run.get("status") != "pass" or run.get("install_zip") != f"togavsu-install-{tag}.zip"
                or not re.fullmatch(r"[0-9a-f]{64}", str(archive)) or not image_digests_match_shape(digests)):
            results[platform] = {"status": "pending", "reason": "published ZIP and signed digest first run did not pass"}
            continue
        if run.get("core_non_demo") is not True:
            results[platform] = {"status": "pending", "reason": "published non-demo core was not verified"}
            continue
        release = run.get("published_release")
        if not published_for_tag(release, tag):
            results[platform] = {"status": "pending", "reason": "published GitHub release was not verified"}
            continue
        revisions = run.get("verified_image_revisions")
        if run.get("published_digest_revision") != revision or revisions != dict.fromkeys(INSTALL_IMAGES, revision):
            results[platform] = {"status": "pending", "reason": "published digests or signed image revisions do not match"}
            continue
        results[platform] = {"status": "pass", "evidence": filename, "install_zip_sha256": archive,
                             "verified_image_digests": digests, "verified_image_revisions": revisions,
                             "published_release": release}
    windows, macos = (results[platform] for platform in DESKTOP_PLATFORMS)
    if all(item["status"] == "pass" for item in results.values()) and any(
        windows[key] != macos[key] for key in ("install_zip_sha256", "verified_image_digests", "published_release")
    ):
        for item in results.values():
            item.update(status="pending", reason="Windows and macOS tested different published artifacts")
    return results


def check_passed(check):
    return (check.get("status") == "pass" and type(check.get("exit_code")) is int and check["exit_code"] == 0
            and check.get("problems", []) == [] and not check.get("reason"))


def tagged_acceptance(revision):
    source = subprocess.check_output(
        ["git", "show", f"{revision}:docs/release/acceptance-evidence.json"], cwd=ROOT, text=True,
    )
    return json.loads(source)


def configured_check_passed(run, approved, cid):
    check = run["checks"].get(cid)
    return (isinstance(check, dict) and check.get("id") == cid and check_passed(check)
            and check.get("command") == approved["checks"][cid]["command"])


def tagged_operator_artifacts_match(operator, revision, criterion):
    files = {}
    for name in ("record", "artifact"):
        path = operator[name]
        if not path.startswith("docs/release/evidence/") or ".." in Path(path).parts:
            return False
        result = subprocess.run(["git", "show", f"{revision}:{path}"], cwd=ROOT, capture_output=True)
        if result.returncode or not result.stdout:
            return False
        files[name] = result.stdout
    if hashlib.sha256(files["artifact"]).hexdigest() != operator["sha256"]:
        return False
    if criterion != "AC-041":
        return True
    return word_review_passed(files["record"], operator, len(files["artifact"]))


def certification_criterion_passed(run, approved, criterion):
    spec = approved["criteria"][criterion]
    decision = run["criteria"].get(criterion, {})
    checks = spec["checks"]
    operator = spec.get("operator_evidence")
    if criterion == "AC-041" and not word_evidence_is_bound(operator, checks):
        return False
    if operator and operator.get("reproduced_by") and operator["reproduced_by"] not in checks:
        checks = checks + [operator["reproduced_by"]]
    return (decision.get("status") == "pass" and decision.get("checks") == spec["checks"]
            and decision.get("reasons") == [] and decision.get("operator_evidence") == operator
            and (operator is None or tagged_operator_artifacts_match(operator, run["tested_revision"], criterion))
            and not spec.get("gaps") and bool(checks)
            and all(configured_check_passed(run, approved, cid) for cid in checks))


def signed_release_artifacts(run):
    proof = run["checks"].get("release-signature", {}).get("verified_release")
    tag = run.get("release_tag")
    if (isinstance(proof, dict) and proof.get("release_tag") == tag
            and proof.get("tested_revision") == run["tested_revision"]
            and all(re.fullmatch(r"[0-9a-f]{64}", str(proof.get(field)))
                    for field in ("install_zip_sha256", "setup_skill_sha256", "module_index_sha256"))
            and image_digests_match_shape(proof.get("verified_image_digests"))
            and published_for_tag(proof.get("published_release"), tag)):
        return proof
    return None


def live_published_release_matches(artifacts):
    if artifacts is None:
        return False
    try:
        with tempfile.TemporaryDirectory(prefix="togavsu-release-report-") as directory:
            checkout = Path(directory, "checkout")
            current = Path(directory, "verified-release.json")
            subprocess.run(
                ["git", "clone", "--quiet", "--shared", "--no-checkout", "--", ROOT, str(checkout)], check=True,
            )
            subprocess.run(
                ["git", "checkout", "--quiet", "--detach", artifacts["tested_revision"]], cwd=checkout, check=True,
            )
            env = dict(os.environ, TOGAVSU_RELEASE_ACCEPTANCE="1", TOGAVSU_RELEASE_TAG=artifacts["release_tag"],
                       TOGAVSU_RELEASE_VERIFICATION_RESULT=str(current))
            env.pop("WORKDIR", None)
            subprocess.run(
                ["bash", str(checkout / "scripts/release/verify-release.sh")], cwd=checkout, env=env, check=True,
            )
            return json.loads(current.read_text()) == artifacts
    except (OSError, ValueError, subprocess.CalledProcessError):
        return False


def certification_gates(run, approved, artifacts):
    gates = dict(run.get("release_gates", {}))
    unverified = []
    for name, spec in approved["release_gates"].items():
        if gates.get(name) != "pass":
            continue
        checks = spec["checks"]
        verified = bool(checks) and all(configured_check_passed(run, approved, cid) for cid in checks)
        if verified and name == "signed-release":
            verified = artifacts is not None and all(
                run["checks"][cid].get("release_tag") == run["release_tag"] for cid in checks
            )
        if verified and name == "product-suites":
            recorded = run["checks"].get("tagged-product-ci", {}).get("product_ci_run")
            verified = isinstance(recorded, dict) and recorded == verified_product_ci(
                run["release_tag"], run["tested_revision"],
            )
        if not verified:
            gates[name] = "pending"
            unverified.append(name)
    return gates, sorted(unverified)


def tagged_build_passed(run, tag, revision):
    proof = run.get("tagged_editor_tools")
    return (run.get("reused_checks") == [] and isinstance(proof, dict) and proof.get("release_tag") == tag
            and proof.get("tested_revision") == revision
            and bool(re.fullmatch(r"sha256:[0-9a-f]{64}", str(proof.get("image_id"))))
            and all(re.fullmatch(r"[0-9a-f]{64}", str(proof.get(name)))
                    for name in ("wordcraft_sha256", "editor_index_sha256")))


def windows_desktop_full_run(run):
    host = run.get("full_run_host")
    if not isinstance(host, dict):
        return False
    kernel = str(host.get("kernel", "")).lower()
    return (run.get("reused_checks") == [] and host.get("system") == "linux"
            and host.get("architecture") == "x86_64" and "microsoft" in kernel and "wsl2" in kernel
            and "Docker Desktop" in str(host.get("local_docker_engine", "")))


def verified_review_artifact(directory, entry, heading, debt_count, revision=None):
    if not isinstance(entry, dict) or entry.get("review") != "pass":
        return None
    name, expected = entry.get("report"), entry.get("sha256")
    if not isinstance(name, str) or not name.strip() or not isinstance(expected, str):
        return None
    relative = Path(name)
    if relative.is_absolute():
        return None
    try:
        path = (directory / relative).resolve()
        if not path.is_relative_to(directory) or not path.is_file() or path.stat().st_size == 0:
            return None
        data = path.read_bytes()
        if hashlib.sha256(data).hexdigest() != expected:
            return None
        lines = data.decode("utf-8").strip().splitlines()
        header = [heading, f"Debt ledger entries: {debt_count}", "Review: pass"]
        if revision is not None:
            header.append(f"Tested revision: {revision}")
        if lines[:len(header)] != header:
            return None
        body = "\n".join(lines[len(header):]).strip()
        return hashlib.sha256(body.encode()).hexdigest() if body else None
    except (OSError, RuntimeError, UnicodeError):
        return None


def validated_simplification_audit(phase_dir, tag, revision, check):
    path = os.path.join(phase_dir, "simplification-audit.json")
    if not tag or not check_passed(check) or not os.path.isfile(path):
        return None
    counts = [re.fullmatch(r"ponytail markers: \d+; ledger entries: (\d+)", line) for line in check.get("tail", [])]
    count = next((int(match[1]) for match in counts if match), None)
    try:
        with open(path, encoding="utf-8") as f:
            audit = json.load(f)
    except (OSError, ValueError):
        return None
    if not isinstance(audit, dict):
        return None
    if (audit.get("release_tag") != tag or audit.get("tested_revision") != revision
            or count is None or type(audit.get("debt_count")) is not int or audit["debt_count"] != count):
        return None
    directory = Path(phase_dir).resolve()
    whole_review = verified_review_artifact(
        directory, audit.get("whole_repository_review"), "# Whole-repository simplification audit", count, revision,
    )
    phases = audit.get("phases")
    if not whole_review or not isinstance(phases, list) or len(phases) != 7:
        return None
    artifacts = {whole_review}
    for item in phases:
        if (not isinstance(item, dict) or type(item.get("phase")) is not int
                or type(item.get("debt_count")) is not int or item["debt_count"] < 0):
            return None
        artifact = verified_review_artifact(
            directory, item, f"# Phase {item['phase']} simplification review", item["debt_count"],
        )
        if not artifact or artifact in artifacts:
            return None
        artifacts.add(artifact)
    if {item["phase"] for item in phases} != set(range(1, 8)):
        return None
    review_keys = ("report", "sha256", "review")
    return {
        "release_tag": tag,
        "tested_revision": revision,
        "debt_count": count,
        "whole_repository_review": {key: audit["whole_repository_review"][key] for key in review_keys},
        "phases": [
            {key: item[key] for key in (*review_keys, "phase", "debt_count")}
            for item in sorted(phases, key=lambda item: item["phase"])
        ],
    }


def updater_evidence_passed(run, approved):
    if approved is None:
        return False
    updater = approved["criteria"]["AC-016"]
    checks = updater["checks"]
    if updater.get("gaps") or not rollback_cases_mapped(updater):
        return False
    tagged = run["criteria"].get("AC-016", {})
    return (set(checks) <= set(tagged.get("checks", []))
            and all(configured_check_passed(run, approved, check_id) for check_id in checks))


def require_certification_evidence(report, run, phase_dir):
    checks = run["checks"]
    guide = checks.get("go-ui", {})
    guide_passed = check_passed(guide) and GUIDE_TESTS <= set(re.findall(r"\bTest[A-Za-z0-9_]+\b", guide["command"]))
    audit = validated_simplification_audit(
        phase_dir, report["release_tag"], report["tested_revision"], checks.get("debt-audit", {}),
    )
    report["simplification_audit"] = audit
    required = (
        ("AC-032", guide_passed, "tagged guide coverage, help links and tutorial tests did not pass"),
        ("AC-034", audit is not None, "missing tagged whole-repository audit, phase reports or verified debt count"),
    )
    for criterion, proved, reason in required:
        if not proved:
            mark_criterion_pending(report, criterion, reason)


def mark_criterion_pending(report, criterion, reason):
    if criterion in report["passed_acceptance_ids"]:
        report["passed_acceptance_ids"].remove(criterion)
        report["pending_acceptance_ids"].append(criterion)
        report["pending_reasons"][criterion] = [reason]
        report["status"] = "pending"


def validate_certification_run(run, phase, mapped):
    if not isinstance(run, dict):
        raise ValueError(f"{phase} must contain an acceptance result object")
    if run.get("working_tree_dirty") is not False:
        raise ValueError(f"{phase} did not record a clean working tree")
    if not re.fullmatch(r"[0-9a-f]{40}", str(run.get("tested_revision"))):
        raise ValueError(f"{phase} did not record a tested revision")
    if run.get("status") not in ("pass", "pending"):
        raise ValueError(f"{phase} did not record its acceptance status")
    for field in ("criteria", "checks", "release_gates"):
        if not isinstance(run.get(field), dict):
            raise ValueError(f"{phase} has an invalid {field} result")
    for field in ("passed_acceptance_ids", "pending_acceptance_ids"):
        ids = run.get(field)
        if not isinstance(ids, list) or any(not isinstance(cid, str) or cid not in mapped for cid in ids):
            raise ValueError(f"{phase} has an invalid {field} result")
    partition = run["passed_acceptance_ids"] + run["pending_acceptance_ids"]
    if sorted(partition) != sorted(mapped):
        raise ValueError(f"{phase} does not partition its mapped criteria")
    for cid, decision in run["criteria"].items():
        if not isinstance(decision, dict) or not isinstance(decision.get("reasons"), list):
            raise ValueError(f"{phase} has an invalid result for {cid}")
    for cid, check in run["checks"].items():
        if (not isinstance(check, dict) or not isinstance(check.get("command"), str)
                or check.get("status") not in ("pass", "fail", "not_run")
                or (type(check.get("exit_code")) is not int
                    and (check.get("status") != "not_run" or check.get("exit_code") is not None))):
            raise ValueError(f"{phase} has an invalid result for {cid}")


def mark_phase_pending(case, criterion):
    if criterion in case["passed_acceptance_ids"]:
        case["passed_acceptance_ids"].remove(criterion)
        case["pending_acceptance_ids"].append(criterion)
    case["status"] = "fail"


def build(task, phase_dir):
    assigned = task["acceptance_ids"]
    full = bool(task.get("full_acceptance"))
    certification = task["id"] == "release-certification"
    runner = "sh scripts/ci/run-tagged-acceptance.sh" if certification else "sh scripts/ci/full-acceptance.sh"
    cases, runs = [], {}
    for phase, mapped in task.get("phase_acceptance", {}).items():
        with open(os.path.join(phase_dir, phase + ".json")) as f:
            res = json.load(f)
        if certification:
            validate_certification_run(res, phase, mapped)
        with open(os.path.join(phase_dir, phase + ".exit")) as f:
            code = int(f.read().strip())
        whole_run = full and sorted(mapped) == sorted(assigned)
        if whole_run:
            if res.get("mode") != "full" or sorted(res.get("acceptance_ids", [])) != sorted(mapped):
                raise SystemExit(phase + " must be the full run of every criterion and release gate")
            command = runner
        else:
            if res.get("mode") != "subset" or res.get("acceptance_ids") != mapped:
                raise SystemExit(phase + " did not run exactly its mapped criteria in subset mode")
            command = "TOGAVSU_ACCEPTANCE_IDS=" + ",".join(mapped) + " " + runner
        if res["working_tree_dirty"]:
            raise SystemExit(phase + " ran on a dirty working tree")
        runs[phase] = res
        cases.append({
            "id": phase, "acceptance_ids": mapped,
            "status": "pass" if code == 0 and res["status"] == "pass" and not res["pending_acceptance_ids"] else "fail",
            "command": command,
            "exit_code": code, "revision": res["tested_revision"],
            "passed_acceptance_ids": list(res["passed_acceptance_ids"]),
            "pending_acceptance_ids": list(res["pending_acceptance_ids"]),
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
    passed = list(main_run["passed_acceptance_ids"])
    pending = list(main_run["pending_acceptance_ids"])
    if sorted(passed + pending) != sorted(assigned) or set(passed) & set(pending):
        raise SystemExit("results do not partition the assigned criteria")
    tests = []
    for cid, r in main_run["checks"].items():
        t = {"id": cid, "command": r["command"], "exit_code": r["exit_code"], "status": r["status"]}
        for k in ("seconds", "problems", "reason", "perf_workload", "product_ci_run"):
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
        report["release_tag"] = main_run.get("release_tag")
        gate_names = configured_gates()

        if certification:
            tag, revision = report["release_tag"], report["tested_revision"]
            report["certification_tag_matches"] = certification_tag_matches(
                tag, revision,
            )
            approved = tagged_acceptance(revision) if report["certification_tag_matches"] else None
            artifacts = signed_release_artifacts(main_run) if approved is not None else None
            require_certification_evidence(report, main_run, phase_dir)
            report["live_published_release_matches"] = live_published_release_matches(artifacts)
            if approved is not None:
                gate_names = approved["release_gates"]
                live_artifacts = artifacts if report["live_published_release_matches"] else None
                gates, unverified = certification_gates(main_run, approved, live_artifacts)
                for case in cases:
                    phase = case["id"]
                    run = runs[phase]
                    for criterion in run["acceptance_ids"]:
                        if criterion == "AC-016" and not updater_evidence_passed(run, approved):
                            reason = f"{phase} lacks approved tagged updater evidence for AC-016 rollback cases"
                        elif criterion == "AC-017" and run["checks"].get("perf-p95", {}).get("perf_workload") != PERF_WORKLOAD:
                            reason = f"{phase} lacks the approved AC-017 benchmark workload"
                        elif not certification_criterion_passed(run, approved, criterion):
                            reason = f"{phase} lacks passing tagged check evidence"
                        else:
                            continue
                        mark_phase_pending(case, criterion)
                        mark_criterion_pending(report, criterion, reason)
                if unverified:
                    report["unverified_release_gates"] = unverified
            else:
                report["status"] = "pending"
                gates = dict.fromkeys([*gate_names, *gates], "pending")
                for case in cases:
                    for criterion in case["acceptance_ids"]:
                        mark_phase_pending(case, criterion)
                        mark_criterion_pending(report, criterion, "certification could not verify the release tag")
            for case in cases:
                case["tagged_editor_tools"] = runs[case["id"]].get("tagged_editor_tools")
            report["unverified_tagged_build_phases"] = [
                phase for phase, run in runs.items() if not tagged_build_passed(run, tag, revision)
            ]
            for case in cases:
                if case["id"] in report["unverified_tagged_build_phases"]:
                    case["status"] = "fail"
                    report["status"] = "pending"
                    for criterion in case["acceptance_ids"]:
                        mark_phase_pending(case, criterion)
                        mark_criterion_pending(report, criterion, f"{case['id']} lacks verified tagged build provenance")
            report["signed_release_artifacts"] = artifacts
            platforms = desktop_platform_results(phase_dir, tag, revision)
            for item in platforms.values():
                if item["status"] == "pass" and (not report["live_published_release_matches"] or any(
                    item[key] != artifacts[key] for key in ("install_zip_sha256", "verified_image_digests", "published_release")
                )):
                    item.update(status="pending", reason="installer differs from the artifacts verified by the signed-release gate")
            report["desktop_platform_evidence"] = platforms
            report["windows_desktop_full_run"] = windows_desktop_full_run(main_run)
            if not report["windows_desktop_full_run"] or any(item["status"] != "pass" for item in platforms.values()):
                gates["docker-desktop"] = "pending"
                mark_criterion_pending(report, "AC-001", "missing fresh full-run or published installer evidence on Docker Desktop")
                for case in cases:
                    if "AC-001" in case["acceptance_ids"]:
                        mark_phase_pending(case, "AC-001")
        report["release_gates"] = gates
        missing = sorted(set(gate_names) - set(main_run.get("release_gates", {})))
        if missing:
            report["missing_release_gates"] = missing
        if not report["release_tag"] or missing or any(v != "pass" for v in report["release_gates"].values()):
            report["status"] = "pending"
        if certification:
            for criterion in report["pending_acceptance_ids"]:
                mark_phase_pending(main_case, criterion)
            if (missing or any(result != "pass" for result in gates.values())
                    or not report["certification_tag_matches"]):
                main_case["status"] = "fail"
    return report


def add_extra(report, extra):
    if not isinstance(extra, dict):
        raise SystemExit("supplemental report fields must be a JSON object")
    reserved = set(report) | {"release_tag", "release_gates", "missing_release_gates", "desktop_platform_evidence",
                              "certification_tag_matches", "unverified_release_gates", "windows_desktop_full_run",
                              "unverified_tagged_build_phases", "signed_release_artifacts", "live_published_release_matches",
                              "simplification_audit"}
    collisions = sorted(reserved & set(extra))
    if collisions:
        raise SystemExit("supplemental fields cannot replace computed evidence: " + ", ".join(collisions))
    return dict(report, **extra)


def write_json_report(path, report):
    with tempfile.TemporaryDirectory(dir=os.path.dirname(path)) as directory:
        temporary = Path(directory, "report.json")
        with temporary.open("w", encoding="utf-8") as f:
            json.dump(report, f, indent=2)
            f.write("\n")
        os.replace(temporary, path)


def main(argv):
    if len(argv) < 2:
        raise SystemExit(__doc__)
    task = assignment(argv[argv.index("--task") + 1] if "--task" in argv else "release")
    out = os.path.join(ROOT, task.get("report_path", "docs/build/reports/" + task["id"] + ".json"))
    try:
        report = build(task, argv[1])
        if "--extra" in argv:
            with open(argv[argv.index("--extra") + 1]) as f:
                report = add_extra(report, json.load(f))
    except (OSError, ValueError, TypeError, KeyError, AttributeError, SystemExit, subprocess.SubprocessError) as error:
        if task["id"] != "release-certification":
            raise
        reason = str(error)
        report = {
            "task_id": task["id"], "status": "pending", "tested_revision": None, "release_tag": None,
            "exit_code": 1, "tests": [], "phase_cases": [],
            "passed_acceptance_ids": [], "pending_acceptance_ids": task["acceptance_ids"],
            "evidence_error": reason,
        }
        write_json_report(out, report)
        raise SystemExit("certification evidence is incomplete: " + reason) from error
    write_json_report(out, report)
    print("wrote %s: status %s, %d passed, %d pending" % (
        os.path.relpath(out, ROOT), report["status"], len(report["passed_acceptance_ids"]),
        len(report["pending_acceptance_ids"])))


if __name__ == "__main__":
    main(sys.argv)
