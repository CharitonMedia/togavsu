"""Decide the checkpoint verdict from a complete review of the exact revisions."""
import json
import os
import re
import sys
from pathlib import Path


def validate(report, base, head, expected_task=None):
    if not isinstance(report, dict):
        raise ValueError("Review must be a JSON object")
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
        if (not isinstance(finding, dict) or finding.get("priority") not in ("P0", "P1", "P2")
                or any(not isinstance(finding.get(field), str) or not finding[field].strip()
                       for field in ("file", "detail", "impact"))):
            raise ValueError("Blocking finding must name the file, defect and practical impact")
    return "fail" if findings else "pass"


if __name__ == "__main__":
    path = Path(sys.argv[1])
    try:
        report = json.loads(path.read_text())
        expected_task = json.loads(Path(sys.argv[4]).read_text())["task_id"] if len(sys.argv) > 4 else None
        report["verdict"] = validate(report, sys.argv[2], sys.argv[3], expected_task)
    except (ValueError, TypeError, KeyError) as exc:
        sys.exit(str(exc))
    # Keep the established verdict field in the artifact for the merge controller.
    path.write_text(json.dumps(report, indent=2) + "\n")
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        # Text only, no executable interpolation from the model output.
        with open(summary, "a") as out:
            out.write("### Codex checkpoint\n\n" + json.dumps(report, indent=2) + "\n")
    if report["verdict"] == "fail":
        sys.exit("Codex found a merge blocker. See the review summary for its practical impact.")
    print(f"PASS: no merge blockers. Advisory notes: {len(report['advisories'])}.")
