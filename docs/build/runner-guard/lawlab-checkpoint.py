"""Prepare and publish an exact-revision integration checkpoint."""

import hashlib
import json
import os
import re
import subprocess
import sys
import tempfile
from datetime import datetime
from itertools import count
from pathlib import Path
from urllib.error import HTTPError
from urllib.parse import urlencode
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


def validate_review_shape(value, schema):
    # The trusted review schema uses this subset of JSON Schema. Refuse additions
    # to the schema vocabulary until support is explicit here.
    supported = {"type", "enum", "properties", "required", "additionalProperties", "items"}
    types = {"object": dict, "array": list, "string": str}
    kind = schema.get("type")
    if schema.keys() - supported or kind not in types:
        raise SystemExit("Unsupported keyword or type in the trusted review schema")
    if type(value) is not types[kind] or ("enum" in schema and value not in schema["enum"]):
        raise SystemExit("Review result does not match the trusted review schema")
    if kind == "object":
        properties = schema["properties"]
        if schema["additionalProperties"] is not False:
            raise SystemExit("Expected a closed object in the trusted review schema")
        missing = set(schema["required"]) - value.keys()
        unexpected = value.keys() - properties.keys()
        if missing or unexpected:
            raise SystemExit("Review result does not match the trusted review schema")
        for key in value.keys() & properties.keys():
            validate_review_shape(value[key], properties[key])
    elif kind == "array":
        for item in value:
            validate_review_shape(item, schema["items"])


def validate_evidence(evidence, current):
    context = evidence / "review-context.json"
    if json.loads(context.read_text(encoding="utf-8")) != current:
        raise SystemExit("The pull request changed after the review started")
    result = evidence / "review-result.json"
    report = json.loads(result.read_text(encoding="utf-8"))
    schema = json.loads(Path("docs/build/review.schema.json").read_text(encoding="utf-8"))
    validate_review_shape(report, schema)
    if (report.get("reviewed_base"), report.get("reviewed_head"), report.get("task_id")) != (
        current["base"], current["head"], current["task_id"]
    ):
        raise SystemExit("Review evidence does not cover the current pull request")
    return subprocess.run(
        [sys.executable, "scripts/check_review.py", str(result),
         current["base"], current["head"], str(context)],
    ).returncode


def is_owner_dispatch(run, pr, request):
    return (
        run["path"] == WORKFLOW_PATH and run["event"] == "workflow_dispatch"
        and run["head_branch"] == "main" and run["actor"]["login"] == OWNER
        and run["head_repository"]["full_name"] == REPO
        and run["display_title"] == f"LawLab integration checkpoint for PR {pr} request {request}"
    )


def require_latest_dispatch(selected, pr, request):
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
        if any(run["run_number"] > selected["run_number"] and is_owner_dispatch(run, pr, request) for run in runs):
            raise SystemExit("A newer owner dispatch supersedes the selected LawLab review")
        if len(runs) < 100:
            break
    if not found_selected:
        raise SystemExit("The selected run is missing from the current LawLab workflow history")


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
            require_latest_dispatch(run, live["pr"], request)
            require_latest_admission(run, live)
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
    # The owner record exists before GitHub can queue or cancel the workflow.
    subprocess.run(["gh", "workflow", "run", WORKFLOW_PATH.rsplit("/", 1)[-1],
                    "--repo", f"github.com/{REPO}", "--ref", "main",
                    "-f", f"pr={current['pr']}", "-f", f"request={request}"], check=True)


def run_url(run_id):
    return f"https://github.com/{REPO}/actions/runs/{run_id}"


def admission_context(pr):
    return f"LawLab admission/PR {pr}"


def admission_statement(pr, run_id, number):
    return json.dumps({"pr": pr, "run_id": run_id, "run_number": number, "version": 1}, sort_keys=True).encode("ascii")


def has_admission_attestation(pr, run_id, number):
    statement = admission_statement(pr, run_id, number)
    digest = hashlib.sha256(statement).hexdigest()
    response = github(f"/attestations/sha256:{digest}", missing_ok=True)
    if not response or not response["attestations"]:
        return False
    with tempfile.TemporaryDirectory() as temp:
        subject = Path(temp) / "lawlab-admission.json"
        subject.write_bytes(statement)
        bundle = Path(temp) / "attestations.jsonl"
        bundle.write_text("\n".join(json.dumps(item["bundle"]) for item in response["attestations"]) + "\n",
                          encoding="utf-8")
        verified = subprocess.run(
            ["gh", "attestation", "verify", str(subject), "--repo", REPO, "--bundle", str(bundle),
             "--cert-identity", f"https://github.com/{REPO}/{WORKFLOW_PATH}@refs/heads/main",
             "--source-ref", "refs/heads/main", "--deny-self-hosted-runners"],
            capture_output=True,
        )
        if verified.returncode:
            raise SystemExit("Could not verify a recorded LawLab admission attestation")
        return True


def require_latest_admission(run, current):
    # Status history survives deletion of an Actions run. Compare run numbers, not
    # write order, so publishing another record for an older run cannot revive it.
    context = admission_context(current["pr"])
    endpoint = f"/commits/{ADMISSION_ANCHOR}/statuses"
    dispatched_at = datetime.fromisoformat(run["created_at"].replace("Z", "+00:00"))
    found_selected = False
    for page in count(1):
        statuses = github(f"{endpoint}?per_page=100&page={page}")
        for status in statuses:
            if (status["context"] != context or status["state"] != "pending"
                    or status["creator"]["login"] != "github-actions[bot]"):
                continue
            match = re.fullmatch(r"Authorized LawLab dispatch ([1-9][0-9]*)", status["description"] or "")
            target = re.fullmatch(re.escape(run_url("")) + r"([1-9][0-9]*)", status.get("target_url") or "")
            if not match or not target:
                continue
            number = int(match[1])
            run_id = int(target[1])
            recorded_at = datetime.fromisoformat(status["created_at"].replace("Z", "+00:00"))
            if recorded_at < dispatched_at:
                continue
            if number > run["run_number"]:
                if has_admission_attestation(current["pr"], run_id, number):
                    raise SystemExit("A newer recorded LawLab admission supersedes the selected review")
                raise SystemExit("A newer LawLab admission has no verifiable proof. Dispatch a fresh review.")
            if (number == run["run_number"] and run_id == run["id"]
                    and has_admission_attestation(current["pr"], run_id, number)):
                found_selected = True
        if len(statuses) < 100:
            break
    if not found_selected:
        raise SystemExit("The selected review has no durable LawLab admission for this snapshot")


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
        if latest_request(current) != os.environ["LAWLAB_REQUEST"]:
            raise SystemExit("This dispatch does not match the latest durable owner request")
        snapshot = status_context(current)
        run_id = int(os.environ["GITHUB_RUN_ID"])
        run_number = int(os.environ["GITHUB_RUN_NUMBER"])
        target_url = run_url(run_id)
        github(f"/statuses/{ADMISSION_ANCHOR}", {
            "state": "pending",
            "context": admission_context(current["pr"]),
            "description": f"Authorized LawLab dispatch {run_number}",
            "target_url": target_url,
        })
        # Clear an earlier green status before this dispatch can reach a runner.
        github(f"/statuses/{current['head']}", {
            "state": "pending",
            "context": snapshot,
            "description": "Awaiting the latest LawLab review",
            "target_url": target_url,
        })
        subject = Path(os.environ["RUNNER_TEMP"]) / "lawlab-admission.json"
        subject.write_bytes(admission_statement(current["pr"], run_id, run_number))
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
    require_latest_dispatch(run, current["pr"], request)
    require_latest_admission(run, current)
    if latest_request(current) != request:
        raise SystemExit("A newer owner request supersedes the selected LawLab review")
    if review_context(github(f"/pulls/{number}")) != current:
        raise SystemExit("The pull request changed while validating review evidence")
    github(f"/statuses/{current['head']}", {
        "state": "failure" if verdict else "success",
        "context": status_context(current),
        "description": f"Reviewed integration base {current['base'][:12]}",
        "target_url": run_url(run_id),
    })
    raise SystemExit(verdict)


if __name__ == "__main__":
    main()
