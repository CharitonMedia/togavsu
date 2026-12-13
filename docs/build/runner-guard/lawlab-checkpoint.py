"""Prepare and publish an exact-revision integration checkpoint."""

import hashlib
import json
import os
import re
import subprocess
import sys
import tempfile
from itertools import count
from pathlib import Path
from urllib.parse import urlencode
from urllib.request import Request, urlopen


REPO = "CharitonMedia/togavsu"
BASE_BRANCH = "integration/data-migration"
API = f"https://api.github.com/repos/{REPO}"
WORKFLOW_PATH = ".github/workflows/lawlab-checkpoint.yml"
OWNER = "pattalkslaw-del"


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


def validate_evidence(evidence, current):
    context = evidence / "review-context.json"
    if json.loads(context.read_text(encoding="utf-8")) != current:
        raise SystemExit("The pull request changed after the review started")
    result = evidence / "review-result.json"
    report = json.loads(result.read_text(encoding="utf-8"))
    if (report.get("reviewed_base"), report.get("reviewed_head"), report.get("task_id")) != (
        current["base"], current["head"], current["task_id"]
    ):
        raise SystemExit("Review evidence does not cover the current pull request")
    return subprocess.run(
        [sys.executable, "scripts/check_review.py", str(result),
         current["base"], current["head"], str(context)],
    ).returncode


def is_owner_dispatch(run, pr):
    return (
        run["path"] == WORKFLOW_PATH and run["event"] == "workflow_dispatch"
        and run["head_branch"] == "main" and run["actor"]["login"] == OWNER
        and run["head_repository"]["full_name"] == REPO
        and run["display_title"] == f"LawLab integration checkpoint for PR {pr}"
    )


def require_latest_dispatch(selected, pr):
    # A newer dispatch supersedes an earlier pass even if it never produced evidence.
    # Match by PR, conservatively requiring a fresh pass if a later run never pinned revisions.
    filters = {"branch": "main", "event": "workflow_dispatch", "per_page": 100,
               "created": f">={selected['created_at']}"}
    endpoint = f"/actions/workflows/{WORKFLOW_PATH.rsplit('/', 1)[-1]}/runs"
    found_selected = False
    for page in count(1):
        response = github(f"{endpoint}?{urlencode(dict(filters, page=page))}")
        if response["total_count"] > 1000:
            raise SystemExit("Too many workflow runs to establish the latest dispatch. Dispatch a fresh review.")
        runs = response["workflow_runs"]
        found_selected |= any(run["id"] == selected["id"] for run in runs)
        if any(run["run_number"] > selected["run_number"] and is_owner_dispatch(run, pr) for run in runs):
            raise SystemExit("A newer owner dispatch supersedes the selected LawLab review")
        if len(runs) < 100:
            break
    if not found_selected:
        raise SystemExit("The selected run is missing from the current LawLab workflow history")


def verify_run(run_id, current):
    run_id = int(run_id)
    run = github(f"/actions/runs/{run_id}")
    if (
        not is_owner_dispatch(run, current["pr"]) or run["run_attempt"] != 1
        or run["triggering_actor"]["login"] != OWNER
        or run["status"] != "completed" or run["conclusion"] != "success"
    ):
        raise SystemExit("Expected a successful, fresh owner dispatch of the LawLab workflow on main")
    with tempfile.TemporaryDirectory() as temp:
        subprocess.run(
            ["gh", "run", "download", str(run_id), "--repo", REPO,
             "--name", "lawlab-checkpoint-1", "--dir", temp],
            check=True,
        )
        live = review_context(github(f"/pulls/{current['pr']}"))
        if live != current:
            raise SystemExit("The pull request changed while retrieving review evidence")
        verdict = validate_evidence(Path(temp), live)
        if verdict == 0:
            require_latest_dispatch(run, live["pr"])
        return verdict


def status_context(current):
    # The status describes this snapshot only. A base or prose update changes its context.
    digest = hashlib.sha256(json.dumps(current, sort_keys=True).encode("utf-8")).hexdigest()
    return f"LawLab Codex checkpoint/{digest}"


def require_current_base(git, current):
    ancestry = subprocess.run([*git, "merge-base", "--is-ancestor", current["base"], current["head"]])
    if ancestry.returncode:
        raise SystemExit("Update the pull request branch from its current integration base before review")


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
        require_current_base(git, current)
        paths = subprocess.check_output([*git, "diff", "-z", "--no-renames", "--name-only", revision])
        restricted = (".github/", ".git/", ".cursor/", "deploy/controller/", "docs/build/")
        for path in paths.decode("utf-8", "surrogateescape").split("\0"):
            if path in PROTECTED or path in {".gitmodules", "AGENTS.md"} or path.startswith(restricted):
                raise SystemExit("Protected path requires the control checkpoint")
        with Path("review.diff").open("wb") as diff:
            subprocess.run([*git, "diff", revision], stdout=diff, check=True)
        return
    if operation == "verify":
        raise SystemExit(verify_run(sys.argv[2], current))
    if operation != "publish":
        raise SystemExit("Unknown checkpoint operation")
    verdict = validate_evidence(Path(sys.argv[2]), current)
    if review_context(github(f"/pulls/{number}")) != current:
        raise SystemExit("The pull request changed while validating review evidence")
    github(f"/statuses/{current['head']}", {
        "state": "failure" if verdict else "success",
        "context": status_context(current),
        "description": f"Reviewed integration base {current['base'][:12]}",
        "target_url": f"https://github.com/{REPO}/actions/runs/{int(os.environ['GITHUB_RUN_ID'])}",
    })
    raise SystemExit(verdict)


if __name__ == "__main__":
    main()
