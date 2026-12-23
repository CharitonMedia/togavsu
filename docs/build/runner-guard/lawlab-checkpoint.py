"""Prepare and publish an exact-revision integration checkpoint."""

import hashlib
import json
import os
import re
import subprocess
import sys
import tempfile
import time
from itertools import count
from pathlib import Path
from urllib.error import HTTPError
from urllib.request import Request, urlopen


REPO = "CharitonMedia/togavsu"
BASE_BRANCH = "integration/data-migration"
API = f"https://api.github.com/repos/{REPO}"
WORKFLOW_PATH = ".github/workflows/lawlab-checkpoint.yml"
OWNER = "pattalkslaw-del"
# The repository's root commit is a stable status journal anchor across PR revisions.
ADMISSION_ANCHOR = "627c0e346cea7265a07639cb893ea2e7feb9a5ef"


def github(path, payload=None, *, missing_ok=False):
    headers = {"Accept": "application/vnd.github+json"}
    if token := os.environ.get("GH_TOKEN"):
        headers["Authorization"] = f"Bearer {token}"
    else:
        if payload is not None:
            raise SystemExit("Publishing requires the workflow token")
        command = ["gh", "api", "--hostname", "github.com", f"repos/{REPO}{path}"]
        response = subprocess.run(command, capture_output=True, text=True)
        if response.returncode == 0:
            return json.loads(response.stdout)
        if missing_ok and "HTTP 404" in response.stderr:
            return None
        raise SystemExit("GitHub CLI API read failed. Sign in to github.com and check repository access.")
    if payload is not None:
        headers["Content-Type"] = "application/json"
    data = json.dumps(payload).encode() if payload is not None else None
    try:
        with urlopen(Request(API + path, data=data, headers=headers)) as response:
            return json.load(response)
    except HTTPError as error:
        if missing_ok and error.code == 404:
            return None
        raise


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
    sys.path.insert(0, str(Path(__file__).resolve().parents[3] / "scripts"))
    from check_review import locked_contract, validate

    try:
        report = json.loads((evidence / "review-result.json").read_text(encoding="utf-8"))
        verdict = validate(report, current["base"], current["head"], current["task_id"], locked_contract(current))
    except (OSError, ValueError) as error:
        raise SystemExit(f"Review evidence rejected: {error}") from error
    return 0 if verdict == "pass" else 1


def is_owner_dispatch(run, pr, request):
    return (
        run["path"] in {WORKFLOW_PATH, f"{WORKFLOW_PATH}@main"} and run["event"] == "workflow_dispatch"
        and run["head_branch"] == "main" and run["actor"]["login"] == OWNER
        and run["head_repository"]["full_name"] == REPO
        and run["display_title"] == f"LawLab integration checkpoint for PR {pr} request {request}"
    )


def verify_run(run_id, current):
    run_id = int(run_id)
    request = latest_request(current)
    run = github(f"/actions/runs/{run_id}")
    if (
        not is_owner_dispatch(run, current["pr"], request) or run["run_attempt"] != 1
        or run["triggering_actor"]["login"] != OWNER
        or run["status"] != "completed" or run["conclusion"] != "success"
    ):
        raise SystemExit("Expected a successful, fresh owner dispatch of the LawLab workflow on main")
    require_admission(run_id, request)
    with tempfile.TemporaryDirectory() as temp:
        subprocess.run(
            ["gh", "run", "download", str(run_id), "--repo", f"github.com/{REPO}",
             "--name", "lawlab-checkpoint-1", "--dir", temp],
            check=True,
        )
        live = review_context(github(f"/pulls/{current['pr']}"))
        if live != current:
            raise SystemExit("The pull request changed while retrieving review evidence")
        verdict = validate_evidence(Path(temp), live)
        if verdict == 0:
            if latest_request(live) != request:
                raise SystemExit("A newer owner request supersedes the selected LawLab review")
            if review_context(github(f"/pulls/{live['pr']}")) != live:
                raise SystemExit("The pull request changed while verifying the LawLab review")
            print(f"Verified merge revisions: base {live['base']} head {live['head']}")
        return verdict


def status_context(current):
    # The status describes this snapshot only. A base or prose update changes its context.
    digest = hashlib.sha256(json.dumps(current, sort_keys=True).encode("utf-8")).hexdigest()
    return f"LawLab Codex checkpoint/{digest}"


def request_context(pr):
    return f"LawLab owner request/PR {pr}"


def latest_request(current):
    context = request_context(current["pr"])
    endpoint = f"/commits/{ADMISSION_ANCHOR}/statuses"
    for page in count(1):
        statuses = github(f"{endpoint}?per_page=100&page={page}")
        for status in statuses:
            if status["context"] == context and status["creator"]["login"] == OWNER:
                if status["state"] != "pending" or status["description"] != status_context(current):
                    raise SystemExit("The owner's latest LawLab request covers a different PR snapshot")
                return str(status["id"])
        if len(statuses) < 100:
            break
    raise SystemExit("No durable owner request exists for this PR. Dispatch from trusted main.")


def dispatch(current):
    cli = ["gh", "api", "--hostname", "github.com"]
    owner = subprocess.check_output([*cli, "user", "--jq", ".login"], text=True).strip()
    if owner != OWNER:
        raise SystemExit("Only the repository owner can request an integration checkpoint")
    payload = {
        "state": "pending",
        "context": request_context(current["pr"]),
        "description": status_context(current),
    }
    record = json.loads(subprocess.check_output(
        [*cli, "--method", "POST", f"repos/{REPO}/statuses/{ADMISSION_ANCHOR}", "--input", "-"],
        input=json.dumps(payload), text=True,
    ))
    request = str(record["id"])
    pending = {
        "state": "pending",
        "context": verdict_context(request),
        "description": "Awaiting the latest LawLab review",
    }
    subprocess.run([*cli, "--method", "POST", f"repos/{REPO}/statuses/{current['head']}", "--input", "-",
                    "--silent"], input=json.dumps(pending), text=True, check=True)
    # Bind the GitHub-issued run ID using the owner's identity, never a workflow token.
    workflow = WORKFLOW_PATH.rsplit("/", 1)[-1]
    dispatched = json.loads(subprocess.check_output(
        [*cli, "--method", "POST", "-H", "X-GitHub-Api-Version: 2026-03-10",
         f"repos/{REPO}/actions/workflows/{workflow}/dispatches", "--input", "-"],
        input=json.dumps({"ref": "main", "inputs": {"pr": str(current["pr"]), "request": request}}), text=True,
    ))
    run_id = dispatched.get("workflow_run_id")
    if type(run_id) is not int or run_id < 1:
        raise SystemExit("GitHub did not return a workflow run ID. Dispatch a fresh review.")
    binding = {"state": "pending", "context": admission_context(request),
               "description": "Owner-authorized LawLab run", "target_url": run_url(run_id)}
    subprocess.run([*cli, "--method", "POST", f"repos/{REPO}/statuses/{ADMISSION_ANCHOR}",
                    "--input", "-", "--silent"], input=json.dumps(binding), text=True, check=True)
    print(run_url(run_id))


def run_url(run_id):
    return f"https://github.com/{REPO}/actions/runs/{run_id}"


def admission_context(request):
    return f"LawLab admission/request {request}"


def verdict_context(request):
    return f"LawLab Codex checkpoint/request {request}"


def owner_binding(request):
    context = admission_context(request)
    endpoint = f"/commits/{ADMISSION_ANCHOR}/statuses"
    first_binding = None
    for page in count(1):
        statuses = github(f"{endpoint}?per_page=100&page={page}")
        for status in statuses:
            if status["context"] == context and status["creator"]["login"] == OWNER:
                if first_binding is None or status["id"] < first_binding["id"]:
                    first_binding = status
        if len(statuses) < 100:
            return first_binding


def require_admission(run_id, request, *, wait_for_binding=False):
    # An owner dispatch can start before the CLI receives its ID and records the binding.
    attempts = 7 if wait_for_binding else 1
    for attempt in range(attempts):
        first_binding = owner_binding(request)
        if first_binding is not None:
            break
        if attempt + 1 < attempts:
            time.sleep(5)
    if (first_binding is None or first_binding["state"] != "pending"
            or first_binding["description"] != "Owner-authorized LawLab run"
            or first_binding.get("target_url") != run_url(run_id)):
        raise SystemExit("This run has no matching owner authorization. Dispatch a fresh review.")


def require_current_base(git, current):
    ancestry = subprocess.run([*git, "merge-base", "--is-ancestor", current["base"], current["head"]])
    if ancestry.returncode:
        raise SystemExit("Update the pull request branch from its current integration base before review")


def write_review_patch(git, revision, output):
    # Keep Git's content-based binary detection and ignore candidate diff attributes.
    empty_tree = subprocess.check_output([*git, "hash-object", "-t", "tree", "-w", "--stdin"],
                                         input=b"").decode("ascii").strip()
    env = dict(os.environ, GIT_ATTR_NOSYSTEM="1")
    subprocess.run([*git, f"--attr-source={empty_tree}", "-c", f"core.attributesFile={os.devnull}",
                    "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--ignore-submodules=none", revision],
                   env=env, stdout=output, check=True)


def main():
    operation = sys.argv[1]
    number = os.environ["PR_NUMBER"]
    if not re.fullmatch(r"[1-9][0-9]{0,6}", number):
        raise SystemExit("Invalid PR number")
    current = review_context(github(f"/pulls/{number}"))
    if current["pr"] != int(number):
        raise SystemExit("Unexpected PR number")
    if operation == "dispatch":
        dispatch(current)
        return
    if operation == "admit":
        request = os.environ["LAWLAB_REQUEST"]
        if latest_request(current) != request:
            raise SystemExit("This dispatch does not match the latest durable owner request")
        require_admission(int(os.environ["GITHUB_RUN_ID"]), request, wait_for_binding=True)
        if latest_request(current) != request:
            raise SystemExit("A newer owner request supersedes this dispatch")
        snapshot = status_context(current)
        with Path(os.environ["GITHUB_OUTPUT"]).open("a", encoding="utf-8") as output:
            output.write(f"snapshot={snapshot}\n")
        return
    if operation == "prepare":
        if (status_context(current) != os.environ["LAWLAB_SNAPSHOT"]
                or latest_request(current) != os.environ["LAWLAB_REQUEST"]):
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
            write_review_patch(git, revision, diff)
        return
    if operation == "verify":
        raise SystemExit(verify_run(sys.argv[2], current))
    if operation != "publish":
        raise SystemExit("Unknown checkpoint operation")
    verdict = validate_evidence(Path(sys.argv[2]), current)
    run_id = int(os.environ["GITHUB_RUN_ID"])
    request = latest_request(current)
    run = github(f"/actions/runs/{run_id}")
    if (not is_owner_dispatch(run, current["pr"], request) or run["run_attempt"] != 1
            or run["triggering_actor"]["login"] != OWNER):
        raise SystemExit("Expected a fresh owner dispatch for publication")
    require_admission(run_id, request)
    if latest_request(current) != request:
        raise SystemExit("A newer owner request supersedes the selected LawLab review")
    if review_context(github(f"/pulls/{number}")) != current:
        raise SystemExit("The pull request changed while validating review evidence")
    github(f"/statuses/{current['head']}", {
        "state": "failure" if verdict else "success",
        "context": verdict_context(request),
        "description": f"Reviewed integration base {current['base'][:12]}",
        "target_url": run_url(run_id),
    })
    raise SystemExit(verdict)


if __name__ == "__main__":
    main()
