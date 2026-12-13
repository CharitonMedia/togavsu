"""Prepare and publish an exact-revision integration checkpoint."""

import json
import os
import re
import subprocess
import sys
from pathlib import Path
from urllib.request import Request, urlopen


REPO = "CharitonMedia/togavsu"
BASE_BRANCH = "integration/data-migration"
API = f"https://api.github.com/repos/{REPO}"


def github(path, payload=None):
    headers = {"Accept": "application/vnd.github+json"}
    if token := os.environ.get("GH_TOKEN"):
        headers["Authorization"] = f"Bearer {token}"
    if payload is not None:
        headers["Content-Type"] = "application/json"
    data = json.dumps(payload).encode() if payload is not None else None
    with urlopen(Request(API + path, data=data, headers=headers)) as response:
        return json.load(response)


def review_context(pr):
    if (
        pr["state"] != "open"
        or pr["base"]["ref"] != BASE_BRANCH
        or any(ref["repo"]["full_name"] != REPO for ref in (pr["base"], pr["head"]))
    ):
        raise SystemExit("Checkpoint requires an open same-repo PR into integration/data-migration")
    revisions = {side: pr[side]["sha"] for side in ("base", "head")}
    if any(not re.fullmatch(r"[0-9a-f]{40}", sha) for sha in revisions.values()):
        raise SystemExit("Invalid base or head SHA")
    prefix = "togavsu-task:"
    tasks = [label["name"][len(prefix):] for label in pr["labels"] if label["name"].startswith(prefix)]
    if tasks:
        raise SystemExit("The LawLab integration checkpoint accepts only unassigned integration PRs")
    return dict(**revisions, pr=pr["number"], task_id="unassigned", title=pr["title"], body=pr["body"])


def main():
    operation = sys.argv[1]
    number = os.environ["PR_NUMBER"]
    if not re.fullmatch(r"[1-9][0-9]{0,6}", number):
        raise SystemExit("Invalid PR number")
    current = review_context(github(f"/pulls/{number}"))
    if current["pr"] != int(number):
        raise SystemExit("Unexpected PR number")
    if operation == "prepare":
        Path("review-context.json").write_text(json.dumps(current), encoding="utf-8")
        with Path(os.environ["GITHUB_OUTPUT"]).open("a", encoding="utf-8") as output:
            for side in ("base", "head"):
                output.write(f"{side}={current[side]}\n")
        return
    if operation == "diff":
        if json.loads(Path("review-context.json").read_text(encoding="utf-8")) != current:
            raise SystemExit("The pull request changed during review setup")
        sys.path.insert(0, str(Path("scripts").resolve()))
        from build_controller import PROTECTED

        revision = f"{current['base']}...{current['head']}"
        git = ["git", "-C", "candidate"]
        if subprocess.check_output([*git, "rev-parse", "HEAD"], text=True).strip() != current["head"]:
            raise SystemExit("Candidate checkout does not match the reviewed head")
        paths = subprocess.check_output([*git, "diff", "-z", "--no-renames", "--name-only", revision])
        restricted = (".github/", ".git/", ".cursor/", "deploy/controller/", "docs/build/")
        for path in paths.decode("utf-8", "surrogateescape").split("\0"):
            if path in PROTECTED or path in {".gitmodules", "AGENTS.md"} or path.startswith(restricted):
                raise SystemExit("Protected path requires the control checkpoint")
        with Path("review.diff").open("wb") as diff:
            subprocess.run([*git, "diff", revision], stdout=diff, check=True)
        return
    if operation != "publish":
        raise SystemExit("Unknown checkpoint operation")
    evidence = Path(sys.argv[2])
    context = evidence / "review-context.json"
    if json.loads(context.read_text(encoding="utf-8")) != current:
        raise SystemExit("The pull request changed after the review started")
    result = evidence / "review-result.json"
    report = json.loads(result.read_text(encoding="utf-8"))
    if (report.get("reviewed_base"), report.get("reviewed_head"), report.get("task_id")) != (
        current["base"], current["head"], current["task_id"]
    ):
        raise SystemExit("Review evidence does not cover the current pull request")
    validation = subprocess.run(
        [sys.executable, "scripts/check_review.py", str(result),
         current["base"], current["head"], str(context)],
    )
    state = "failure" if validation.returncode else "success"
    github(f"/statuses/{current['head']}", {
        "state": state,
        "context": "LawLab Codex checkpoint",
        "description": f"Reviewed integration base {current['base'][:12]}",
        "target_url": f"https://github.com/{REPO}/actions/runs/{int(os.environ['GITHUB_RUN_ID'])}",
    })
    raise SystemExit(validation.returncode)


if __name__ == "__main__":
    main()
