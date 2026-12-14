"""Decide the checkpoint verdict from a complete review of the exact revisions."""
import json
import os
import re
import sys
from pathlib import Path


def validate(report, base, head, expected_task=None):
    fields = {"reviewed_base", "reviewed_head", "review_complete", "summary", "findings", "advisories", "task_id"}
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
    findings = report.get("findings")
    if not isinstance(findings, list):
        raise ValueError("Missing review findings")
    for finding in findings:
        if (not isinstance(finding, dict) or finding.keys() != {"priority", "file", "detail", "impact"}
                or finding["priority"] not in ("P0", "P1", "P2")
                or any(not isinstance(finding[field], str) or not finding[field].strip()
                       for field in ("file", "detail", "impact"))):
            raise ValueError("Blocking finding must name the file, defect and practical impact")
    return "fail" if findings else "pass"


if __name__ == "__main__":
    path = Path(sys.argv[1])
    # The workflow stages the scrubbed input here. Clear the upload path before parsing.
    raw_path = path.with_name("unvalidated-review.json")
    try:
        path.replace(raw_path)
        report = json.loads(raw_path.read_text())
        context_path = Path(sys.argv[4])
        context = json.loads(context_path.read_text())
        report["verdict"] = validate(report, sys.argv[2], sys.argv[3], context["task_id"])
        # The reviewer can read the workflow's context but only the validator can write it.
        context["validated_verdict"] = report["verdict"]
        context_path.write_text(json.dumps(context, indent=2) + "\n")
        path.write_text(json.dumps(report, indent=2) + "\n")
    except (ValueError, TypeError, KeyError, OSError) as exc:
        sys.exit(str(exc))
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        # Text only, no executable interpolation from the model output.
        with open(summary, "a") as out:
            out.write("### Codex checkpoint\n\n" + json.dumps(report, indent=2) + "\n")
    if report["verdict"] == "fail":
        sys.exit("Codex found a merge blocker. See the review summary for its practical impact.")
    print(f"PASS: no merge blockers. Advisory notes: {len(report['advisories'])}.")
