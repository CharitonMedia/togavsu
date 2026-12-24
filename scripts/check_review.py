"""Decide the checkpoint verdict from a complete review of the exact revisions."""
import hashlib
import json
import os
import re
import sys
import subprocess
import urllib.request
from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]
LOCK_PATH = "docs/build/acceptance-locks.json"
OWNER = "pattalkslaw-del"
HELD_PRS = {269, 313, 318, 362, 363, 364, 365, 366, 223, 408, 409, 410, 411, 415}

def digest(value):
    return hashlib.sha256(json.dumps(value, sort_keys=True, separators=(",", ":"),
                                     ensure_ascii=False).encode()).hexdigest()


def check_contract(contract):
    if (not isinstance(contract, dict) or not isinstance(contract.get("scope"), str)
            or not contract["scope"].strip() or not isinstance(contract.get("criteria"), dict)
            or not contract["criteria"] or any(not isinstance(k, str) or not k.strip()
                or not isinstance(v, str) or not v.strip() for k, v in contract["criteria"].items())):
        raise ValueError("The approved acceptance contract must name scope and numbered requirements")
    return contract


def owner_approved_append(context, proposed):
    """The candidate cannot attest to its own approval. Verify the owner's exact digest."""
    expected = "APPROVE ACCEPTANCE LOCKS " + digest(proposed)
    token = os.environ.get("GH_TOKEN")
    if not token:
        return False
    for page in range(1, 101):
        req = urllib.request.Request(
            f"https://api.github.com/repos/CharitonMedia/togavsu/issues/{int(context['pr'])}/comments?per_page=100&page={page}",
            headers={"Authorization": "Bearer " + token, "Accept": "application/vnd.github+json"})
        with urllib.request.urlopen(req, timeout=15) as response:
            comments = json.load(response)
        if any(c["user"]["login"] == OWNER and c["body"].strip() == expected for c in comments):
            return True
        if len(comments) < 100:
            break
    return False


def approved_pasu_sync(context, registry, proposed):
    entry = registry["contracts"].get("pr:384", {})
    return (context.get("repo", "CharitonMedia/togavsu") == "CharitonMedia/togavsu"
            and context.get("pr") == 384 and context.get("task_id") == "control"
            and context.get("base_ref") == "build/pasu"
            and entry.get("repo") == "CharitonMedia/togavsu"
            and entry.get("approved_by") == "Patrick Nolan"
            and bool(entry.get("approval_ref"))
            and "PASU-SYNC-01" in entry.get("criteria", {})
            and proposed == registry)


def locked_contract(context, registry=None, authorize_append=False):
    """Resolve only control-owned, frozen acceptance requirements, never candidate prose."""
    if registry is None:
        registry = json.loads((ROOT / LOCK_PATH).read_text())
    if registry.get("version") != 1:
        raise ValueError("Unknown acceptance-lock registry version")
    task = context["task_id"]
    repo = context.get("repo", "CharitonMedia/togavsu")
    number = context.get("pr")
    registry_only = False
    candidate = ROOT / "candidate"
    if repo == "CharitonMedia/togavsu" and candidate.is_dir() and "base" in context and "head" in context:
        base, head = context["base"], context["head"]
        if not all(re.fullmatch(r"[0-9a-f]{40}", rev) for rev in (base, head)):
            raise ValueError("Invalid contract-approval revisions")
        diff = subprocess.check_output(["git", "-C", str(candidate), "diff", "--name-only",
                                       "--no-renames", base + "..." + head], text=True).splitlines()
        if LOCK_PATH in diff:
            proposed_raw = subprocess.check_output(["git", "-C", str(candidate), "show",
                                                    head + ":" + LOCK_PATH])
            proposed = json.loads(proposed_raw.decode("utf-8"))
            # This one reviewed sync copies the trusted-main registry, never an append,
            # replacement, or candidate-supplied approval.
            sync = (approved_pasu_sync(context, registry, proposed)
                    and proposed_raw == (ROOT / LOCK_PATH).read_bytes())
            if not sync:
                if task != "control" or not append_only(registry, proposed):
                    raise ValueError("An acceptance-lock approval cannot alter an existing contract")
                if authorize_append and not owner_approved_append(context, proposed):
                    raise ValueError("HOLD: owner must approve the exact proposed registry digest")
            registry_only = diff == [LOCK_PATH]
    entry = registry["contracts"].get("pr:" + str(number))
    if entry is not None and entry.get("repo") == repo:
        if entry.get("approved_by") != "Patrick Nolan" or not str(entry.get("approval_ref", "")).strip():
            raise ValueError("HOLD: no recorded owner approval")
        return check_contract(entry)
    if repo == "CharitonMedia/togavsu" and number in HELD_PRS:
        raise ValueError("HOLD: this existing PR requires individual owner approval regardless of task label")
    entry = registry["contracts"].get("task:" + task)
    if entry is not None:
        if entry.get("repo") != repo or entry.get("approved_by") != "Patrick Nolan" or not str(entry.get("approval_ref", "")).strip():
            raise ValueError("HOLD: no recorded owner approval for this repository")
        return check_contract(entry)
    if task in registry["task_digests"]:
        spec = registry["task_contracts"][task]
        if spec["repo"] != repo:
            raise ValueError("Acceptance contract belongs to a different repository")
        return check_contract(dict(source=registry["task_source"], repo=repo, scope=spec["scope"],
                                   criteria={i: registry["criteria_catalog"][i] for i in spec["criteria"]}))
    if task == "control" and registry_only:
        return check_contract(dict(scope="Administrative approval of new acceptance locks only.",
            criteria={"LOCK-01": "Only new explicitly approved numbered contracts are appended.",
                      "LOCK-02": "Existing contract IDs, scope, criteria and snapshot remain unchanged."}))
    raise ValueError("HOLD: no approved acceptance contract; owner approval is required before development or review")


def append_only(current, proposed):
    if not isinstance(proposed, dict) or proposed.keys() != current.keys():
        return False
    if any(proposed[k] != current[k] for k in current if k != "contracts"):
        return False
    old, new = current["contracts"], proposed["contracts"]
    if not isinstance(new, dict) or not all(new.get(k) == v for k, v in old.items()) or len(new) <= len(old):
        return False
    try:
        for k in new.keys() - old.keys():
            if not re.fullmatch(r"(?:pr:[1-9][0-9]*|task:[A-Za-z0-9._-]+)", k):
                return False
            if k.startswith("task:") and k[5:] in current["task_digests"]:
                return False
            check_contract(new[k])
            if (new[k].get("approved_by") != "Patrick Nolan" or
                    not isinstance(new[k].get("approval_ref"), str) or not new[k]["approval_ref"].strip()
                    or not re.fullmatch(r"CharitonMedia/togavsu(?:-[a-z0-9-]+)?", new[k].get("repo", ""))):
                return False
            if k.startswith("task:") and not re.fullmatch(r"[0-9a-f]{64}", new[k].get("assignment_digest", "")):
                return False
    except ValueError:
        return False
    return True


def validate(report, base, head, expected_task=None, contract=None):
    fields = {"reviewed_base", "reviewed_head", "review_complete", "summary", "findings", "advisories", "task_id"}
    if contract is not None:
        fields.add("contract_digest")
    if not isinstance(report, dict) or report.keys() != fields:
        raise ValueError("Review has unexpected or missing fields")
    if not isinstance(report["task_id"], str) or not report["task_id"].strip():
        raise ValueError("Review has no assignment")
    if expected_task is not None and report.get("task_id") != expected_task:
        raise ValueError("Review covers a different assignment")
    if not re.fullmatch(r"[0-9a-f]{40}", base) or not re.fullmatch(r"[0-9a-f]{40}", head):
        raise ValueError("Invalid expected revision")
    if report.get("reviewed_base") != base or report.get("reviewed_head") != head:
        raise ValueError("Review does not cover the current base and head")
    if report.get("review_complete") is not True:
        raise ValueError("Codex did not complete the review")
    if not isinstance(report.get("summary"), str) or not report["summary"].strip():
        raise ValueError("Missing review summary")
    advisories = report.get("advisories")
    if not isinstance(advisories, list) or any(not isinstance(note, str) or not note.strip() for note in advisories):
        raise ValueError("Malformed review advisories")
    if contract is not None and report["contract_digest"] != digest(contract):
        raise ValueError("Review does not cover the exact approved acceptance contract")
    findings = report.get("findings")
    if not isinstance(findings, list):
        raise ValueError("Missing review findings")
    fields = {"priority", "file", "detail", "impact"}
    if contract is not None:
        fields |= {"kind", "criterion", "criterion_text", "base_evidence", "head_evidence"}
    accepted = []
    for finding in findings:
        if (not isinstance(finding, dict) or finding.keys() != fields
                or finding["priority"] not in ("P0", "P1", "P2")
                or any(not isinstance(finding[field], str) for field in fields)
                or any(not finding[field].strip() for field in ("file", "detail", "impact"))):
            raise ValueError("Malformed blocking finding")
        if contract is None:
            accepted.append(finding)  # historical standalone integration evidence
            continue
        kind, criterion = finding["kind"], finding["criterion"]
        base_evidence, head_evidence = finding["base_evidence"], finding["head_evidence"]
        if kind not in ("acceptance", "regression", "scope"):
            raise ValueError("Unknown finding kind")
        if kind == "acceptance":
            authorized = (criterion in contract["criteria"]
                          and finding["criterion_text"] == contract["criteria"][criterion]
                          and bool(head_evidence.strip()))
        elif kind == "regression":
            authorized = (not criterion and not finding["criterion_text"] and bool(base_evidence.strip())
                          and bool(head_evidence.strip()) and base_evidence != head_evidence)
        else:
            authorized = not criterion and not finding["criterion_text"] and bool(head_evidence.strip())
        if not authorized and kind in ("scope", "regression"):
            raise ValueError("HOLD: incomplete scope or regression evidence; owner disposition required")
        if authorized:
            accepted.append(finding)
        else:
            advisories.append("Not an authorized blocker (new requirement or unproven attribution): "
                + json.dumps(finding, ensure_ascii=False, sort_keys=True))
    # Scope rejection precedes correctness: do not send repairs for code that must leave the PR.
    if contract is not None and any(f["kind"] == "scope" for f in accepted):
        for finding in accepted:
            if finding["kind"] != "scope":
                advisories.append("Deferred until scope is corrected: " + json.dumps(finding, ensure_ascii=False, sort_keys=True))
        accepted = [f for f in accepted if f["kind"] == "scope"]
    # An unapproved test demand is retained for operator review, not turned into a repair.
    report["findings"] = accepted
    return "fail" if accepted else "pass"


if __name__ == "__main__":
    if len(sys.argv) == 3 and sys.argv[1] == "--contract":
        try:
            contract = locked_contract(json.loads(Path(sys.argv[2]).read_text()))
            print(json.dumps({"contract": contract, "contract_digest": digest(contract)}, ensure_ascii=False, indent=2))
        except (ValueError, OSError, KeyError, subprocess.CalledProcessError) as exc:
            sys.exit(str(exc))
        sys.exit(0)
    path = Path(sys.argv[1])
    # The workflow stages the scrubbed input here. Clear the upload path before parsing.
    raw_path = path.with_name("unvalidated-review.json")
    try:
        path.replace(raw_path)
        report = json.loads(raw_path.read_text())
        context_path = Path(sys.argv[4])
        context = json.loads(context_path.read_text())
        contract = locked_contract(context, authorize_append=True)
        report["verdict"] = validate(report, sys.argv[2], sys.argv[3], context["task_id"], contract)
        context["contract_digest"] = digest(contract)
        # The reviewer can read the workflow's context but only the validator can write it.
        context["validated_verdict"] = report["verdict"]
        context_path.write_text(json.dumps(context, indent=2) + "\n")
        path.write_text(json.dumps(report, indent=2) + "\n")
    except (ValueError, TypeError, KeyError, OSError, subprocess.CalledProcessError) as exc:
        sys.exit(str(exc))
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        # Text only, no executable interpolation from the model output.
        with open(summary, "a") as out:
            out.write("### Codex checkpoint\n\n" + json.dumps(report, indent=2) + "\n")
    if report["verdict"] == "fail":
        sys.exit("Codex found a merge blocker. See the review summary for its practical impact.")
    print(f"PASS: no merge blockers. Advisory notes: {len(report['advisories'])}.")
