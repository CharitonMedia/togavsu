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
# The repository's root commit is a stable status journal anchor across PR revisions.
ADMISSION_ANCHOR = "627c0e346cea7265a07639cb893ea2e7feb9a5ef"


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
            require_latest_admission(run, live)
            if review_context(github(f"/pulls/{live['pr']}")) != live:
                raise SystemExit("The pull request changed while verifying the LawLab review")
            print(f"Verified merge revisions: base {live['base']} head {live['head']}")
        return verdict


def status_context(current):
    # The status describes this snapshot only. A base or prose update changes its context.
    digest = hashlib.sha256(json.dumps(current, sort_keys=True).encode("utf-8")).hexdigest()
    return f"LawLab Codex checkpoint/{digest}"


def run_url(run_id):
    return f"https://github.com/{REPO}/actions/runs/{run_id}"


def admission_context(pr):
    return f"LawLab admission/PR {pr}"


def require_latest_admission(run, current):
    # Status history survives deletion of an Actions run. Compare run numbers, not
    # write order, so publishing another record for an older run cannot revive it.
    context = admission_context(current["pr"])
    endpoint = f"/commits/{ADMISSION_ANCHOR}/statuses"
    found_selected = False
    for page in count(1):
        statuses = github(f"{endpoint}?per_page=100&page={page}")
        for status in statuses:
            if (status["context"] != context or status["state"] != "pending"
                    or status["creator"]["login"] != "github-actions[bot]"):
                continue
            match = re.fullmatch(r"Authorized LawLab dispatch ([1-9][0-9]*)", status["description"] or "")
            if not match:
                continue
            number = int(match[1])
            if number > run["run_number"]:
                raise SystemExit("A newer recorded LawLab admission supersedes the selected review")
            if number == run["run_number"] and status["target_url"] == run_url(run["id"]):
                found_selected = True
        if len(statuses) < 100:
            break
    if not found_selected:
        raise SystemExit("The selected review has no durable LawLab admission for this snapshot")


def require_current_base(git, current):
    ancestry = subprocess.run([*git, "merge-base", "--is-ancestor", current["base"], current["head"]])
    if ancestry.returncode:
        raise SystemExit("Update the pull request branch from its current integration base before review")


def push_verified_merge(git, remote, current, merge):
    # Git supplies the advertised remote OID to pre-push and the server compares
    # that same OID before updating the ref. A normal push still honors branch rules.
    branch = f"refs/heads/{BASE_BRANCH}"
    with tempfile.TemporaryDirectory() as hooks:
        hook = Path(hooks) / "pre-push"
        hook.write_text(
            "#!/bin/sh\n"
            "if ! read -r local_ref local_oid remote_ref remote_oid || "
            f'[ "$local_oid" != "{merge}" ] || [ "$remote_ref" != "{branch}" ] || '
            f'[ "$remote_oid" != "{current["base"]}" ] || read -r extra; then\n'
            "  echo 'The target differs from the exact reviewed integration base' >&2\n"
            "  exit 1\n"
            "fi\n",
            encoding="utf-8", newline="\n",
        )
        hook.chmod(0o700)
        subprocess.run([*git, "-c", f"core.hooksPath={hooks}", "push", "--no-follow-tags",
                        remote, f"{merge}:{branch}"], check=True)


def merge_verified(run_id, current):
    remote = f"https://github.com/{REPO}.git"
    with tempfile.TemporaryDirectory() as checkout:
        git = ["git", "-C", checkout]
        subprocess.run([*git, "init", "-q", "--bare"], check=True)
        subprocess.run([*git, "fetch", "--no-tags", remote,
                        f"refs/heads/{BASE_BRANCH}:refs/heads/verified-base",
                        f"refs/pull/{current['pr']}/head:refs/heads/verified-head"], check=True)
        for side in ("base", "head"):
            if subprocess.check_output([*git, "rev-parse", f"verified-{side}"], text=True).strip() != current[side]:
                raise SystemExit(f"The pull request {side} changed after verification")
        require_current_base(git, current)
        tree = subprocess.check_output([*git, "rev-parse", f"{current['head']}^{{tree}}"], text=True).strip()
        merge = subprocess.check_output(
            [*git, "commit-tree", tree, "-p", current["base"], "-p", current["head"],
             "-m", f"Merge pull request #{current['pr']} after LawLab checkpoint"], text=True,
        ).strip()
        verdict = verify_run(run_id, current)
        if verdict:
            return verdict
        push_verified_merge(git, remote, current, merge)
    return 0


def main():
    operation = sys.argv[1]
    number = os.environ["PR_NUMBER"]
    if not re.fullmatch(r"[1-9][0-9]{0,6}", number):
        raise SystemExit("Invalid PR number")
    current = review_context(github(f"/pulls/{number}"))
    if current["pr"] != int(number):
        raise SystemExit("Unexpected PR number")
    if operation == "admit":
        snapshot = status_context(current)
        github(f"/statuses/{ADMISSION_ANCHOR}", {
            "state": "pending",
            "context": admission_context(current["pr"]),
            "description": f"Authorized LawLab dispatch {int(os.environ['GITHUB_RUN_NUMBER'])}",
            "target_url": run_url(int(os.environ["GITHUB_RUN_ID"])),
        })
        with Path(os.environ["GITHUB_OUTPUT"]).open("a", encoding="utf-8") as output:
            output.write(f"snapshot={snapshot}\n")
        return
    if operation == "prepare":
        if status_context(current) != os.environ["LAWLAB_SNAPSHOT"]:
            raise SystemExit("The pull request changed after LawLab admission")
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
    if operation == "merge":
        raise SystemExit(merge_verified(sys.argv[2], current))
    if operation != "publish":
        raise SystemExit("Unknown checkpoint operation")
    verdict = validate_evidence(Path(sys.argv[2]), current)
    if review_context(github(f"/pulls/{number}")) != current:
        raise SystemExit("The pull request changed while validating review evidence")
    github(f"/statuses/{current['head']}", {
        "state": "failure" if verdict else "success",
        "context": status_context(current),
        "description": f"Reviewed integration base {current['base'][:12]}",
        "target_url": run_url(int(os.environ["GITHUB_RUN_ID"])),
    })
    raise SystemExit(verdict)


if __name__ == "__main__":
    main()
