"""Togavsu control plane: cloud work only, exact-revision review, durable decisions.

Installed from a reviewed commit; never imports or executes candidate application code.
Run once from a persistent systemd timer. STOP pauses all mutations, including merges.
"""
import argparse
import base64
import datetime as dt
import email.message
import fcntl
import hashlib
import io
import json
import os
from pathlib import Path
import re
import smtplib
import ssl
import subprocess
import sys
import urllib.error
import urllib.parse
import urllib.request
import uuid
import zipfile
import zlib

REPO = "CharitonMedia/togavsu"
# A plan may name another base_branch, such as an integration branch built beside main. Lane workflows are
# always dispatched from main, where the protected Lane agent workflow lives.
BASE_BRANCH_PATTERN = r"(?:[A-Za-z0-9][A-Za-z0-9._-]{0,40}|build/pasu)"


def base_branch(plan):
    base = plan.get("base_branch", "main")
    if not isinstance(base, str) or not re.fullmatch(BASE_BRANCH_PATTERN, base):
        raise ValueError("Invalid base_branch: " + repr(base))
    return base
RUN_ACTIVE = {"CREATING", "RUNNING", "WAITING_FOR_BACKGROUND_WORK"}
ACTIVE = RUN_ACTIVE | {"ACTIVE"}  # Agent lifecycle ACTIVE is only a conservative busy signal.
TERMINAL = {"FINISHED", "ERROR", "CANCELLED", "EXPIRED"}  # Cursor v1 Get A Run outcomes.
REQUIRED = {"Setup checks", "Codex checkpoint"}
CODEX_RUNNER = "render-1-codex"  # The guarded runner; see docs/build/runner-guard.
APP_ID = 15368  # GitHub Actions, verified against this repository's check runs.
LEGACY_REPAIR_HALT = "Three correction cycles exhausted; independent work may continue"
LEGACY_REVIEW_HALT = "Fresh review of current evidence did not arrive within 90 minutes"
UNAVAILABLE_REVIEW = "Could not verify the Codex review. Inspect the check before retrying."
PROTECTION_HALT = "Branch protection changed or no longer enforces required checkpoints"
CI_OWNERSHIP = (
    "The controller and integration lead own GitHub CI monitoring, review feedback, and future dispatch. "
    "Do not create background CI subscriptions (including github:ci:branch) or CI-wait continuation events, "
    "and do not start asynchronous background waits. Read-only synchronous status checks are allowed. "
    "Return the exact pushed commit SHA, local test commands and results, and links to pending CI checks. "
    "Report pending CI honestly, then finish this run; the controller will monitor CI and dispatch any further correction. "
    "Do not start another run or subscription to continue waiting."
)
CHECK_WORKFLOWS = {"Codex checkpoint": ".github/workflows/codex-checkpoint.yml",
                   "Setup checks": ".github/workflows/setup-checks.yml",
                   "Release checks": ".github/workflows/release-checks.yml",
                   "release-checks": ".github/workflows/release-checks.yml"}
for _name in ("Core tests", "API contract tests", "QA harness tests", "Supervisor tests", "Backup integration", "Supervisor image", "Full acceptance"):
    CHECK_WORKFLOWS[_name] = ".github/workflows/product-ci.yml"
# Only these exact jobs may be omitted by a verified routing decision.
FOCUSED_OMISSIONS = {
    "Supervisor tests", "QA harness tests", "Supervisor image", "Supervisor suite",
    "Supervisor checks and UI QC", "Supervisor update under load",
    "Core strict database run", "Core image cases", "Core first run and demo build",
}
RACE_JOB = "Core race tests ${{ matrix.shard }}/${{ matrix.total }}"
PRODUCT_ROUTED_JOBS = FOCUSED_OMISSIONS | {
    "Core tests", "API contract tests", "Backup integration", "Core image build",
    "Core format and vet", "Core go tests ${{ matrix.shard }}/${{ matrix.total }}", RACE_JOB,
}


def routed_omissions(plan):
    flags = ("review_only", "focused", "api", "backup", "certify")
    if any(type(plan.get(key)) is not bool for key in flags):
        return set()
    if plan["certify"]:
        return set()
    if plan["review_only"]:
        return PRODUCT_ROUTED_JOBS if not plan["focused"] else set()
    omitted = {RACE_JOB}
    if plan["focused"]:
        omitted |= FOCUSED_OMISSIONS
        if not plan["api"]:
            omitted.add("API contract tests")
        if not plan["backup"]:
            omitted.add("Backup integration")
    return omitted


def check_satisfied(check):
    return (check.get("status") == "completed"
            and (check.get("conclusion") == "success"
                 or (check.get("conclusion") == "skipped" and check.get("not_selected") is True)))


PROTECTED = {
    "AGENTS.md", "docs/build/AGENTS.md", "togavsu-core-prd.md",
    ".github/workflows/codex-checkpoint.yml", ".github/workflows/setup-checks.yml", ".github/workflows/lane-agent.yml",
    "scripts/build_controller.py", "scripts/scoped_pr_intake.py", "scripts/scoped_agent_intake.py", "scripts/scoped_controller_mcp.py", "scripts/test_scoped_pr_intake.py", "scripts/test_build_controller.py", "scripts/test_build_inference.py", "scripts/cursor_agents.py",
    "scripts/check_review.py", "scripts/check_setup.py", "scripts/test_review_gate.py",
    "docs/build/controller-plan.json", "docs/build/tasks.json", "docs/build/review.schema.json",
    "docs/build/acceptance-locks.json", "scripts/ci/review-pr-scope.py", "scripts/test_review_pr_scope.py",
    "docs/build/batch2-plan.json", "docs/build/acceptance-batch2.json", "docs/build/acceptance-lawpay.json", "docs/decisions/2026-12-03-lawpay-in-core.md",
    "docs/build/acceptance-release.json", "docs/decisions/2026-12-04-alpha-release-pipeline.md", "docs/decisions/2026-12-06-marketplace-safety.md", "docs/decisions/2026-12-08-doc-tender-rebuild.md",
    "docs/build/prompts/codex-review.md", "togavsu-initial-modules-prd.md", "docs/modules/CORE-CHANGES.md", "docs/modules/CORE-CHANGES-2.md",
    "togavsu-features-batch3-prd.md", "docs/build/acceptance-batch3.json",
    ".github/workflows/module-checkpoint.yml", "docs/build/prompts/module-review.md", "docs/build/module-tasks-batch3.json", "docs/build/module-tasks-layouts.json", "scripts/module_review_docs.py", "scripts/test_module_review_docs.py",
    "docs/decisions/2026-12-09-filed-text-records.md", "docs/build/acceptance-records.json",
    "docs/decisions/2026-12-11-failed-update-after-start.md",
} | {"docs/modules/" + _m + "/SPEC.md" for _m in ("documents", "email", "client-portal", "lawpay-docuseal", "quickbooks")}
MODULES_PRD = ("This is an initial modules task: also read the full togavsu-initial-modules-prd.md, the approved scope for "
               "the initial modules (core PRD section 9.10), and the docs/modules files your assignment names. That PRD "
               "outranks docs/modules/CORE-CHANGES.md, which outranks each SPEC.md. ")


class ReviewPending(Exception):
    pass


class ReviewUnvalidated(ValueError):
    """A failed check has no result confirmed by the validator."""


class ReviewSuperseded(Exception):
    pass


class AgentNotFound(Exception):
    """The agent endpoint itself returned 404, not its latest-run endpoint."""


class DispatchRefused(RuntimeError):
    """GitHub refused the dispatch, so nothing was sent; halt says a retry would not help."""

    def __init__(self, message, halt=False, live=False, pushed=False):
        super().__init__(message)
        self.halt = halt
        self.live = live  # An earlier run on the lane may be working after all: it keeps its worker slot.
        self.pushed = pushed  # The lane's branch holds commits nobody accounted for.


class ObservationError(ValueError):
    """The response cannot establish worker execution state; observe again later."""

    def __init__(self, message="", slots=1):
        super().__init__(message)
        self.slots = slots  # Worker slots the unobserved lane may be using: two when two Cursor runs may be live.


def validate_snapshot(snapshot):
    if not isinstance(snapshot, dict):
        raise ObservationError("Cursor snapshot is not an object")
    status = snapshot.get("status")
    if not isinstance(status, str) or status not in ACTIVE | TERMINAL:
        raise ObservationError("Cursor run status is missing or unrecognized")
    run_id = snapshot.get("run_id")
    if run_id is not None and (not isinstance(run_id, str) or (run_id and not run_id.strip())):
        raise ObservationError("Cursor run identity is malformed")
    if status in TERMINAL and not run_id:
        raise ObservationError("Terminal Cursor observation lacks a run identity")


def observation_error(error):
    return ("Cursor observation invalid: " + str(error) if isinstance(error, ObservationError)
        else "Cursor observation HTTP " + str(error.code) if isinstance(error, urllib.error.HTTPError)
        else type(error).__name__ + ": agent observation unavailable")


def parse_time(value):
    try:
        stamp = dt.datetime.fromisoformat(value.replace("Z", "+00:00"))
    except (AttributeError, TypeError, ValueError):
        return None
    return stamp if stamp.tzinfo else stamp.replace(tzinfo=dt.timezone.utc)


def now():
    return dt.datetime.now(dt.timezone.utc).isoformat()


def age(timestamp):
    return (dt.datetime.fromisoformat(now()) - dt.datetime.fromisoformat(timestamp)).total_seconds()


def review_problem(findings):
    # Review identity/summary/ordering/priority are metadata, not defect progress.
    normalized = []
    for finding in findings:
        file = finding.get("file")
        location = r"(?::\d+(?::\d+)?(?:-\d+(?::\d+)?)?|#L\d+(?:-L?\d+)?)"
        path = re.sub(location + "$", "", file) if file else file
        detail = " ".join(finding.get("detail", "").split())
        if path:
            detail = re.sub(re.escape(path) + location + r"(?![\w:])", lambda _: path, detail)
        detail = re.sub(r"\blines?\s+\d+(?::\d+)?(?:\s*[-–]\s*\d+(?::\d+)?)?\b",
            "line <location>", detail, flags=re.I)
        normalized.append({"file": path, "detail": detail})
    return {"review_findings": sorted(normalized, key=lambda f: json.dumps(f, sort_keys=True))}


# Fixed problem classes keep one fingerprint across runs and heads, so they count
# only consecutive repeats and reset on evidence of progress.
FIXED_PROBLEMS = ("interrupted", "missing-pr", "draft")
DEFAULT_CORRECTION_ATTENTION = 10
DEFAULT_MAX_CORRECTIONS = 30
# CI that cannot reach a server it needs (Ubuntu's package servers, a lost runner) is not a code
# problem. Such a failure gets one rerun and then an emailed hold, never an agent correction.
INFRA_FAILURE = re.compile(r"Temporary failure resolving|Could not resolve host|Unable to fetch some archives"
                           r"|^(?:\S+\s+)?[EW]: Failed to fetch |lost communication with the server"
                           r"|The runner has received a shutdown signal", re.M)
JOB_URL = re.compile(r"/actions/runs/(\d+)/job/(\d+)")
# Stall alerts: a stopped, held or repeating step emails the plan's alert_email instead of
# retrying silently. Each condition is emailed once; it can alert again only after it clears.
MERGE_REFUSED = re.compile(r"HTTP (405|409|422)")  # GitHub refused the merge; nothing was merged.
MERGE_REFUSAL_LIMIT = 2  # More than one controller cycle refused: hold merge retries.
MERGE_HOLD_STATES = {"blocked", "unknown", None}  # Retry a held merge only once GitHub reports another state.
ERROR_ALERT_TICKS = 3  # The same control error on this many consecutive ticks is a repeating failure.
DEFAULT_IDLE_ALERT_SECONDS = 3600  # No state change for an hour while no agent run is active.
ALERT_RETRY_SECONDS = 900  # After a failed alert email, wait this long before trying again.
PROGRESS_FIELDS = ("agent_status", "pr", "last_submission", "last_dispatched_run", "waiting", "repair_count",
                   "correction_volume", "merge_intent", "completed", "review_hold")


class Mailer:
    """Sends alerts the way the build server's Doc Tender report does: SMTP over SSL, SMTP_* from the environment."""
    def send(self, to, subject, body):
        host, user, password = (os.environ.get(k, "") for k in ("SMTP_HOST", "SMTP_USER", "SMTP_PASS"))
        if not (host and user and password):
            raise RuntimeError("SMTP_HOST, SMTP_USER and SMTP_PASS must be set to send controller alerts")
        message = email.message.EmailMessage()
        message["Subject"], message["From"], message["To"] = subject, user, to
        message.set_content(body)
        with smtplib.SMTP_SSL(host, int(os.environ.get("SMTP_PORT", "465")), context=ssl.create_default_context(),
                              timeout=45) as server:
            server.login(user, password)
            refused = server.send_message(message)
        if refused:
            raise RuntimeError("Mail server refused " + ", ".join(refused))


def alert_email(plan):
    return plan.get("alert_email") or os.environ.get("TOGAVSU_ALERT_EMAIL")


NOTE_LIMIT = 4000  # Characters of one operator note.


def with_operator_notes(record, prompt, public_only=False):
    # A Cursor tag lane posts its prompt as a public pull request comment, so it carries only notes marked public.
    notes = [n for n in record.get("operator_notes") or [] if n.get("public") or not public_only]
    if not notes:
        return prompt
    return ("Integration lead instructions for this fix pass (approved by Patrick). They are part of this "
            "assignment: do them within its owned paths and PRD scope, with regression tests, alongside the findings "
            "below. They do not relax any gate.\n" + "\n".join("- " + n["text"] for n in notes) + "\n\n" + prompt)


STAGE_HEADING = re.compile(r"^##\s+Stage report\s*$", re.I | re.M)
STAGE_LIMIT = 8000  # Characters of a PR's Stage report section carried into the email and the issue comment.


def stage_report_section(body):
    # The PR body's "## Stage report" section, up to the next level-one or level-two heading.
    found = STAGE_HEADING.search(body or "")
    if not found:
        return ""
    rest = body[found.end():]
    end = re.search(r"^#{1,2}\s", rest, re.M)
    return (rest[:end.start()] if end else rest).strip()[:STAGE_LIMIT]


def problem_fingerprints(problem):
    # Keep singleton fingerprints stable, but never give A a fresh budget just
    # because the next report changes from [A, B] to [A, C].
    # ponytail: exact normalized text, so a reworded finding is a new problem; ceiling: per-assignment correction volume (correction_attention_threshold, max_corrections_per_assignment); trigger: an assignment reaches correction_ceiling while its findings name the same file and defect.
    parts = [problem]
    if isinstance(problem, dict):
        for kind in ("review_findings", "failed_checks", "missing_checks"):
            if problem.get(kind):
                parts = [{kind: [item]} for item in problem[kind]]
                break
    return sorted({hashlib.sha256(json.dumps(part, sort_keys=True).encode()).hexdigest() for part in parts})


def observe_dispatch(record, snapshot):
    # Persist what a validated snapshot proves about the acknowledged run: that
    # it was seen, or (until then) which other run IDs were still being reported.
    expected = record.get("last_dispatched_run")
    run_id = snapshot.get("run_id")
    if not isinstance(expected, str) or not expected or record.get("last_dispatched_run_observed"):
        return
    if run_id == expected:
        record["last_dispatched_run_observed"] = True
    elif isinstance(run_id, str) and run_id:
        stale = record.setdefault("last_dispatch_stale_runs", [])
        if run_id not in stale:
            stale.append(run_id)


def unobserved_run(record, snapshot):
    # A successful POST reserves a slot until its run becomes visible. A stale
    # run, even one other than the immediate predecessor, proves nothing about it.
    # Once the exact run was seen, only a different identified run that was not
    # the predecessor or reported before it is a newer run of the same agent.
    if "last_dispatched_run" not in record:
        return False
    expected = record.get("last_dispatched_run")
    run_id = snapshot.get("run_id")
    if not isinstance(expected, str) or not expected:
        return True
    if run_id == expected:
        return False
    if not record.get("last_dispatched_run_observed") or not isinstance(run_id, str) or not run_id:
        return True
    return run_id == record.get("last_dispatch_source_run") or run_id in record.get("last_dispatch_stale_runs", [])


def dispatched_run_seen(record, snapshot):
    return "last_dispatched_run" in record and not unobserved_run(record, snapshot)


def atomic(path, obj):
    temp = path.with_suffix(".tmp")
    with open(temp, "w") as out:
        json.dump(obj, out, indent=2)
        out.write("\n")
        out.flush()
        os.fsync(out.fileno())
    os.replace(temp, path)
    directory = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(directory)
    finally:
        os.close(directory)


def github_rows(fetch):
    """Read every page of a GitHub list requested with per_page=100."""
    page = 1
    while True:
        rows = fetch(page)
        yield from rows
        if len(rows) < 100:
            return
        page += 1


def latest_checks(checks):
    result = {}
    for check in checks:
        if check.get("app", {}).get("id") != APP_ID:
            continue
        old = result.get(check["name"])
        if old is None or check["id"] > old["id"]:
            result[check["name"]] = check
    return result


def validate_review(report, context, pr, main, expected_task=None):
    if not isinstance(report, dict) or not isinstance(context, dict):
        raise ValueError("Review and context must be JSON objects")
    if expected_task is not None and (report.get("task_id") != expected_task or context.get("task_id") != expected_task):
        raise ValueError("Independent review does not cover the expected assignment")
    if context.get("body") != pr.get("body") or (context.get("title") or "") != (pr.get("title") or ""):
        raise ReviewSuperseded("PR evidence changed after the reviewed event")
    if expected_task is not None and [label["name"] for label in pr.get("labels", [])
            if label["name"].startswith("togavsu-task:")] != ([] if expected_task == "unassigned" else ["togavsu-task:" + expected_task]):
        raise ReviewSuperseded("PR task identity changed after review")
    if context.get("head") != pr["head"]["sha"] or context.get("base") != main:
        raise ValueError("Stale review context")
    # Reviews made before the target branch was recorded were all for main.
    if context.get("base_ref", "main") != pr.get("base", {}).get("ref", "main"):
        raise ReviewSuperseded("PR target branch changed after review")
    if context.get("pr") != pr["number"]:
        raise ValueError("Review belongs to another PR")
    if report.get("reviewed_head") != context["head"] or report.get("reviewed_base") != main:
        raise ValueError("Stale review verdict")
    if not isinstance(report.get("verdict"), str) or report["verdict"] not in {"pass", "fail"} or not isinstance(report.get("findings"), list):
        raise ValueError("Malformed verdict")
    if not isinstance(report.get("summary"), str) or not report["summary"].strip():
        raise ValueError("Missing review summary")
    if report["verdict"] == "pass" and report["findings"]:
        raise ValueError("Passing review has unresolved findings")


def extract_review(blob, *, require_validated_failure=False):
    if len(blob) > 10_000_000:
        raise ValueError("Oversized review artifact")
    with zipfile.ZipFile(io.BytesIO(blob)) as archive:
        def read_document(name):
            matches = [i for i in archive.infolist() if Path(i.filename).name == name]
            if len(matches) != 1 or matches[0].file_size > 2_000_000:
                raise ValueError("Missing, duplicate or oversized review data: " + name)
            return json.loads(archive.read(matches[0]))

        context = read_document("review-context.json")
        # GitHub may upload the draft after the live PR check fails. Only the validator
        # can mark the separate context, so check that receipt before reading a failed report.
        if require_validated_failure and (not isinstance(context, dict) or context.get("validated_verdict") != "fail"):
            raise ReviewUnvalidated
        report = read_document("review-result.json")
        if require_validated_failure and (not isinstance(report, dict) or report.get("verdict") != "fail"):
            raise ReviewUnvalidated
        return report, context


class Remote:
    """Only GitHub metadata/artifacts and Cursor's public control API are accessed."""
    def gh(self, path, method="GET", payload=None, binary=False):
        args = ["gh", "api", "--method", method, "repos/" + REPO + "/" + path]
        if payload is not None:
            args += ["--input", "-"]
        proc = subprocess.run(args, input=None if payload is None else json.dumps(payload).encode(),
                              capture_output=True, timeout=55)
        if proc.returncode:
            # gh's diagnostic contains status/path, not the authentication token.
            raise RuntimeError(proc.stderr.decode(errors="replace")[-1800:])
        return proc.stdout if binary else json.loads(proc.stdout or b"{}")

    def graphql(self, query, variables):
        args = ["gh", "api", "graphql", "-f", "query=" + query]
        for name, value in variables.items():
            args += ["-F", name + "=" + str(value)]
        proc = subprocess.run(args, capture_output=True, timeout=55)
        if proc.returncode:
            raise RuntimeError(proc.stderr.decode(errors="replace")[-1800:])
        return json.loads(proc.stdout or b"{}")

    def unresolved_threads(self, number):
        # Review threads still open on the pull request, across every page.
        owner, name = REPO.split("/")
        query = ("query($owner:String!,$name:String!,$number:Int!,$after:String){repository(owner:$owner,name:$name)"
                 "{pullRequest(number:$number){reviewThreads(first:100,after:$after){nodes{isResolved}"
                 "pageInfo{hasNextPage endCursor}}}}}")
        count, after = 0, None
        while True:
            variables = {"owner": owner, "name": name, "number": number}
            if after:
                variables["after"] = after
            threads = self.graphql(query, variables)["data"]["repository"]["pullRequest"]["reviewThreads"]
            count += sum(1 for node in threads["nodes"] if not node["isResolved"])
            if not threads["pageInfo"]["hasNextPage"]:
                return count
            after = threads["pageInfo"]["endCursor"]

    def cursor(self, method, path, body=None):
        key = os.environ["CURSOR_API_KEY"]
        request = urllib.request.Request("https://api.cursor.com/v1" + path,
            data=None if body is None else json.dumps(body).encode(), method=method,
            headers={"Authorization": "Basic " + base64.b64encode((key + ":").encode()).decode(),
                     "Content-Type": "application/json"})
        with urllib.request.urlopen(request, timeout=45) as response:
            return json.load(response)

    def agent(self, record):
        try:
            agent = self.cursor("GET", "/agents/" + record["agent_id"])
        except urllib.error.HTTPError as error:
            if error.code == 404:
                raise AgentNotFound("Cursor agent endpoint returned HTTP 404") from error
            raise
        if not isinstance(agent, dict) or agent.get("id") != record["agent_id"]:
            raise ObservationError("Cursor agent response does not match the requested identity")
        run_id = agent.get("latestRunId")
        if run_id is None or run_id == "":
            # Agent lifecycle IDLE/ARCHIVED is not a terminal run result.
            snapshot = {"status": "ACTIVE" if agent.get("status") == "ACTIVE" else None,
                "run_id": None, "git": {}, "updated_at": agent.get("updatedAt")}
        else:
            if not isinstance(run_id, str) or not run_id.strip():
                raise ObservationError("Cursor latest run identity is malformed")
            snapshot = self.run(record, run_id)
        validate_snapshot(snapshot)
        return snapshot

    def run(self, record, run_id):
        # One run by ID: its identity, agent and status must all match exactly.
        run = self.cursor("GET", "/agents/" + record["agent_id"] + "/runs/" + run_id)
        if (not isinstance(run, dict) or run.get("id") != run_id
                or run.get("agentId") != record["agent_id"]):
            raise ObservationError("Cursor run response does not match the requested agent and run")
        status = run.get("status")
        if not isinstance(status, str) or status not in RUN_ACTIVE | TERMINAL:
            raise ObservationError("Cursor run status is missing or unrecognized")
        return {"status": status, "run_id": run_id, "git": run.get("git", {}),
            "updated_at": run.get("updatedAt"), "created_at": run.get("createdAt")}

    def checkpoint_runner_allowed(self, job):
        return job.get("runner_name") == CODEX_RUNNER

    def review(self, check):
        if not self.authentic_checkpoint(check):
            raise ValueError("Checkpoint is not the protected workflow's actual check run")
        match = re.search(r"/actions/runs/(\d+)/", check.get("details_url", ""))
        if not match:
            raise ValueError("Review check has no workflow run")
        run = match.group(1)
        provenance = self.gh("actions/runs/" + run)
        if (provenance.get("path") != ".github/workflows/codex-checkpoint.yml"
                or provenance.get("event") != "pull_request"
                or provenance.get("head_sha") != check["head_sha"]):
            raise ValueError("Check did not originate from the protected Codex workflow at this head")
        if provenance.get("status") != "completed":
            raise ReviewPending("Workflow attempt is still queued or running")
        if provenance.get("conclusion") == "cancelled":
            # A newer PR event normally owns the concurrency group. Replaying
            # this old event would cancel its replacement and restore stale evidence.
            raise ReviewSuperseded("Cancelled checkpoint; await the replacement review event")
        if provenance.get("conclusion") != check.get("conclusion"):
            raise ValueError("Check result contradicts the protected workflow result")
        # A PR can edit its copy of the workflow. Only the Render-1 runner, whose
        # guard runs a job only when the workflow matches main's, makes a review
        # trustworthy, so the job must have run there.
        job_id = re.search(r"/job/(\d+)", check.get("details_url") or "")
        if not job_id:
            raise ValueError("Codex review has no job link")
        job = self.gh("actions/jobs/" + job_id.group(1))
        if not self.checkpoint_runner_allowed(job):
            raise ValueError("Codex review did not run on the guarded Render-1 runner")
        failed = check.get("conclusion") != "success"
        try:
            artifacts = self.gh("actions/runs/" + run + "/artifacts?per_page=100")
            expected = "codex-review-" + check["head_sha"] + "-attempt-" + str(provenance["run_attempt"])
            found = [a for a in artifacts["artifacts"] if a["name"] == expected and not a["expired"]]
            if len(found) != 1:
                raise ValueError("Review artifact unavailable")
            blob = self.gh("actions/artifacts/" + str(found[0]["id"]) + "/zip", binary=True)
            return extract_review(blob, require_validated_failure=failed)
        except (ValueError, KeyError, zipfile.BadZipFile) as error:
            if failed:
                raise ReviewUnvalidated from error
            raise

    def checks(self, head):
        self._product_routes = {}  # Revalidate the route on each fresh check inventory.
        checks = list(github_rows(lambda page: self.gh(
            f"commits/{head}/check-runs?per_page=100&page={page}")["check_runs"]))
        native = [self.native_check(c) for c in checks]
        return latest_checks([c for c in native if c is not None])

    def authentic_checkpoint(self, check):
        return check.get("name") == "Codex checkpoint" and self.native_check(check) is not None

    def product_omissions(self, run, run_id):
        """Read the exact receipt from the genuine routing job, never candidate prose."""
        cache = getattr(self, "_product_routes", None)
        if cache is None:
            cache = self._product_routes = {}
        key = (run_id, run.get("run_attempt"), run.get("head_sha"))
        if key in cache:
            return cache[key]
        cache[key] = set()  # Any unverifiable evidence is a hold, not a pass.
        try:
            attempt = run["run_attempt"]
            if type(attempt) is not int or attempt < 1:
                return set()
            jobs = self.gh(f"actions/runs/{run_id}/attempts/{attempt}/jobs?per_page=100")
            if jobs["total_count"] != len(jobs["jobs"]):
                return set()
            scope = [j for j in jobs["jobs"] if j["name"] == "Product test routing"]
            if len(scope) != 1:
                return set()
            source = scope[0]
            if (source["run_id"] != run_id or source["run_attempt"] != attempt
                    or source["head_sha"] != run["head_sha"] or source["conclusion"] != "success"
                    or source["status"] != "completed"):
                return set()
            raw = self.gh(f"actions/jobs/{source['id']}/logs", binary=True).decode("utf-8")
            receipts = re.findall(r"(?m)^\S+Z TOGAVSU_PRODUCT_PLAN=(\{[^\r\n]+\})\r?$", raw)
            if len(receipts) != 1:
                return set()
            plan = json.loads(receipts[0])
            base, head, number = plan["base"], plan["head"], plan["pr"]
            if (type(number) is not int or number <= 0 or head != run["head_sha"]
                    or not all(re.fullmatch(r"[0-9a-f]{40}", rev) for rev in (base, head))):
                return set()
            pr = self.gh(f"pulls/{number}")
            if (pr["state"] != "open" or pr["base"]["sha"] != base or pr["head"]["sha"] != head
                    or pr["head"]["ref"] != run["head_branch"]
                    or any(pr[side]["repo"]["full_name"] != REPO for side in ("base", "head"))):
                return set()
            # A candidate workflow can invent a receipt; only unchanged trusted base
            # workflow code can certify omissions. Its classifiers run at the base SHA.
            path = "contents/.github/workflows/product-ci.yml?ref="
            trusted = self.gh(path + base)
            candidate = self.gh(path + head)
            if (trusted.get("type") != "file" or candidate.get("type") != "file"
                    or not re.fullmatch(r"[0-9a-f]{40}", trusted.get("sha", ""))
                    or trusted["sha"] != candidate.get("sha")):
                return set()
            cache[key] = routed_omissions(plan)
        except (RuntimeError, KeyError, TypeError, ValueError, OSError, subprocess.TimeoutExpired):
            return set()
        return cache[key]

    def native_check(self, check):
        if check.get("app", {}).get("id") != APP_ID:
            return None
        match = re.fullmatch(r"https://github.com/CharitonMedia/togavsu/actions/runs/(\d+)/job/(\d+)", check.get("details_url", ""))
        if not match:
            return None
        run_id, job_id = map(int, match.groups())
        try:
            job = self.gh("actions/jobs/" + str(job_id))
            run = self.gh("actions/runs/" + str(run_id))
        except RuntimeError as error:
            if "HTTP 404" in str(error):
                return None
            raise
        identity = (job.get("id") == job_id and job.get("run_id") == run_id
                and job.get("check_run_url") == "https://api.github.com/repos/" + REPO + "/check-runs/" + str(check["id"])
                and job.get("head_sha") == check.get("head_sha") and job.get("name") == check.get("name")
                and run.get("head_sha") == check.get("head_sha"))
        if not identity or run.get("path") != CHECK_WORKFLOWS.get(check["name"], run.get("path")):
            return None
        if check["name"] == "Codex checkpoint" and run.get("event") != "pull_request":
            return None
        if job.get("status") not in {"queued", "in_progress", "completed", "waiting", "pending", "requested"}:
            return None
        native = dict(check, status=job["status"], conclusion=job.get("conclusion"))
        native.pop("not_selected", None)
        if (native["conclusion"] == "skipped" and run.get("path") == ".github/workflows/product-ci.yml"
                and run.get("event") == "pull_request" and run.get("status") == "completed"
                and run.get("conclusion") == "success" and check["name"] in PRODUCT_ROUTED_JOBS
                and job.get("run_attempt") == run.get("run_attempt")
                and check["name"] in self.product_omissions(run, run_id)):
            native["not_selected"] = True
        if run.get("status") and run["status"] != "completed" and native["status"] == "completed":
            native.update(status="in_progress", conclusion=None)
        if run.get("status") == "completed" and run.get("conclusion") != "success" and native["conclusion"] == "success":
            native["conclusion"] = run.get("conclusion")  # Never let a synthetic success mask a failed genuine workflow.
        return native

    def changed_files(self, number):
        pr = self.gh("pulls/" + str(number))
        count = pr.get("changed_files")
        if type(count) is not int or not 0 <= count < 3000:
            raise ValueError("PR file inventory is missing or reaches GitHub's 3000-file cap")
        files = list(github_rows(lambda page: self.gh(f"pulls/{number}/files?per_page=100&page={page}")))
        fresh = self.gh("pulls/" + str(number))
        if (len(files) != count or len({f["filename"] for f in files}) != count
                or fresh.get("changed_files") != count or fresh["head"]["sha"] != pr["head"]["sha"]):
            raise ValueError("Incomplete or changed PR file inventory; protected-file scan unavailable")
        return files

    def test_failures(self, checks):
        return [{"name": c["name"], "conclusion": c.get("conclusion"), "url": c.get("details_url")}
                for c in checks.values() if c["status"] == "completed" and not check_satisfied(c)]

    def infrastructure_failures(self, failures):
        # {check name: (run id, first matching log line)} for failures whose job log shows CI could not
        # reach a server. An unreadable log counts as an ordinary failure.
        found = {}
        for failure in failures:
            match = JOB_URL.search(failure.get("url") or "")
            if not match:
                continue
            try:
                log = self.gh("actions/jobs/" + match.group(2) + "/logs", binary=True)
            except (RuntimeError, OSError, subprocess.SubprocessError):
                continue
            text = log.decode(errors="replace") if isinstance(log, bytes) else ""
            hit = INFRA_FAILURE.search(text)
            if hit:
                end = text.find("\n", hit.end())
                line = text[text.rfind("\n", 0, hit.start()) + 1:end if end >= 0 else len(text)]
                found[failure["name"]] = (match.group(1), line.strip()[-300:])
        return found


LANE_WORKFLOW = ".github/workflows/lane-agent.yml"
# codex runs on the LawLab Codex runner, on Patrick's ChatGPT sign-in. zen and nvidia run OpenCode's CLI in a
# GitHub-hosted lane: zen on OpenCode Zen's free models with no key, nvidia on NVIDIA's API with
# NVIDIA_API_KEY. Each takes an ordered model list from the plan (zen_models, nvidia_models) and uses the first
# model that answers.
# go runs OpenCode Go on Patrick's Go plan with OPENCODE_API_KEY, openrouter runs OpenRouter with OPENROUTER_API_KEY.
LANE_WORKERS = ("claude", "cursor", "codex", "zen", "go", "openrouter", "nvidia", "local", "cheaper-free", "cheaper-paid")
FREE_FIRST_WORKERS = {"local", "zen", "openrouter", "cheaper-free", "cheaper-paid"}
OPENCODE_WORKERS = {"zen": "zen_models", "go": "go_models", "openrouter": "openrouter_models", "nvidia": "nvidia_models", "local": "local_models",
                    "cheaper-free": "cheaper_free_models", "cheaper-paid": "cheaper_paid_models"}
OPENCODE_MODEL_LIMIT = 8  # Models one OpenCode lane may try, in order.
LANE_MODEL_PATTERN = r"[A-Za-z0-9][A-Za-z0-9._/-]{0,80}"  # Mirrors the Lane agent workflow's dispatch check.
LANE_MODELS_PATTERN = LANE_MODEL_PATTERN + "(?:," + LANE_MODEL_PATTERN + "){0,%d}" % (OPENCODE_MODEL_LIMIT - 1)
DEFAULT_LIMIT_RETRY = dt.timedelta(minutes=60)  # A limited worker with no reset time is tried again after this.
WORKER_NAMES = {"cursor-tag": "Cursor (GitHub app)", "cursor": "Cursor CLI", "claude": "Claude Code",
                "codex": "Codex", "zen": "OpenCode Zen", "go": "OpenCode Go", "openrouter": "OpenRouter",
                "nvidia": "NVIDIA"}
# A worker's own message that it is out of usage, rate limited or out of credits. Read only from the worker's error
# output or from a Cursor reply that is not a finished run, never from the code or a summary of finished work.
LIMIT_TEXT = re.compile(r"usage limit (?:reached|exceeded|hit)|(?:reached|exceeded|hit) (?:your|the) (?:usage |rate |spend )?limit\b"
                        r"|rate limit (?:reached|exceeded)|rate_limit_error|too many requests|(?:HTTP|status|error|code)[ :]*429\b"
                        r"|out of credits|insufficient (?:credits?|balance|funds)|credit balance is too low"
                        r"|resource has been exhausted|quota exceeded|exceeded your (?:usage |api |request |daily |monthly )?quota", re.I)
# Cursor's GitHub app tells the person who tagged it, in the second person; a review or summary about rate limits
# in the code does not. Only such a reply, as Cursor's first answer to a tag, is taken as its usage limit.
# Each form says the allowance is used up (hit, reached, exceeded, run out), never just that a limit exists, so advice
# such as "you should add a rate limit" is not one.
TAG_LIMIT_TEXT = re.compile(r"\byou(?:'ve| have)? (?:hit|reached|exceeded|used up|run out of) (?:your|the) "
                            r"(?:(?:usage|spend|spending|rate|request|monthly|weekly|plan|included|free)[ -])*(?:limit|quota|allowance)\b"
                            r"|\byou(?:'re| are) out of (?:usage|credits|requests)\b"
                            r"|\b(?:usage|spend|spending) limit (?:has been |was )?(?:reached|exceeded|hit)\b", re.I)
LANE_PROMPT_LIMIT = 60_000  # GitHub caps a workflow_dispatch payload at 65,535 characters.
LANE_ARTIFACT_LIMIT = 300_000_000
LANE_DISPATCH_GRACE = dt.timedelta(minutes=15)  # A dispatched run appears within seconds, even while queued.
LANE_QUEUED = {"queued", "waiting", "requested", "pending"}
LANE_OUTCOME = {"success": "FINISHED", "cancelled": "CANCELLED", "timed_out": "EXPIRED"}
TAG_WORKER = "cursor-tag"  # Cursor's GitHub app, started by an @cursor comment on the lane's pull request.
WORKERS = LANE_WORKERS + (TAG_WORKER,)
TAG_BOT = "cursor[bot]"
TAG_AUTHOR = "pattalkslaw-del"  # The account the controller posts its tags as; no one else's comment is a tag.
TAG_COMMENT_LIMIT = 65_000  # GitHub caps a comment body at 65,536 characters.
TAG_AGENT_LINK = "https://cursor.com/agents/"  # Cursor links its agent from every acknowledgement it posts.
TAG_WORKING = "Taking a look"  # Cursor's acknowledgement while its agent works.
TAG_SILENT = "Cursor did not answer within 15 minutes"  # The refusal of a tag withdrawn as silent.
# Cursor's replies carry no reference to the tag they answer, and every tag on a pull request answers with the same
# agent link, so the controller stamps each tag with its run ID and credits work to a run by that ID alone.
TAG_REQUEST = re.compile(r"Request ID:\s*`?(run-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})(?![0-9A-Za-z-])")
TAG_PREFIX = ("@cursor Request ID: {id}\n\nYou are the builder for this pull request. Push your commits to this pull "
    "request's branch, {branch}, without force. Do not open another pull request, do not mark this one ready (the "
    "controller does that when you finish), do not merge, and do not change anything under .github/, "
    "deploy/controller/, .cursor/ or the controller's protected files. Your instructions follow.\n\n")
TAG_ID_RULE = ("\n\nThe controller credits work to this request by its ID alone. Put the line `Request ID: {id}` in "
    "your final summary comment, and make it the last line of every commit message you push for this request, "
    "before any Co-authored-by trailer. Work without the ID is not credited to this request.")
TAG_REREQUEST_MARK = "<!-- togavsu-lane-rerequest: {id} -->"
TAG_COMPARE_LIMIT = 250  # GitHub's compare endpoint lists at most 250 commits.


class LaneRejected(ValueError):
    """The lane run finished but its result cannot be published; report the run as ERROR."""


ROLLOVER_MARK = "\n\n## The instruction the stopped run was working on\n\n"


class WorkersLimited(RuntimeError):
    """Every worker a lane could move to is at its usage limit, or (stays) the lane is a Cursor tag lane that waits for
    Cursor. Nothing was sent; try again after `until`."""

    def __init__(self, until, stays=False):
        super().__init__(("Cursor's GitHub app is at its usage limit until " if stays
                          else "Every lane worker is at its usage limit until ") + until)
        self.until, self.stays = until, stays


_UNITS = {"second": 1, "sec": 1, "s": 1, "minute": 60, "min": 60, "m": 60, "hour": 3600, "hr": 3600, "h": 3600,
          "day": 86400, "d": 86400}


def limit_reset(text, retry_after=None, clock=None):
    """When a worker's limit message says it resets, as a UTC datetime, or None when it gives no time.

    Reads a Retry-After value, an ISO time, a Unix time (Claude Code ends its limit line with |epoch), or a
    relative "in 2 hours 30 minutes" / "try again in 45m". A time in the past or more than 40 days away is ignored."""
    clock = clock or dt.datetime.now(dt.timezone.utc)
    found = []
    if isinstance(retry_after, (int, float)) and not isinstance(retry_after, bool) and retry_after > 0:
        found.append(clock + dt.timedelta(seconds=retry_after))
    text = str(text or "")
    # A bare number after "retry after" is Retry-After seconds; one with a unit ("retry after 30 minutes") is read
    # with the relative times below.
    for match in re.finditer(r"retry[- ]after:?\s*(\d{1,7})\b(?!\s*(?:days?|d|hours?|hrs?|h|minutes?|mins?|m|seconds?|secs?|s)\b)", text, re.I):
        found.append(clock + dt.timedelta(seconds=int(match.group(1))))
    for match in re.finditer(r"\b(\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?(?:Z|[+-]\d{2}:?\d{2})?)", text):
        stamp = parse_time(match.group(1).replace(" ", "T"))
        if stamp:
            found.append(stamp)
    for match in re.finditer(r"(?:\||reset[s]?(?: at)?\s+)(1[6-9]\d{8})\b", text, re.I):
        found.append(dt.datetime.fromtimestamp(int(match.group(1)), dt.timezone.utc))
    for match in re.finditer(r"\b(?:in|after)\s+((?:\d+\s*(?:days?|d|hours?|hrs?|h|minutes?|mins?|m|seconds?|secs?|s)\b[\s,and]*)+)",
                             text, re.I):
        total = 0
        for amount, unit in re.findall(r"(\d+)\s*([a-z]+)", match.group(1), re.I):
            unit = unit.lower()
            unit = unit[:-1] if unit.endswith("s") and unit[:-1] in _UNITS else unit
            total += int(amount) * _UNITS.get(unit, 0)
        if total:
            found.append(clock + dt.timedelta(seconds=total))
    found = [f for f in found if clock < f <= clock + dt.timedelta(days=40)]
    return max(found) if found else None


class ActionsRemote(Remote):
    """Implementation lanes in GitHub Actions, behind the Cursor-shaped interface.

    Each lane records its worker at creation: "cursor" runs Cursor's CLI on the plan's cursor_model and the
    repository's Cursor key (worker_backend "cursor", billed to the Cursor subscription), "claude" runs Claude
    Code on the Max sign-in secret (worker_backend "claude-actions"). A lane keeps its worker until it finishes.
    With new_on_cursor (worker_backend "cursor-cloud"), new assignments launch as Cursor Cloud Agents instead,
    and every agent not in the lane registry runs on Cursor; lanes launched before that finish on Actions.

    The controller keeps calling cursor()/agent()/run(); this class answers them from a durable lane
    registry and the Lane agent workflow. A lane job holds a read-only token and returns a git bundle;
    this control process verifies the bundle and pushes it as the repository owner, without force, so
    protected CI and the review gate run on every revision. Nothing here builds or runs candidate code.
    """

    push_url = "https://github.com/" + REPO + ".git"  # Owner credentials via gh's git credential helper.

    def __init__(self, state_dir, repo_dir, dry=False, new_on_cursor=False, worker="claude", model=None, base="main",
                 shares=None, codex_model=None, models=None, rollover=None, limit_retry=None, worker_retry=None,
                 lane_limits=None, shared_dir=None, free_first=False):
        shares = dict(shares or {worker: 1})
        for name, weight in shares.items():
            if name not in WORKERS:
                raise ValueError("Unknown lane worker: " + str(name))
            if isinstance(weight, bool) or not isinstance(weight, int) or weight < 1:
                raise ValueError("Lane worker share must be a whole number of at least 1: " + str(name))
        if worker not in shares:
            raise ValueError("The primary lane worker needs a share: " + str(worker))
        # worker_rollover: the order lanes move through when a worker reports its usage limit. A GitHub lane moves only
        # to the GitHub-lane workers in it; a Cursor tag lane never moves, and nothing moves onto one.
        rollover = list(rollover or [])
        if len(set(rollover)) != len(rollover) or any(name not in WORKERS for name in rollover):
            raise ValueError("worker_rollover must list known lane workers once each: " + str(rollover))
        used = set(shares) | set(rollover)
        self.free_first = free_first
        if free_first and (not used <= FREE_FIRST_WORKERS or "cheaper-paid" in shares):
            raise ValueError("Free-first plans allow paid DeepSeek only as rollover, never as a share")
        if "cursor" in used and not re.fullmatch(LANE_MODEL_PATTERN, model or ""):
            raise ValueError("Cursor lanes need a valid cursor_model")
        if "codex" in used and not re.fullmatch(LANE_MODEL_PATTERN, codex_model or ""):
            raise ValueError("Codex lanes need a valid codex_model")
        self.models = {}
        for name, setting in OPENCODE_WORKERS.items():
            if name not in used:
                continue
            listed = (models or {}).get(name)
            if (not isinstance(listed, list) or not listed or len(listed) > OPENCODE_MODEL_LIMIT
                    or not all(isinstance(m, str) and re.fullmatch(LANE_MODEL_PATTERN, m) for m in listed)
                    or len(set(listed)) != len(listed)):
                raise ValueError(name.capitalize() + " lanes need " + setting + ": 1 to " + str(OPENCODE_MODEL_LIMIT)
                                 + " model IDs, in the order to try them")
            self.models[name] = list(listed)
        self.new_on_cursor = new_on_cursor
        self.base = base_branch({"base_branch": base})
        self.worker, self.model = worker, (model if "cursor" in used else None)
        self.codex_model = codex_model if "codex" in used else None
        self.shares = shares
        self.rollover = rollover
        self.limit_retry = limit_retry or DEFAULT_LIMIT_RETRY
        # Per worker: how long a limit with no reset time holds (OpenRouter's free models allow 20 requests a minute,
        # so a 429 there means wait a minute, not an hour), and how many lanes it may run at once.
        self.worker_retry, self.lane_limits = {}, {}
        for setting, given, target in (("worker_limit_retry", worker_retry, self.worker_retry),
                                       ("worker_lane_limits", lane_limits, self.lane_limits)):
            for name, value in (given or {}).items():
                if name not in WORKERS or isinstance(value, bool) or not isinstance(value, int) or value < 1:
                    raise ValueError(setting + " takes known lane workers with whole numbers of at least 1: " + str(name))
                target[name] = value
        self.registry_path = Path(state_dir) / "lane-agents.json"
        # Worker limits and lane caps are about provider accounts, which the main and batch2 controllers share: limits
        # live in SHARED_DIR (the folder holding both state folders), and a cap counts the lanes of both registries.
        self.shared_dir = Path(shared_dir or state_dir)
        self.limits_path = self.shared_dir / "worker-limits.json"
        self.work_dir = Path(state_dir)
        self.repo_dir = Path(repo_dir)
        self.dry = dry

    def worker_model(self, worker):
        # What the Lane agent workflow's model input carries for WORKER: one model, or OpenCode's ordered list.
        if worker in OPENCODE_WORKERS:
            return ",".join(self.models[worker])
        return {"cursor": self.model, "codex": self.codex_model}.get(worker)

    # Usage limits. A worker that reports its limit is taken out of new assignments and of every lane's next run
    # until its reset time, or until limit_retry later when it gave none. worker-limits.json keeps that across ticks.

    def limits(self):
        return json.loads(self.limits_path.read_text()) if self.limits_path.exists() else {}

    def limited(self, worker, clock=None):
        if not self.rollover:
            return None  # A plan without worker_rollover keeps the old behavior: no worker is ever held back.
        record = self.limits().get(worker)
        until = parse_time((record or {}).get("until"))
        return record if until and until > (clock or dt.datetime.now(dt.timezone.utc)) else None

    def mark_limited(self, worker, text, retry_after=None, source=""):
        clock = dt.datetime.now(dt.timezone.utc)
        reset = limit_reset(text, retry_after, clock)
        retry = dt.timedelta(minutes=self.worker_retry[worker]) if worker in self.worker_retry else self.limit_retry
        record = {"since": clock.isoformat(), "until": (reset or clock + retry).isoformat(),
                  "reset_given": bool(reset), "detail": " ".join(str(text or "").split())[:300], "source": source}
        if not self.dry:
            limits = self.limits()
            kept = limits.get(worker)
            if kept and (parse_time(kept.get("until")) or clock) > parse_time(record["until"]):
                return kept  # Another lane already reported a later reset; a shorter guess must not cut it short.
            limits[worker] = record
            atomic(self.limits_path, limits)
        return record

    def worker_status(self, clock=None):
        # For status.json and --workers: every worker in the plan, whether it can take work, and until when not.
        clock = clock or dt.datetime.now(dt.timezone.utc)
        status = {}
        for name in list(self.shares) + [w for w in self.rollover if w not in self.shares]:
            limit = self.limited(name, clock)
            status[name] = {"name": WORKER_NAMES.get(name, name), "share": self.shares.get(name, 0),
                            "rollover_position": self.rollover.index(name) + 1 if name in self.rollover else None,
                            "model": self.worker_model(name), "available": not limit and not self.full(name, self.load())}
            if limit:
                status[name].update(limited_until=limit["until"], reset_given=limit.get("reset_given", False),
                                    limit_detail=limit.get("detail", ""))
        return status

    def soonest_reset(self):
        clock = dt.datetime.now(dt.timezone.utc)
        times = [parse_time(r.get("until")) for r in self.limits().values()]
        return min((t for t in times if t and t > clock), default=clock).isoformat()

    def full(self, worker, registry):
        # The worker already runs as many lanes as worker_lane_limits allows: a lane whose newest run has not
        # finished (published) or been refused.
        cap = self.lane_limits.get(worker)
        if not cap:
            return False
        lanes = dict(registry or {})
        for path in sorted(self.shared_dir.glob(".build-state*/lane-agents.json")):
            if path.resolve() != self.registry_path.resolve():
                try:
                    lanes.update({path.parent.name + ":" + k: v for k, v in json.loads(path.read_text()).items()})
                except (OSError, ValueError):
                    return True  # Another controller's lanes can't be read: assume the slot is taken.
        running = [a for a in lanes.values() if a.get("worker") == worker and not a.get("retired")
                   and a.get("runs") and not any(a["runs"][-1].get(end) for end in ("published", "refused", "rejected",
                                                                                     "lost", "stopped"))]
        return len(running) >= cap

    def next_worker(self, current, clock=None, registry=None):
        # The first GitHub-lane worker after CURRENT in the rollover order that is not at its limit or full, wrapping
        # around; None when there is none.
        order = [w for w in self.rollover if w != TAG_WORKER]
        if not order:
            return None
        start = self.rollover.index(current) + 1 if current in self.rollover else 0
        ranked = [w for w in self.rollover[start:] + self.rollover[:start] if w in order and w != current]
        if self.free_first:
            ranked.sort(key=lambda w: w == "cheaper-paid")
        return next((w for w in ranked if not self.limited(w, clock) and not self.full(w, registry)), None)

    def load(self):
        return json.loads(self.registry_path.read_text()) if self.registry_path.exists() else {}

    def store(self, registry):
        if not self.dry:
            atomic(self.registry_path, registry)

    def git(self, *args, timeout=120):
        proc = subprocess.run(["git", "-C", str(self.repo_dir)] + list(args), capture_output=True, timeout=timeout)
        if proc.returncode:
            raise RuntimeError("git " + args[0] + " failed: " + proc.stderr.decode(errors="replace")[-1200:])
        return proc.stdout.decode().strip()

    @staticmethod
    def missing(path, reason):
        return urllib.error.HTTPError("lane:" + path, 404, reason, {}, None)

    def legacy(self, agent_id):
        # Any agent outside the lane registry is a Cursor agent and stays on Cursor until it finishes.
        return agent_id not in self.load() and (self.new_on_cursor or bool(os.environ.get("CURSOR_API_KEY")))

    def cursor(self, method, path, body=None):
        parts = path.strip("/").split("/")
        if method == "POST" and parts == ["agents"]:
            return Remote.cursor(self, method, path, body) if self.new_on_cursor else self.create(body)
        if len(parts) >= 2 and parts[0] == "agents" and self.legacy(parts[1]):
            return Remote.cursor(self, method, path, body)
        if method == "GET" and len(parts) == 2 and parts[0] == "agents":
            agent = self.load().get(parts[1])
            if not agent:
                raise self.missing(path, "lane agent unknown")
            if not agent["runs"]:
                # Its first dispatch was refused and nothing was sent: to the controller it does not exist yet, so
                # the launch is retried, and create() resends on the worker, branch and pull request kept here.
                raise self.missing(path, "lane agent unsent")
            return {"id": parts[1], "status": "ACTIVE", "repos": [{"url": "https://github.com/" + REPO}],
                    "latestRunId": agent["runs"][-1]["id"]}
        if method == "POST" and len(parts) == 3 and parts[0] == "agents" and parts[2] == "runs":
            registry = self.load()
            if parts[1] not in registry:
                raise self.missing(path, "lane agent unknown")
            prompt = body["prompt"]["text"]
            agent = registry[parts[1]]
            if agent.get("worker") == TAG_WORKER:
                # Tag lanes link their assignment comment and resend it if deleted. The correction
                # includes the current approved scope, which takes precedence over that launch record.
                prompt = ("Your original assignment follows, then the controller's new instruction for the same "
                          "assignment, branch and pull request.\n\n## Original assignment\n\n" + agent["assignment"]
                          + "\n\n## New instruction\n\n" + prompt)
            return {"run": {"id": self.dispatch(registry, parts[1], prompt)}}
        raise ValueError("Unsupported lane control request: " + method + " " + path)

    def pick(self, registry):
        # New lanes split across the plan's workers by weight: the worker furthest below its share goes next,
        # ties to the first listed. Only lanes started under shares count, so older lanes do not skew the split.
        # A worker at its usage limit takes no new lane: its share goes to the next free worker after it in the
        # rollover order (Cursor, then DeepSeek, say), and when none is free, nothing launches until the soonest reset.
        clock = dt.datetime.now(dt.timezone.utc)
        open_shares = {}
        for name, weight in self.shares.items():
            if self.limited(name, clock) or self.full(name, registry):
                at = self.rollover.index(name) + 1 if name in self.rollover else 0
                order = self.rollover[at:] + self.rollover[:at]  # Wraps, as next_worker does.
                if self.free_first:
                    order = sorted(order, key=lambda w: w == "cheaper-paid")
                name = next((w for w in order if w != name and not self.limited(w, clock)
                             and not self.full(w, registry)), None)
                if name is None:
                    continue
            open_shares[name] = open_shares.get(name, 0) + weight
        if not open_shares:
            raise WorkersLimited(self.soonest_reset())
        if len(open_shares) == 1:
            return next(iter(open_shares))
        counts = {name: 0 for name in open_shares}
        for agent in registry.values():
            if agent.get("shared") and not agent.get("retired") and agent.get("worker") in counts:
                counts[agent["worker"]] += 1
        names = list(open_shares)
        return min(names, key=lambda name: (counts[name] / open_shares[name], names.index(name)))

    def create(self, body):
        agent_id = body["agentId"]
        registry = self.load()
        kept = registry.get(agent_id)
        if kept is not None and not kept["runs"] and not kept.get("retired") and kept["task"] == body["name"].removeprefix("Togavsu "):
            # Its first dispatch was refused, so nothing was sent: resend on the worker, branch and pull request it
            # already has, with the assignment as it reads now (the operator may have shortened it).
            kept["assignment"] = body["prompt"]["text"]
            self.store(registry)
            return {"agent": {"id": agent_id}, "run": {"id": self.dispatch(registry, agent_id, kept["assignment"])}}
        if kept is not None:
            # Same contract as Cursor: a conflicting create is verified by GET, never re-sent.
            raise urllib.error.HTTPError("lane:/agents", 409, "lane agent exists", {}, None)
        if not re.fullmatch(r"bc-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}", agent_id):
            raise ValueError("Lane agent ID is malformed")
        task = body["name"].removeprefix("Togavsu ")
        if not re.fullmatch(r"[a-z0-9][a-z0-9-]{0,40}", task):
            raise ValueError("Lane task ID is malformed")
        starting = body["repos"][0]["startingRef"]
        if not re.fullmatch(r"[0-9a-f]{40}", starting):
            raise ValueError("Lane starting revision is malformed")
        worker = self.pick(registry)
        prefix = "cursor/togavsu-" if worker == TAG_WORKER else "claude/togavsu-"
        registry[agent_id] = {"task": task, "branch": prefix + task + "-" + agent_id[3:11],
            "starting_sha": starting, "assignment": body["prompt"]["text"], "created_at": now(), "runs": [],
            "worker": worker}
        if len(self.shares) > 1:
            registry[agent_id]["shared"] = True
        if worker in ("cursor", "codex") or worker in OPENCODE_WORKERS:
            registry[agent_id]["model"] = self.worker_model(worker)
        self.store(registry)  # Saved before dispatch, so a refused first dispatch still leaves a lane --rehome can retire.
        run_id = self.dispatch(registry, agent_id, body["prompt"]["text"])
        return {"agent": {"id": agent_id}, "run": {"id": run_id}}

    def check_paths(self, base, ref):
        # Pushing with owner credentials runs the branch's workflow files with repository secrets and any token
        # scope they request, before the controller's later protected-file halt sees the PR. So lane commits may
        # not touch .github/ at all, control files, links or submodules. CI changes go through a control PR.
        # -z: paths arrive verbatim, never C-quoted, so a quoted name cannot slip past a prefix check.
        raw = subprocess.run(["git", "-C", str(self.repo_dir), "log", "--format=", "--raw", "-z", "-m", "--no-renames",
                              "--no-abbrev", base + ".." + ref], capture_output=True, timeout=120)
        if raw.returncode:
            raise RuntimeError("git log failed: " + raw.stderr.decode(errors="replace")[-1200:])
        fields = raw.stdout.split(b"\0")
        if fields and fields[-1] == b"":
            fields.pop()
        if len(fields) % 2:
            raise LaneRejected("Lane change list is malformed")
        for meta, name in zip(fields[0::2], fields[1::2]):
            meta = meta.strip(b"\n").decode("ascii", "replace")
            path = name.decode("utf-8", "surrogateescape")
            if not meta.startswith(":") or not path:
                raise LaneRejected("Lane change list is malformed")
            modes = meta.lstrip(":").split()[:2]
            if any(m in {"120000", "160000"} for m in modes):
                raise LaneRejected("Lane commits add a symlink or submodule: " + path)
            if path in PROTECTED or path.startswith(("deploy/controller/", ".cursor/", ".git/")) or path == ".gitmodules":
                raise LaneRejected("Lane commits change a protected control-plane file: " + path)
            if path.startswith(".github/"):
                raise LaneRejected("Lane commits change a GitHub workflow or setting file; propose it in the PR instead: " + path)

    def branch_head(self, branch):
        try:
            return self.gh("git/ref/heads/" + urllib.parse.quote(branch, safe="/"))["object"]["sha"]
        except RuntimeError as error:
            if "HTTP 404" in str(error):
                return None
            raise

    def reroute(self, registry, agent_id):
        # A lane whose worker is at its usage limit moves to the next worker in the rollover order before its next
        # run, keeping its branch, pull request and commits. Raises WorkersLimited, before anything is recorded or
        # sent, when no worker it could move to is free.
        agent = registry[agent_id]
        current = agent.get("worker", "claude")  # Lanes from before the field ran Claude.
        if self.free_first and current not in FREE_FIRST_WORKERS:
            raise DispatchRefused("Legacy worker remains held; owner disposition required", halt=True)
        if not self.limited(current):
            if self.full(current, {k: v for k, v in registry.items() if k != agent_id}):
                # Another lane holds the worker's only slot (OpenRouter's one lane, say): wait a minute for it.
                raise WorkersLimited((dt.datetime.now(dt.timezone.utc) + dt.timedelta(minutes=1)).isoformat())
            return None
        if current == TAG_WORKER:
            # A Cursor tag lane never moves: Cursor's app can still push to its branch (a late agent, a retried tag),
            # and no other worker can tell those commits from its own. It waits for Cursor's reset on its branch,
            # while new assignments go to the next free worker in the rollover order.
            if self.tag_unanswered(agent):
                return None  # A tag still in play keeps the lane where it is; tag_dispatch reports it.
            raise WorkersLimited(self.limits().get(TAG_WORKER, {}).get("until") or self.soonest_reset(), stays=True)
        target = self.next_worker(current, registry=registry)
        if target is None:
            raise WorkersLimited(self.soonest_reset())
        head = None
        undo = {"worker": agent.get("worker"), "model": agent.get("model")}
        agent.setdefault("rollovers", []).append({"from": current, "to": target, "time": now(),
                                                  "limit": self.limits().get(current, {}), "undo": undo})
        agent["worker"], agent["model"] = target, self.worker_model(target)
        if agent["model"] is None:
            agent.pop("model")
        self.store(registry)
        return {"head": head}

    def unroute(self, registry, agent_id):
        # A handoff whose first dispatch GitHub refused sent nothing: put the lane back on its worker, so the next
        # observation and retry follow the run that really exists.
        agent = registry[agent_id]
        move = agent["rollovers"].pop()
        for key, value in move["undo"].items():
            if value is None:
                agent.pop(key, None)
            else:
                agent[key] = value
        if not agent["rollovers"]:
            agent.pop("rollovers")
        self.store(registry)

    def run_prompt(self, agent_id, run_id):
        # The instruction a run was sent, as kept with it; None for runs from before it was kept.
        entry = next((r for r in self.load().get(agent_id, {}).get("runs", []) if r["id"] == run_id), None)
        try:
            return zlib.decompress(base64.b64decode(entry["prompt_z"])).decode() if entry and entry.get("prompt_z") else None
        except (ValueError, zlib.error):
            return None

    def dispatch(self, registry, agent_id, prompt):
        runs = len(registry[agent_id]["runs"])
        moved = self.reroute(registry, agent_id)
        try:
            return self.dispatch_on(registry, agent_id, prompt, (moved or {}).get("head"))
        except Exception as error:
            # Nothing recorded means nothing was sent (a refusal, or a failed branch read before the run was saved):
            # the lane goes back on its worker, and the controller retries rather than holding an uncertain delivery.
            # A recorded run may have been sent, so it stays where it went.
            if moved is None or len(registry[agent_id]["runs"]) != runs:
                raise
            self.unroute(registry, agent_id)
            if isinstance(error, (DispatchRefused, WorkersLimited)):
                raise
            raise DispatchRefused("Handoff to another worker failed before anything was sent: " + str(error)[-200:]) from error

    def dispatch_on(self, registry, agent_id, prompt, checked_head=None):
        agent = registry[agent_id]
        if self.free_first and agent.get("worker") not in FREE_FIRST_WORKERS:
            raise DispatchRefused("Legacy worker remains held; owner disposition required", halt=True)
        if agent.get("worker") == TAG_WORKER:
            return self.tag_dispatch(registry, agent_id, prompt)
        packed = base64.b64encode(zlib.compress(prompt.encode(), 9)).decode()
        if len(packed) > LANE_PROMPT_LIMIT:
            # Checked before any run is recorded or dispatched: a known refusal, not an uncertain delivery.
            raise DispatchRefused("Lane prompt exceeds the workflow dispatch limit, nothing was sent; shorten the "
                                  "instruction", halt=True)
        base = checked_head or self.branch_head(agent["branch"]) or agent["starting_sha"]
        run_id = "run-" + str(uuid.uuid4())
        # Persist before the non-idempotent POST: a lost response leaves a findable run ID. The instruction is kept
        # with the run, so a worker that takes over after a limit gets the instruction the run was working on.
        agent["runs"].append({"id": run_id, "base": base, "dispatched_at": now(), "state": "dispatching",
                              "worker": agent.get("worker", "claude"), "prompt_z": packed})
        self.store(registry)
        inputs = {"agent_id": agent_id, "run_id": run_id, "task": agent["task"], "branch": agent["branch"],
                  "base": base, "prompt_z": packed}
        if agent.get("worker") in ("cursor", "codex") or agent.get("worker") in OPENCODE_WORKERS:
            inputs.update(worker=agent["worker"], model=agent["model"])  # Lanes from before the field run Claude.
        elif agent.get("rollovers"):
            inputs.update(worker="claude")  # Moved onto Claude: say so, since the workflow's default is not a record.
        try:
            self.gh("actions/workflows/" + Path(LANE_WORKFLOW).name + "/dispatches", "POST", {"ref": "main", "inputs": inputs})
        except DispatchRefused:
            raise
        except RuntimeError as error:
            if not re.search(r"HTTP 4\d\d", str(error)):
                raise  # Ambiguous: the run may exist; run() finds it or reports it lost after the grace period.
            self.drop_refused_run(registry, agent_id)
            raise DispatchRefused(str(error)) from error
        agent["runs"][-1]["state"] = "dispatched"
        self.store(registry)
        return run_id

    def drop_refused_run(self, registry, agent_id):
        # GitHub refused the dispatch, so nothing was sent: the run never existed. Dropping it keeps the agent's
        # latest run the one that really ran, so the controller retries the same instruction rather than treating
        # the refusal as an interrupted run. An agent left with no run is kept, unsent, so the retried launch with the
        # same agent ID resends on the same worker, branch and pull request instead of picking a worker again.
        registry[agent_id]["runs"].pop()
        self.store(registry)

    def find_github_run(self, entry):
        since = entry["dispatched_at"][:10]
        runs, page = [], 1
        while page <= 5:
            rows = self.gh("actions/workflows/" + Path(LANE_WORKFLOW).name + "/runs?event=workflow_dispatch&per_page=100"
                "&created=%3E%3D" + since + "&page=" + str(page)).get("workflow_runs", [])
            runs += [r for r in rows if r.get("display_title") == "Lane " + entry["id"]]
            if len(rows) < 100:
                break
            page += 1
        if len(runs) > 1:
            raise ObservationError("More than one workflow run claims lane run " + entry["id"])
        return runs[0] if runs else None

    def run(self, record, run_id):
        if self.legacy(record["agent_id"]):
            return Remote.run(self, record, run_id)
        registry = self.load()
        agent = registry.get(record["agent_id"])
        entry = next((r for r in (agent or {}).get("runs", []) if r["id"] == run_id), None)
        if not entry:
            raise self.missing("/agents/" + record["agent_id"] + "/runs/" + run_id, "lane run unknown")
        if (entry.get("worker") or agent.get("worker")) == TAG_WORKER:
            return self.tag_run(registry, agent, entry)
        if entry.get("github_run_id"):
            github = self.gh("actions/runs/" + str(entry["github_run_id"]))
        else:
            github = self.find_github_run(entry)
            if github:
                entry["github_run_id"] = github["id"]
                self.store(registry)
        if github and (github.get("path") != LANE_WORKFLOW or github.get("event") != "workflow_dispatch"
                or github.get("head_branch") != "main" or github.get("display_title") != "Lane " + run_id):
            raise ObservationError("Workflow run does not belong to the protected Lane agent workflow")
        if not github and (entry.get("state") == "dispatch_failed" or entry.get("lost") or
                (parse_time(entry["dispatched_at"]) or dt.datetime.now(dt.timezone.utc))
                < dt.datetime.now(dt.timezone.utc) - LANE_DISPATCH_GRACE):
            if not entry.get("lost") and not self.dry:
                entry["lost"] = now()  # GitHub never created the run; report it rather than wait forever.
                self.store(registry)
            status = "ERROR"
        elif not github or github.get("status") in LANE_QUEUED:
            status = "CREATING"
        elif github.get("status") != "completed":
            status = "RUNNING"
        else:
            status = LANE_OUTCOME.get(github.get("conclusion"), "ERROR")
            if not entry.get("published") and not entry.get("rejected"):
                if self.dry:
                    status = "RUNNING"  # A dry run never pushes, so the result is not yet published.
                else:
                    try:
                        entry["published"] = self.publish(record["agent_id"], agent, entry, github)
                    except LaneRejected as error:
                        entry["rejected"] = {"reason": str(error)[:600], "time": now()}
                    self.store(registry)
            if entry.get("rejected"):
                status = "ERROR"
        branch = {"branch": agent["branch"], "repoUrl": "https://github.com/" + REPO}
        if agent.get("pr_url"):
            branch["prUrl"] = agent["pr_url"]
        snapshot = {"status": status, "run_id": run_id, "git": {"branches": [branch]},
                    "updated_at": (github or {}).get("updated_at"), "created_at": entry["dispatched_at"]}
        return self.limit_snapshot(registry, agent, entry, snapshot)

    def limit_snapshot(self, registry, agent, entry, snapshot):
        # A run that ended on its worker's usage limit marks that worker limited (once) and tells the controller,
        # which moves the lane to the next worker in the rollover order.
        if entry.get("limit") and snapshot["status"] in TERMINAL and self.rollover:
            worker = entry.get("worker") or agent.get("worker", "claude")
            if not entry.get("limit_marked") and not self.dry:
                entry["limit_marked"] = dict(self.mark_limited(worker, entry["limit"]["text"],
                                             entry["limit"].get("retry_after"), "run " + entry["id"]), worker=worker)
                self.store(registry)
            marked = entry.get("limit_marked") or {}
            snapshot["limit"] = {"worker": marked.get("worker", worker), "until": marked.get("until"),
                                 "reset_given": marked.get("reset_given", False), "detail": marked.get("detail", "")}
        return snapshot

    def publish(self, agent_id, agent, entry, github):
        artifacts = self.gh("actions/runs/" + str(github["id"]) + "/artifacts?per_page=100")["artifacts"]
        found = [a for a in artifacts if a["name"] == "lane-" + entry["id"] and not a["expired"]]
        if len(found) != 1:
            if github.get("conclusion") != "success":
                return {"head": None, "time": now(), "note": "no result artifact"}
            raise LaneRejected("Lane result artifact missing")
        if found[0].get("size_in_bytes", 0) > LANE_ARTIFACT_LIMIT:
            raise LaneRejected("Lane result artifact is oversized")
        blob = self.gh("actions/artifacts/" + str(found[0]["id"]) + "/zip", binary=True)
        with zipfile.ZipFile(io.BytesIO(blob)) as archive:
            names = {Path(i.filename).name: i for i in archive.infolist()}
            if "lane-result.json" not in names or names["lane-result.json"].file_size > 2_000_000:
                raise LaneRejected("Lane result is missing or oversized")
            result = json.loads(archive.read(names["lane-result.json"]))
            bundle = archive.read(names["lane.bundle"]) if "lane.bundle" in names else None
        expected = {"agent_id": agent_id, "run_id": entry["id"], "task": agent["task"], "branch": agent["branch"], "base": entry["base"]}
        for key, value in expected.items():
            if result.get(key) != value:
                raise LaneRejected("Lane result " + key + " does not match the dispatched run")
        limit = result.get("limit")
        if isinstance(limit, dict) and LIMIT_TEXT.search(str(limit.get("text") or "")) and not self.dry:
            # The worker stopped on its usage limit. Kept even if the result is rejected below, so the lane still
            # moves on; the text is the worker's own error output, already scanned for credentials by the workflow.
            retry = limit.get("retry_after")
            entry["limit"] = {"text": str(limit.get("text"))[:2000],
                              "retry_after": retry if isinstance(retry, int) and not isinstance(retry, bool) else None}
        head = result.get("head")
        if not isinstance(head, str) or not re.fullmatch(r"[0-9a-f]{40}", head):
            raise LaneRejected("Lane result head is malformed")
        published = {"head": head, "time": now()}
        if head != entry["base"]:
            if bundle is None:
                raise LaneRejected("Lane reported new commits without a bundle")
            current = self.branch_head(agent["branch"])
        if head != entry["base"] and current != head:  # Equal only when an earlier attempt already pushed.
            if current not in {None, entry["base"]} or (current is None and entry["base"] != agent["starting_sha"]):
                raise LaneRejected("Branch moved during the lane run; its result would not fast-forward")
            path = self.work_dir / (".lane-" + entry["id"] + ".bundle")
            ref = "refs/lane-import/" + entry["id"]
            try:
                path.write_bytes(bundle)
                # The base is often a squash merge made through the API, absent from this checkout.
                self.git("fetch", "--no-tags", "--quiet", self.push_url, entry["base"], timeout=300)
                self.git("bundle", "verify", str(path))
                self.git("fetch", "--no-tags", "--quiet", str(path), "refs/heads/lane:" + ref)
                if self.git("rev-parse", ref) != head:
                    raise LaneRejected("Lane bundle head does not match its result")
                proc = subprocess.run(["git", "-C", str(self.repo_dir), "merge-base", "--is-ancestor", entry["base"], head],
                                      capture_output=True, timeout=60)
                if proc.returncode:
                    raise LaneRejected("Lane commits do not descend from the dispatched base")
                self.check_paths(entry["base"], ref)
                self.git("push", "--quiet", self.push_url, ref + ":refs/heads/" + agent["branch"], timeout=300)
            finally:
                path.unlink(missing_ok=True)
                subprocess.run(["git", "-C", str(self.repo_dir), "update-ref", "-d", ref], capture_output=True, timeout=60)
        title = str(result.get("pr_title") or "").strip()[:200] or "Togavsu " + agent["task"]
        body = str(result.get("pr_body") or "")[:60_000]
        if self.branch_head(agent["branch"]) is None:
            return dict(published, note="no commits; no branch")
        if not agent.get("pr"):
            prs = self.gh("pulls?state=all&head=CharitonMedia:" + urllib.parse.quote(agent["branch"], safe=""))
            pr = prs[0] if len(prs) == 1 else self.gh("pulls", "POST", {"title": title, "head": agent["branch"],
                "base": self.base, "body": body, "draft": False})
            agent["pr"], agent["pr_url"] = pr["number"], pr["html_url"]
        elif body.strip():
            pull = self.gh("pulls/" + str(agent["pr"]))
            if pull.get("body") != body and pull.get("state") == "open":
                self.gh("pulls/" + str(agent["pr"]), "PATCH", {"body": body})
        return published


    # Cursor's GitHub app works on a pull request it is tagged on, as Patrick's linked Cursor account, so these
    # lanes need no Cursor key and no lane workflow. The controller opens a draft pull request on an empty commit,
    # tags Cursor with the assignment, and reads Cursor's replies to follow the run. Cursor pushes to the branch
    # itself, so the bundle checks above cannot screen its commits; the controller's protected-file halt still
    # stops the assignment before review or merge.

    def tag_open(self, agent):
        # Idempotent: a branch or pull request left by an earlier, interrupted attempt is reused.
        if self.branch_head(agent["branch"]) is None:
            start = self.gh("git/commits/" + agent["starting_sha"])
            commit = self.gh("git/commits", "POST", {"message": "Start Togavsu " + agent["task"] + " for Cursor\n\n"
                "Empty commit so the assignment has a pull request to tag Cursor on.",
                "tree": start["tree"]["sha"], "parents": [agent["starting_sha"]]})
            agent["start_commit"] = commit["sha"]  # The only base a first tag may take; see tag_start_ok.
            self.gh("git/refs", "POST", {"ref": "refs/heads/" + agent["branch"], "sha": commit["sha"]})
        prs = self.gh("pulls?state=all&head=CharitonMedia:" + urllib.parse.quote(agent["branch"], safe=""))
        if len(prs) > 1:
            raise ObservationError("More than one pull request uses lane branch " + agent["branch"])
        pr = prs[0] if prs else self.gh("pulls", "POST", {"title": "Togavsu " + agent["task"], "head": agent["branch"],
            "base": self.base, "draft": True, "body": "Togavsu assignment " + agent["task"] + ", built by Cursor. "
            "The assignment is in the controller's @cursor comment below."})
        agent["pr"], agent["pr_url"] = pr["number"], pr["html_url"]

    def tag_start_ok(self, agent, head):
        # Until a run is published nothing on the branch has passed a request ID check, so a first tag (or a retry
        # after a refusal) may only start from the controller's own empty start commit: the starting revision's
        # tree on the starting revision alone. Any other tip would carry unchecked commits into the run's base.
        if agent.get("start_commit"):
            return head == agent["start_commit"]
        commit, start = self.gh("git/commits/" + head), self.gh("git/commits/" + agent["starting_sha"])
        if [p.get("sha") for p in commit.get("parents", [])] != [agent["starting_sha"]] \
                or commit["tree"]["sha"] != start["tree"]["sha"]:
            return False
        agent["start_commit"] = head  # A branch left by an interrupted launch: its start commit, checked once.
        return True

    @staticmethod
    def tag_unanswered(agent, before=None):
        # The one test of whether an earlier tag may still be in play: any tag that may have been posted, found or
        # not, whose run the controller has not seen finish. That covers a tag Cursor never answered, whose late
        # answer could pass for a new tag's, and an answered run whose acknowledgement went missing, whose agent
        # may still be writing to the branch. While one is in play no later tag is posted.
        runs = agent["runs"] if before is None else agent["runs"][:agent["runs"].index(before)]
        return [r for r in runs if (r.get("comment_id") or r.get("tag_posted"))
                and not r.get("published") and not r.get("refused")]

    def tag_dispatch(self, registry, agent_id, prompt):
        agent = registry[agent_id]
        run_id = "run-" + str(uuid.uuid4())
        # A tag whose run the controller has not seen finish may still be in play, and a late answer to it would
        # carry its own ID, not this one's; one tag at a time keeps every push on the branch to one request.
        unanswered = [r["id"] for r in self.tag_unanswered(agent)]
        if unanswered:
            raise DispatchRefused("Cursor never answered tag or finished its run " + unanswered[-1] + " on pull request #" + str(agent.get("pr"))
                                  + "; close that pull request, then retire the lane with --rehome", halt=True)
        # A follow-up repeats the whole assignment for the lane workflow; on the pull request it is already in the
        # first tag, so send only the new instruction and keep the comment inside GitHub's limit.
        self.tag_recheck_silent(registry, agent)
        try:
            head = self.tag_branch_check(agent)
        except DispatchRefused as error:
            # A push answering the withdrawn tag fails the branch check: that run holds the lane and keeps its slot.
            # The check's own finding is the evidence; no second read is needed for it.
            if error.pushed:
                self.tag_hold_silent(registry, agent, "Lane branch " + agent["branch"] + " moved after its tag was withdrawn "
                                     "as silent; nothing new was sent")
            self.tag_recheck_silent(registry, agent)
            raise
        self.tag_recheck_silent(registry, agent)  # The last read before the tag goes out.
        lead, split, instruction = prompt.partition("\n\n## New instruction\n\n")
        return self.tag_post(registry, agent_id, prompt, head, run_id, lead, split, instruction)

    def tag_branch_check(self, agent):
        # Before a tag lane takes another instruction: its pull request is open and its branch holds only commits a
        # request ID check covered. Returns the checked head.
        published = next((r for r in reversed(agent["runs"]) if r.get("published")), None)
        try:  # Checked before any run is recorded or posted, so a failure here sends nothing.
            # One read of the branch serves both the check and the next run's base, so a push landing between two
            # reads can't slip into the base unchecked.
            head = self.branch_head(agent["branch"]) if agent.get("pr") else None
            # A tag only goes to an open pull request: one closed since the last tag (a refused first tag kept its
            # draft, say) would take work nobody can merge and hold a worker slot for it.
            closed = agent.get("pr") and self.gh("pulls/" + str(agent["pr"])).get("state") != "open"
            unvalidated = published and self.tag_unvalidated(agent, published, head)
            unstarted = not published and agent.get("pr") and not self.tag_start_ok(agent, head)
        except ObservationError as error:
            raise DispatchRefused(str(error) + "; nothing was sent", halt=True) from error
        except (RuntimeError, subprocess.TimeoutExpired) as error:
            raise DispatchRefused("Could not check lane branch " + agent["branch"] + " before tagging, nothing was sent: "
                                  + str(error)[-200:]) from error
        if closed:
            raise DispatchRefused("Pull request #" + str(agent["pr"]) + " of lane " + agent["branch"] + " is closed, nothing "
                                  "was sent; retire the lane with --rehome", halt=True)
        if unstarted:
            raise DispatchRefused("Lane branch " + agent["branch"] + " has commits no request ID check covered before "
                                  "its first published run; inspect pull request #" + str(agent.get("pr")) + ", close it, "
                                  "then retire the lane with --rehome", halt=True, pushed=True)
        if unvalidated:
            raise DispatchRefused("Lane branch " + agent["branch"] + " has commits pushed after run " + published["id"]
                                  + " was published; inspect pull request #" + str(agent.get("pr")) + ", close it, then "
                                  "retire the lane with --rehome", halt=True, pushed=True)
        return head

    def tag_post(self, registry, agent_id, prompt, head, run_id, lead, split, instruction):
        agent = registry[agent_id]
        full = not (split and lead.startswith("Your original assignment follows"))
        if not full:
            # Only when the tag that carried the whole assignment is still on the pull request: a refused, unsent or
            # deleted one means this tag carries it all again. The newest tag that carried it is the one to link, so a
            # resent assignment replaces a deleted one. Older runs did not mark it, so the first sent counts.
            carrier = next((r for r in reversed(agent["runs"]) if r.get("comment_id") and r.get("full")), None) \
                or next((r for r in agent["runs"] if r.get("comment_id") and "full" not in r), None)
            assignment = None
            if carrier:
                try:  # Checked before any run is recorded or posted, so a failure here sends nothing.
                    assignment = self.gh("issues/comments/" + str(carrier["comment_id"]))
                except subprocess.TimeoutExpired as error:
                    raise DispatchRefused("Timed out reading the assignment tag on pull request #" + str(agent.get("pr"))
                                          + ", nothing was sent") from error
                except RuntimeError as error:
                    if "HTTP 404" not in str(error):
                        raise DispatchRefused("Could not read the assignment tag on pull request #" + str(agent.get("pr"))
                                              + ", nothing was sent: " + str(error)[-200:]) from error
            if assignment and assignment.get("html_url"):
                prompt = ("Your assignment is in the controller's @cursor comment at " + assignment["html_url"]
                          + ". The controller's new instruction for it follows.\n\n" + instruction)
            else:
                full = True
        text = (TAG_PREFIX.format(id=run_id, branch=agent["branch"]) + prompt + TAG_ID_RULE.format(id=run_id)
                + "\n\n<!-- togavsu-lane-run: " + run_id + " -->")
        if len(text) > TAG_COMMENT_LIMIT:
            # Checked before any run is recorded or posted: a known refusal, not an uncertain delivery.
            raise DispatchRefused("Cursor tag exceeds GitHub's comment limit, nothing was sent; shorten the "
                                  "instruction", halt=True)
        # Persist before the non-idempotent POSTs: a lost response leaves a findable run ID and marker.
        agent["runs"].append({"id": run_id, "dispatched_at": now(), "state": "dispatching", "full": full,
                              "worker": TAG_WORKER, "prompt_z": base64.b64encode(zlib.compress(prompt.encode(), 9)).decode()})
        self.store(registry)
        try:
            if not agent.get("pr"):
                self.tag_open(agent)
                self.store(registry)
                head = self.branch_head(agent["branch"])  # The controller's own empty start commit.
                if not self.tag_start_ok(agent, head):
                    self.drop_refused_run(registry, agent_id)
                    raise DispatchRefused("Lane branch " + agent["branch"] + " does not start at the controller's empty "
                                          "start commit; nothing was sent", halt=True)
            agent["runs"][-1]["base"] = head
            self.store(registry)  # The base must survive a lost comment response, or an empty finish looks published.
            agent["runs"][-1]["tag_posted"] = True  # From here the tag may exist, even if its response is lost.
            self.store(registry)
            comment = self.gh("issues/" + str(agent["pr"]) + "/comments", "POST", {"body": text})
        except DispatchRefused:
            raise
        except RuntimeError as error:
            if not re.search(r"HTTP 4\d\d", str(error)):
                raise  # Ambiguous: the comment may exist; run() finds it by its marker or reports it lost.
            self.drop_refused_run(registry, agent_id)
            raise DispatchRefused(str(error)) from error
        agent["runs"][-1].update(state="dispatched", comment_id=comment["id"])
        self.store(registry)
        return run_id

    def tag_comments(self, number):
        comments, page = [], 1
        while page <= 20:
            rows = self.gh("issues/" + str(number) + "/comments?per_page=100&page=" + str(page))
            comments += rows
            if len(rows) < 100:
                return comments
            page += 1
        raise ObservationError("Lane pull request has too many comments to follow")

    @staticmethod
    def tag_stop_message(agent, entry, reason):
        return (reason + " (run " + entry["id"] + ", pull request #" + str(agent.get("pr"))
                + "); close that pull request, then retire the lane with --rehome")

    def tag_stop_note(self, agent, entry, reason):
        # Records the stop on ENTRY without saving, so a caller saves it in the same write as the hold it restores.
        if not entry.get("stopped") and not self.dry:
            entry["stopped"] = {"reason": self.tag_stop_message(agent, entry, reason), "time": now()}

    def tag_stop(self, agent, entry, reason):
        # Raised, never returned as ERROR: the run may still be live, so the controller keeps its worker slot and
        # alerts the operator instead of freeing the slot for another tag. The stop is saved, so a late answer
        # never reopens a run the controller has already stopped; only --rehome clears it.
        message = self.tag_stop_message(agent, entry, reason)
        if not entry.get("stopped") and not self.dry:
            entry["stopped"] = {"reason": message, "time": now()}
            # Saved into the registry as stored now, never a snapshot a caller held: another lane may have
            # dispatched since, and writing an older copy back would erase its run.
            fresh = self.load()
            for run in (r for a in fresh.values() for r in a.get("runs", [])):
                if run.get("id") == entry["id"]:
                    run["stopped"] = entry["stopped"]
            self.store(fresh)
        raise ObservationError(message, self.tag_slots(agent))

    @staticmethod
    def tag_slots(agent):
        # The newest run plus any earlier run held alongside it because Cursor answered it as the newer tag went out.
        return 1 + sum(1 for r in agent.get("runs", [])[:-1] if r.get("held_with") and not r.get("published"))

    def tag_own(self, comments, entry, key, marker):
        # The controller's own comment carrying MARKER, recovered when its POST response was lost.
        record = entry if key == "comment_id" else entry["rerequested"]
        if not record.get("comment_id"):
            found = [c for c in comments if marker in (c.get("body") or "") and c["user"]["login"] == TAG_AUTHOR
                     and (c.get("body") or "").startswith("@cursor ")]
            if len(found) > 1:
                raise ObservationError("More than one controller comment carries the marker of run " + entry["id"])
            if found:
                record["comment_id"] = found[0]["id"]
                return True
        return False

    def tag_keep_prompt(self, registry, agent, entry):
        # A run tagged by an older controller kept no copy of its instruction: keep the tag's own text before the tag
        # is deleted, so the worker that picks the lane up later gets the correction it carried.
        if entry.get("prompt_z") or not entry.get("comment_id"):
            return
        rid = entry["id"]
        try:
            text = self.gh("issues/comments/" + str(entry["comment_id"])).get("body") or ""
        except RuntimeError as error:
            if "HTTP 404" not in str(error):
                raise
            text = ""
        # Only the instruction: not the old tag's request ID rule, prefix or marker, which a new tag repeats
        # with its own ID.
        prefix = TAG_PREFIX.format(id=rid, branch=agent["branch"])
        text = text[len(prefix):] if text.startswith(prefix) else text
        rule = text.rfind(TAG_ID_RULE.format(id=rid))
        text = text[:rule] if rule >= 0 else text
        text = "\n".join(line for line in text.splitlines()
                         if "Request ID:" not in line and "<!-- togavsu-lane" not in line).strip()
        if text:
            entry["prompt_z"] = base64.b64encode(zlib.compress(text.encode(), 9)).decode()
            self.store(registry)  # Saved before the tag is deleted, so a stop in between loses nothing.

    def tag_late_answer(self, agent, entry, comments, gone=False):
        # Whether Cursor answered or pushed after a tag it was taken to have left unanswered. Any "Taking a look" among
        # the late replies is saved, so the operator and a later finish see the agent Cursor started. GONE counts a
        # deleted branch as moved.
        tag = entry.get("comment_id") or 0
        late = [c for c in comments if c["user"]["login"] == TAG_BOT and c["id"] > tag]
        self.tag_collect_acks(entry, late)
        if late:
            return True  # Settled by the reply alone; a failed branch read can't undo it.
        head = self.branch_head(agent["branch"]) if entry.get("base") else entry.get("base")
        moved = head != entry.get("base") and (gone or head is not None)
        return bool(late or moved)

    @staticmethod
    def tag_collect_acks(entry, comments):
        # Cursor's "Taking a look" replies among COMMENTS, kept on ENTRY. Reads nothing, so it can't fail.
        acks = entry.setdefault("acks", [])
        for c in comments:
            if c["user"]["login"] == TAG_BOT and TAG_WORKING in (c.get("body") or "") and c["id"] not in acks:
                acks.append(c["id"])

    def tag_between(self, registry, agent, entry, comments):
        # Earlier tags on this lane withdrawn as silent are not in play, but Cursor may still answer one of them after
        # the next tag went out. Evidence that one did: a Cursor comment carrying its request ID (whenever it came);
        # for the tag just before this one, a Cursor comment between the two tags (comment IDs only grow); and a
        # second agent acknowledgement after this tag, since Cursor answers each tag once. Every run so answered gets
        # its hold back, this run stops, and both count as live.
        if self.dry or entry not in agent["runs"]:
            return
        runs = agent["runs"][:agent["runs"].index(entry)]
        silent = [r for r in runs if r.get("refused", {}).get("reason") == TAG_SILENT and r.get("comment_id")]
        if not silent:
            return
        prev = next((r for r in reversed(runs) if r.get("comment_id") or r.get("tag_posted")), None)
        bot = [c for c in comments if c["user"]["login"] == TAG_BOT]
        ids = lambda c: set(TAG_REQUEST.findall(c.get("body") or ""))
        tag = entry.get("comment_id")
        answered = []
        for run in silent:
            hits = [c for c in bot if c["id"] > run["comment_id"] and run["id"] in ids(c)]
            if run is prev and tag:
                hits += [c for c in bot if run["comment_id"] < c["id"] < tag and c not in hits]
                # Cursor links its agent from every acknowledgement and answers each tag once: a second one after
                # this tag, carrying no other request's ID, may be the withdrawn tag's.
                # Only up to this run's re-request, whose own acknowledgement is expected.
                upto = ((entry.get("rerequested") or {}).get("comment_id")
                        or (float("inf") if not entry.get("rerequested") else tag))
                linked = [c for c in bot if tag < c["id"] < upto and TAG_AGENT_LINK in (c.get("body") or "")
                          and not ids(c) - {entry["id"]}]
                if len(linked) > 1:
                    hits += [c for c in linked if c not in hits and not ids(c)]
            if hits:
                answered.append((run, hits))
        if not answered:
            return
        claimed = [c for _, hits in answered for c in hits]
        if tag:
            # The retry's own "Taking a look", if Cursor took it up too. An unattributable one is kept on both.
            self.tag_collect_acks(entry, [c for c in bot if c["id"] > tag and (c not in claimed or not ids(c))])
        reason = ("Cursor answered request ID " + ", ".join(r["id"] for r, _ in answered) + " after its tag was withdrawn "
                  "as silent, after request ID " + entry["id"] + " was tagged")
        for run, hits in answered:
            self.tag_collect_acks(run, hits)
            run.pop("refused")
            run["lost"] = run.get("lost") or now()
            run["held_with"] = entry["id"]  # Counted as another live run on this lane.
            self.tag_stop_note(agent, run, reason)
        entry["lost"] = entry.get("lost") or now()
        self.tag_stop_note(agent, entry, reason)
        self.store(registry)  # One write: the restored holds and the stops are saved together.
        self.tag_stop(agent, entry, reason)

    def tag_recheck_silent(self, registry, agent):
        # A tag withdrawn as silent is not in play, so it does not hold back a new tag. Cursor may still have answered
        # one since the last tick: checked once more right before a new tag is posted. The newest withdrawn tag is
        # answered by any later Cursor reply or push; an older one (a later run may even have been published since) by
        # a Cursor reply carrying its request ID.
        last = next((r for r in reversed(agent["runs"]) if r.get("comment_id") or r.get("tag_posted")), None)
        silent = [r for r in agent["runs"] if r.get("refused", {}).get("reason") == TAG_SILENT and r.get("comment_id")]
        if not silent or not agent.get("pr") or self.dry:
            return
        try:
            comments = self.tag_comments(agent["pr"])
            bot = [c for c in comments if c["user"]["login"] == TAG_BOT]
            answered = []
            for run in silent:
                hits = [c for c in bot if c["id"] > run["comment_id"]
                        and run["id"] in TAG_REQUEST.findall(c.get("body") or "")]
                self.tag_collect_acks(run, hits)
                if hits or (run is last and self.tag_late_answer(agent, run, comments)):
                    answered.append(run)
        except (RuntimeError, subprocess.TimeoutExpired, ObservationError) as error:
            # The comments could not be read, or the branch could not after none answered: nothing is known to be
            # running, and nothing is sent.
            raise DispatchRefused("Could not recheck the withdrawn tags on pull request #" + str(agent["pr"])
                                  + ", nothing was sent: " + str(error)[-200:]) from error
        if answered:
            self.tag_hold_silent(registry, agent, "Cursor answered request ID " + ", ".join(r["id"] for r in answered)
                                 + " after its tag was withdrawn as silent; nothing new was sent", answered)

    def tag_hold_silent(self, registry, agent, reason, runs=None):
        # Tags withdrawn as silent were answered after all (by default the newest tag, when it was): each gets its hold
        # back and the lane keeps its worker slots, saved in one write, and nothing new is sent.
        if runs is None:
            last = next((r for r in reversed(agent["runs"]) if r.get("comment_id") or r.get("tag_posted")), None)
            runs = [last] if last and last.get("refused", {}).get("reason") == TAG_SILENT else []
        if not runs or self.dry:
            return
        newest = runs[-1]
        for run in runs:
            run.pop("refused", None)
            run["lost"] = run.get("lost") or now()
            if run is not agent["runs"][-1]:
                run["held_with"] = agent["runs"][-1]["id"]  # Live alongside the lane's newest run.
            self.tag_stop_note(agent, run, reason)
        self.store(registry)
        raise DispatchRefused(newest["stopped"]["reason"], halt=True, live=True)

    def tag_rerequest(self, registry, agent, entry, why):
        # The one re-request a run gets when Cursor's finish or its commits lack this run's ID. Recorded before the
        # POST, so a lost response is found by its marker; a second miss stops for the operator.
        if self.rollover and self.limited(TAG_WORKER):
            return  # Cursor is at its usage limit (another lane found it): ask again on a later tick, after the reset.
        mark = TAG_REREQUEST_MARK.format(id=entry["id"])
        entry["rerequested"] = {"time": now(), "why": why[:300]}
        self.store(registry)
        comment = self.gh("issues/" + str(agent["pr"]) + "/comments", "POST", {"body": "@cursor Request ID: " + entry["id"]
            + "\n\n" + why + TAG_ID_RULE.format(id=entry["id"]) + "\n\n" + mark})
        entry["rerequested"]["comment_id"] = comment["id"]
        self.store(registry)

    def tag_compare(self, agent, entry, base, head, ahead):
        compare = self.gh("compare/" + urllib.parse.quote(str(base), safe="") + "..." + head)
        if ahead and compare.get("status") not in ("ahead", "identical"):
            self.tag_stop(agent, entry, "Lane branch " + agent["branch"] + " no longer builds on " + str(base)[:12])
        listed = compare.get("commits") or []
        if compare.get("total_commits", len(listed)) > TAG_COMPARE_LIMIT or compare.get("total_commits", len(listed)) != len(listed):
            self.tag_stop(agent, entry, "Too many commits on lane branch " + agent["branch"] + " to check their request IDs")
        return listed

    def tag_pushed(self, agent, entry, base, head):
        # The commits pushed to the lane branch between BASE and HEAD that are not on the target branch. A merge of
        # the target brings in the target's commits, which were never part of a Cursor run, so those are left out;
        # the merge commit itself can change code, so it needs the request ID like any other. The controller never
        # updates a tag lane's branch itself: it asks Cursor to merge, under a request ID.
        if not head or head == base:
            return []
        since = self.tag_compare(agent, entry, base, head, True)
        unmerged = {c["sha"] for c in self.tag_compare(agent, entry, self.base, head, False)}
        return [c for c in since if c["sha"] in unmerged]

    def tag_commits(self, agent, entry, head):
        # Every commit Cursor pushed since this run's tag, sorted by the request IDs it carries.
        mine, other, missing = [], [], []
        for commit in self.tag_pushed(agent, entry, entry.get("base"), head):
            found = set(TAG_REQUEST.findall(commit["commit"]["message"]))
            (other if found - {entry["id"]} else mine if found else missing).append(commit)
        # An ID-less commit is credited only by its full hash on a Covers: line of a commit that carries the ID.
        covered = {sha.lower() for c in mine for line in re.findall(r"(?m)^Covers:(.*)$", c["commit"]["message"])
                   for sha in re.findall(r"(?<![0-9A-Fa-f])[0-9A-Fa-f]{40}(?![0-9A-Fa-f])", line)}
        return mine, other, [c for c in missing if c["sha"] not in covered]

    def tag_unvalidated(self, agent, entry, head=None):
        # Commits pushed to the lane branch after the run was published, which no request ID check has seen.
        head = head or self.branch_head(agent["branch"])
        if not head:
            self.tag_stop(agent, entry, "Lane branch " + agent["branch"] + " is gone, so no request ID check can cover it")
        # A run published with no head (its branch was missing) is checked from its base, so nothing pushed later
        # is credited without its request IDs.
        published = entry["published"].get("head") or entry.get("base")
        if head == published:
            return []
        return self.tag_pushed(agent, entry, published, head)

    def tag_run(self, registry, agent, entry):
        status, updated = "CREATING", None
        if entry.get("stopped"):
            raise ObservationError(entry["stopped"]["reason"], self.tag_slots(agent))
        if not agent.get("pr"):
            prs = self.gh("pulls?state=all&head=CharitonMedia:" + urllib.parse.quote(agent["branch"], safe=""))
            if len(prs) == 1:
                agent["pr"], agent["pr_url"] = prs[0]["number"], prs[0]["html_url"]
                self.store(registry)
        branch = {"branch": agent["branch"], "repoUrl": "https://github.com/" + REPO}
        if agent.get("pr_url"):
            branch["prUrl"] = agent["pr_url"]
        if entry.get("published"):
            # Seen finished and published: a confirmed end. Comments edited or deleted later never reopen it, but a
            # later push no request ID check has seen stops the lane before its head is reviewed or tagged again.
            head = self.branch_head(agent["branch"])
            # A branch deleted once its pull request closed is the normal end; while it is open, a missing branch
            # stops the lane, since a recreated one could carry history no request ID check saw.
            if head or not agent.get("pr") or self.gh("pulls/" + str(agent["pr"])).get("state") == "open":
                pushed = self.tag_unvalidated(agent, entry, head)
                if pushed:
                    self.tag_stop(agent, entry, "Commit " + pushed[0]["sha"][:12] + " was pushed to lane branch "
                                  + agent["branch"] + " after its run was published")
            return {"status": "FINISHED", "run_id": entry["id"], "git": {"branches": [branch]},
                    "updated_at": entry["published"].get("time"), "created_at": entry["dispatched_at"],
                    "validated_head": entry["published"].get("head")}
        comments = self.tag_comments(agent["pr"]) if agent.get("pr") else []
        rid, clock = entry["id"], dt.datetime.now(dt.timezone.utc)
        changed = self.tag_own(comments, entry, "comment_id", "<!-- togavsu-lane-run: " + rid + " -->")
        self.tag_between(registry, agent, entry, comments)
        rereq = entry.get("rerequested")
        if rereq:
            changed = self.tag_own(comments, entry, "rerequested", TAG_REREQUEST_MARK.format(id=rid)) or changed
        since_id = rereq.get("comment_id") if rereq else entry.get("comment_id")
        # Comment IDs only grow, so the saved ID bounds the answers even if the tag itself was deleted later.
        since = next((c for c in comments if c["id"] == since_id), None) or (
            {"id": since_id, "created_at": (rereq or {}).get("time") or entry.get("dispatched_at")} if since_id else None)
        body = lambda c: c.get("body") or ""
        ids = lambda c: set(TAG_REQUEST.findall(body(c)))
        # Only Cursor's comments after this request's tag (or its re-request) can answer it. One carrying this run's
        # ID is this run's; one carrying another ID is another request's; one carrying none is never credited.
        fresh = [c for c in comments if c["user"]["login"] == TAG_BOT and since and c["id"] > since["id"]]
        start = parse_time(since.get("created_at")) if since else None
        window = [c for c in fresh if start and parse_time(c.get("created_at"))
                  and parse_time(c["created_at"]) - start <= LANE_DISPATCH_GRACE and not ids(c) - {rid}]
        acks = entry.setdefault("acks", [])
        for c in window:
            if TAG_WORKING in body(c) and c["id"] not in acks and not self.dry:
                acks.append(c["id"])  # Cursor started an agent on a tag here; its edit is its finish.
                changed = True
        if (acks or any(ids(c) == {rid} for c in fresh)) and not entry.get("answered") and not self.dry:
            entry["answered"] = now()
            changed = True
        if not acks and not entry.get("unlinked_reply") and not self.dry:
            # Kept for the operator only, such as an unlinked account; the run stays open until it is lost.
            note = next((c for c in window if TAG_WORKING not in body(c) and rid not in ids(c)), None)
            if note:
                entry["unlinked_reply"] = {"reply": body(note)[:300], "time": now()}
                changed = True
        if entry.get("withdrawing") and not entry.get("refused") and not self.dry:
            # The tag was being withdrawn when the last tick stopped. A "Taking a look" since then is outside the
            # usual window but answers this tag (it was the lane's only tag): keep it before the run stops for it.
            kept = list(entry.get("acks", []))
            self.tag_late_answer(agent, entry, comments)
            changed = changed or entry.get("acks", []) != kept
        if changed:
            self.store(registry)
        # Only an unacknowledged first tag can be refused. A re-request follows work Cursor already pushed under
        # this run; refusing the run would strand that work, so a limit reply there is left to the re-request's own
        # timeout, which stops for the integration lead.
        if (self.rollover and not acks and not rereq and not entry.get("limit")
                and not any(ids(c) == {rid} for c in fresh) and not self.dry):
            # Cursor answered the tag with its usage limit instead of starting an agent. Nothing runs on this tag,
            # so the tag is deleted (a late start after the reset can't pick it up) and the run counts as refused,
            # which frees the lane to move to the next worker in the rollover order.
            # Only Cursor's first reply to this tag can be its refusal, and only one that is not an acknowledgement:
            # not edited since posted, without the agent link every acknowledgement carries, and with nothing pushed
            # since the tag. A Bugbot review or a finished run's summary is never taken for it.
            first = window[:1]
            refusal = next((c for c in first if TAG_WORKING not in body(c) and not ids(c) and TAG_LIMIT_TEXT.search(body(c))
                            and "bugbot" not in body(c).lower() and TAG_AGENT_LINK not in body(c)
                            and c.get("updated_at") in (None, c.get("created_at"))), None)
            # Nothing pushed since the tag it answers: the branch is where it was then.
            if refusal and entry.get("base") and self.branch_head(agent["branch"]) != entry["base"]:
                refusal = None
            if refusal:
                self.tag_keep_prompt(registry, agent, entry)
            if refusal:
                for comment in (entry.get("comment_id"), (rereq or {}).get("comment_id")):
                    if comment:
                        try:
                            self.gh("issues/comments/" + str(comment), "DELETE")
                        except RuntimeError as error:
                            if "HTTP 404" not in str(error):
                                raise
                entry["limit"] = {"text": body(refusal)[:2000], "retry_after": None}
                entry["refused"] = {"reason": "Cursor answered with its usage limit", "time": now(),
                                    "comment_id": refusal["id"]}
                self.store(registry)
        if (entry.get("refused", {}).get("reason") == TAG_SILENT and not self.dry
                and self.tag_late_answer(agent, entry, comments)):
            # Cursor answered (or pushed) after all, after the tag was withdrawn as silent: an agent may be running,
            # so the run is no longer refused; it holds its slot and stops for the integration lead.
            reason = "Cursor answered request ID " + rid + " after its tag was withdrawn as silent"
            entry.pop("refused")
            entry["lost"] = entry.get("lost") or now()
            self.tag_stop_note(agent, entry, reason)
            self.store(registry)  # One write: the restored hold and its stop are saved together.
            self.tag_stop(agent, entry, reason)
        if entry.get("limit") and entry.get("refused"):
            return self.limit_snapshot(registry, agent, entry, {"status": "ERROR", "run_id": rid,
                "git": {"branches": [branch]}, "updated_at": None, "created_at": entry["dispatched_at"]})
        done = [c for c in fresh if ids(c) == {rid} and TAG_WORKING not in body(c)]  # One ID, and it is this run's.
        wrong = [c for c in comments if c["id"] in acks and TAG_WORKING not in body(c) and ids(c) and ids(c) != {rid}]
        if wrong and not done:
            # This run's own acknowledgement finished under another request's ID: no answer can credit it now.
            self.tag_stop(agent, entry, "Cursor finished request " + rid + " with a summary carrying another request's ID")
        # A finish is Cursor's acknowledgement edited past "Taking a look". Only an acknowledgement the controller
        # saw is this run's: any other edited Cursor comment, such as a Bugbot summary, may be anyone's.
        bare = [c for c in fresh if c["id"] in acks and TAG_WORKING not in body(c) and not ids(c)]
        if not done and not bare and not acks and not rereq and agent.get("pr") and not self.dry:
            # Cursor edited its acknowledgement before any tick saw it. Only Cursor's first reply to this tag, edited
            # since it was posted and still carrying the agent link every acknowledgement has, can be that
            # acknowledgement; a Bugbot or review comment is a separate comment and never qualifies. It is taken
            # for this run's finish only when commits on the branch carry this run's ID, which no other run can push.
            first = window[:1]
            unseen = [c for c in first if TAG_WORKING not in body(c) and not ids(c) and TAG_AGENT_LINK in body(c)
                      and c.get("updated_at") and c.get("updated_at") != c.get("created_at")]
            if unseen and self.tag_commits(agent, entry, self.branch_head(agent["branch"]))[0]:
                bare = unseen[-1:]
        posted = entry.get("comment_id") or entry.get("tag_posted")
        # Measured from the tag itself when the controller found it on the pull request (dispatched_at is recorded
        # before the draft PR and the tag exist), else from the dispatch.
        # (With a rollover plan; without one the old timing from dispatch stands.)
        tagged = (start if self.rollover and not rereq and entry.get("comment_id")
                  and any(c["id"] == entry["comment_id"] for c in comments) else None)  # Seen on the PR, not inferred.
        if not tagged and self.rollover and not rereq and entry.get("withdrawing"):
            # The tag was being withdrawn as silent when the last tick stopped: its DELETE may have gone through, so
            # it is no longer on the pull request. Its time was seen and saved before the DELETE.
            tagged = parse_time(entry["withdrawing"].get("tag_time"))
        sent = max([t for t in (tagged, parse_time(entry["dispatched_at"])) if t] or [clock])  # The later of the two.
        late = sent < clock - LANE_DISPATCH_GRACE
        if done:
            updated = done[-1].get("updated_at")
            status = "FINISHED"
        elif bare:
            # Cursor finished an agent without this run's ID: it may be this run or someone else's tag. Ask once.
            if rereq:
                self.tag_stop(agent, entry, "Cursor finished again without request ID " + rid)
            if not self.dry:
                # The one re-request covers the commits too, so a summary fixed alone doesn't still stop on them.
                missing = self.tag_commits(agent, entry, self.branch_head(agent["branch"]))[2]
                fix = (" Do not change any code for this." if not missing else " These commits on this pull request's "
                       "branch also carry no request ID: " + " ".join(c["sha"] for c in missing) + ". Do not rewrite "
                       "history: push one empty commit (git commit --allow-empty) carrying the ID, whose message lists, "
                       "on a line starting `Covers:`, the full hash of each of these commits you made for this request, "
                       "and change no code.")
                self.tag_rerequest(registry, agent, entry, "Your summary above does not carry this request's ID. If "
                    "your work on this request is finished, reply with a short summary that includes the line "
                    "`Request ID: " + rid + "`." + fix)
            status = "RUNNING"
        elif rereq and not since:
            if (parse_time(rereq["time"]) or clock) < clock - LANE_DISPATCH_GRACE:
                self.tag_stop(agent, entry, "The controller's re-request for request ID " + rid + " is not on the pull request")
            status = "RUNNING"
        elif (rereq and not [a for a in acks if a > since["id"]] and not any(ids(c) == {rid} for c in fresh)
              and (parse_time(rereq["time"]) or clock) < clock - LANE_DISPATCH_GRACE):
            # Only an acknowledgement or a comment carrying the ID answers the re-request; a generic reply does not.
            self.tag_stop(agent, entry, "Cursor never answered the re-request for request ID " + rid)
        elif entry.get("answered") or rereq:
            status = "RUNNING"
        elif (posted and entry.get("comment_id") and self.rollover and not fresh and not acks
              and not entry.get("unlinked_reply") and not entry.get("lost") and not self.dry
              and tagged and late and entry.get("base") and self.branch_head(agent["branch"]) == entry["base"]):
            # Cursor sends no message when it is out of usage; it just never answers. Patrick (Dec 18, 2026): no answer
            # to a tag in 15 minutes means Cursor is out. Nothing was pushed since the tag, so the tag is deleted (a
            # late start can't pick it up), the run counts as refused, and Cursor is marked limited until it is tried
            # again, as for a limit reply. Only a tag the controller found (its comment ID known) and no Cursor reply
            # at all since it, counted from the tag's own time; a lost POST or any reply keeps the operator hold.
            self.tag_keep_prompt(registry, agent, entry)
            if not entry.get("withdrawing"):
                # Saved before the DELETE: if its response is lost or the controller stops before the refusal is
                # saved, the next tick finds the tag gone and finishes the withdrawal from this record.
                entry["withdrawing"] = {"time": now(), "tag_time": since["created_at"]}
                self.store(registry)
            try:
                self.gh("issues/comments/" + str(entry["comment_id"]), "DELETE")
            except RuntimeError as error:
                if "HTTP 404" not in str(error):
                    raise
            # Cursor may have answered between the read above and the delete: an agent may be running, so the run
            # keeps the operator hold rather than counting as refused.
            if self.tag_late_answer(agent, entry, self.tag_comments(agent["pr"]), gone=True):
                reason = "Cursor answered the tag for request ID " + rid + " just as it was withdrawn"
                entry["lost"] = now()
                self.tag_stop_note(agent, entry, reason)
                self.store(registry)
                self.tag_stop(agent, entry, reason)
            entry["limit"] = {"text": "Cursor did not answer the tag within 15 minutes, so it is treated as out of usage",
                              "retry_after": None}
            entry["refused"] = {"reason": TAG_SILENT, "time": now()}
            entry.pop("withdrawing", None)
            self.store(registry)
            return self.limit_snapshot(registry, agent, entry, {"status": "ERROR", "run_id": rid,
                "git": {"branches": [branch]}, "updated_at": None, "created_at": entry["dispatched_at"]})
        elif posted and (late or entry.get("lost")):
            # The tag may be on the pull request, so a late answer could still start an agent: hold the slot.
            if not entry.get("lost") and not self.dry:
                entry["lost"] = now()
                self.store(registry)
            self.tag_stop(agent, entry, "Cursor never answered the tag for request ID " + rid)
        elif entry.get("state") == "dispatch_failed" or entry.get("lost") or late:
            if not entry.get("lost") and not self.dry:
                entry["lost"] = now()  # The tag was never posted; nothing can be running.
                self.store(registry)
            status = "ERROR"
        if status == "FINISHED" and not self.dry:
            head = self.branch_head(agent["branch"])
            if not head:
                self.tag_stop(agent, entry, "Lane branch " + agent["branch"] + " is gone, so request ID " + rid
                              + "'s commits can't be checked")
            pull = self.gh("pulls/" + str(agent["pr"]))
            mine, other, missing = self.tag_commits(agent, entry, head)
            if other:
                self.tag_stop(agent, entry, "Commit " + other[0]["sha"][:12] + " on lane branch " + agent["branch"]
                              + " carries another request's ID")
            if missing or not mine:
                # Cursor can post its summary before its push lands. Wait out the grace period for commits that
                # carry the ID; then an ID-less commit gets one re-request, and no commits at all is a run that
                # changed nothing.
                entry.setdefault("finished_seen", now())
                waited = parse_time(entry["finished_seen"]) < clock - LANE_DISPATCH_GRACE
                if missing and waited and rereq:
                    self.tag_stop(agent, entry, "Commit " + missing[0]["sha"][:12] + " on lane branch " + agent["branch"]
                                  + " still lacks request ID " + rid)
                elif missing and waited:
                    shas = " ".join(c["sha"] for c in missing)
                    entry.pop("finished_seen")
                    self.tag_rerequest(registry, agent, entry, "These commits on this pull request's branch carry no "
                        "request ID: " + shas + ". Do not rewrite history. Push one empty commit (git commit "
                        "--allow-empty) whose message lists, on a line starting `Covers:`, the full hash of each of "
                        "these commits you made for this request, then reply with a short summary.")
                    status = "RUNNING"
                elif not missing and (waited or pull.get("state") != "open"):
                    entry["published"] = {"head": head, "time": now(), "no_commits": True}
                else:
                    status = "RUNNING"
            elif (parse_time(updated) or clock) >= clock - LANE_DISPATCH_GRACE and pull.get("state") == "open":
                # Cursor can post its summary between pushes, so every credited commit can still be a partial head.
                # The run settles only once its summary is 15 minutes old; a push after that stops the lane.
                status = "RUNNING"
            else:
                if pull.get("draft") and pull.get("state") == "open":
                    self.graphql("mutation($id:ID!){markPullRequestReadyForReview(input:{pullRequestId:$id})"
                                 "{pullRequest{isDraft}}}", {"id": pull["node_id"]})
                entry["published"] = {"head": head, "time": now()}
            self.store(registry)
        snapshot = {"status": status, "run_id": entry["id"], "git": {"branches": [branch]},
                    "updated_at": updated, "created_at": entry["dispatched_at"]}
        if entry.get("published"):
            snapshot["validated_head"] = entry["published"]["head"]  # The head every request ID check covered.
        return snapshot


def protection_enforces_checkpoints(protection):
    required_config = protection.get("required_status_checks") or {}
    return bool(required_config.get("strict") and REQUIRED <= set(required_config.get("contexts", []))
                and protection.get("required_pull_request_reviews") is not None)


class Controller:
    def __init__(self, remote, plan, state_dir, dry=False, mailer=None):
        self.remote, self.plan, self.dir, self.dry, self.mailer = remote, plan, Path(state_dir), dry, mailer
        self.base = base_branch(plan)
        self.dir.mkdir(parents=True, exist_ok=True)
        path = self.dir / "controller.json"
        self.state = json.loads(path.read_text()) if path.exists() else {"tasks": {}, "events": [], "tick": 0}
        self.tasks = self.state["tasks"]
        self.actions = []
        self.occupied = 0

    def save(self):
        if not self.dry:
            atomic(self.dir / "controller.json", self.state)

    def event(self, task, message):
        self.state["events"].append({"time": now(), "task": task, "message": message})
        self.state["events"] = self.state["events"][-200:]
        print(task + ": " + message, flush=True)

    def halt(self, task, record, reason):
        if record.get("halted") != reason:
            record["halted"] = reason
            self.event(task, "STOPPED: " + reason)
        self.save()

    def admins_accepted(self, protection):
        # Admin enforcement is required unless the integration lead adopted its removal by an audited step. An
        # adoption lasts only while enforcement stays off: once it is seen on again, turning it off needs a new one.
        if protection.get("enforce_admins", {}).get("enabled"):
            adopted = self.state.pop("adopted_protection", None)
            if adopted:
                adopted["superseded"] = now()
                for entry in self.state.get("protection_adoptions", []):
                    if entry.get("time") == adopted.get("time") and entry.get("operator") == adopted.get("operator"):
                        entry["superseded"] = adopted["superseded"]
                self.event("controller", "Admin enforcement is on again; the earlier protection adoption no longer applies")
            return True
        return (self.state.get("adopted_protection") or {}).get("enforce_admins") is False

    def bypass_gaps(self, protection, number, head):
        # With admin enforcement off GitHub lets an administrator merge past branch rules, so the controller checks
        # them itself and fails closed: any review rule it does not evaluate is a gap. Returns what is unmet.
        gaps = []
        reviews_rule = protection.get("required_pull_request_reviews") or {}
        for flag in ("require_code_owner_reviews", "require_last_push_approval"):
            if reviews_rule.get(flag):
                gaps.append("the " + flag.replace("_", " ") + " rule")
        needed = int(reviews_rule.get("required_approving_review_count") or 0)
        latest = {}
        reviews = github_rows(lambda page: self.remote.gh(f"pulls/{number}/reviews?per_page=100&page={page}") or [])
        for review in reviews:
            user = (review.get("user") or {}).get("login")
            if user and review.get("state") in {"APPROVED", "CHANGES_REQUESTED", "DISMISSED"}:
                latest[user] = review
        # Only an approval of the exact head by someone with write access counts, which is never looser than GitHub.
        approvals = sum(1 for review in latest.values() if review["state"] == "APPROVED"
                        and review.get("commit_id") == head
                        and review.get("author_association") in {"OWNER", "MEMBER", "COLLABORATOR"})
        if approvals < needed:
            gaps.append(str(needed) + " required approvals of the current head")
        if any(review["state"] == "CHANGES_REQUESTED" for review in latest.values()):
            gaps.append("a review requesting changes")
        if (protection.get("required_conversation_resolution") or {}).get("enabled"):
            open_threads = self.remote.unresolved_threads(number)
            if open_threads:
                gaps.append(str(open_threads) + " unresolved review threads")
        for rule in ("required_signatures", "lock_branch"):
            if (protection.get(rule) or {}).get("enabled"):
                gaps.append("the " + rule.replace("_", " ") + " rule")
        return gaps

    def adopt_protection(self, operator):
        # Operator path: accept the repository owner's current main branch protection. Only admin enforcement may
        # differ; strict required checks, both checkpoints and pull request reviews stay mandatory.
        if not isinstance(operator, str) or not operator.strip():
            raise ValueError("Operator name is required for an audited protection adoption")
        protection = self.remote.gh("branches/" + self.base + "/protection")
        if not protection_enforces_checkpoints(protection):
            raise ValueError("Main protection no longer requires strict checks, both checkpoints and reviews; "
                             "nothing is adopted")
        enforced = bool(protection.get("enforce_admins", {}).get("enabled"))
        cleared = sorted(task for task, record in self.tasks.items() if record.get("halted") == PROTECTION_HALT)
        if self.dry:
            print("WOULD adopt main protection with admin enforcement " + ("on" if enforced else "off")
                  + " and clear protection halts on " + (", ".join(cleared) or "no task"), flush=True)
            return
        stamp = dt.datetime.now(dt.timezone.utc).strftime("%Y%m%dT%H%M%SZ")
        backup = self.dir / ("controller-before-adopt-protection-" + stamp + ".json")
        backup.write_text(json.dumps(self.state, indent=2, sort_keys=True))
        entry = {"time": now(), "operator": operator, "enforce_admins": enforced,
                 "contexts": sorted(protection["required_status_checks"].get("contexts", [])),
                 "backup": backup.name, "cleared_halts": cleared}
        self.state["adopted_protection"] = entry
        self.state.setdefault("protection_adoptions", []).append(entry)
        for task in cleared:
            record = self.tasks[task]
            record.setdefault("recovered_halts", []).append(
                {"reason": record.pop("halted"), "time": now(), "operator": operator})
            self.event(task, "Operator " + operator + " adopted main protection (admin enforcement "
                       + ("on" if enforced else "off") + "); protection halt cleared")
        self.save()

    def adopt(self):
        path = self.dir / "agents.json"
        if not path.exists():
            return
        for task, old in json.loads(path.read_text()).items():
            if task not in self.tasks:
                self.tasks[task] = {"agent_id": old["agent_id"], "starting_sha": old.get("starting_sha"),
                    "repair_count": old.get("repair_cycle", 0), "submitted": bool(old.get("submitted", False))}
                branches = old.get("git", {}).get("branches", [])
                if len(branches) == 1:
                    self.tasks[task]["expected_branch"] = branches[0]["branch"]
                self.event(task, "Adopted existing agent; prior correction count " + str(old.get("repair_cycle", 0)))
        self.save()

    def effect(self, label, function):
        self.actions.append(label)
        if self.dry:
            print("WOULD " + label, flush=True)
            return None
        return function()

    def dispatch_refused(self, task, record, kind, error):
        key = kind + "_refusals"
        record[key] = record.get(key, 0) + 1
        message = kind.capitalize() + " refused, nothing was sent"
        detail = ": " + str(error)[-200:]
        if error.halt or record[key] >= 3:
            self.halt(task, record, message + detail)
        else:
            record["waiting"] = message + "; retrying next tick"
            self.event(task, record["waiting"] + detail)
            self.save()

    def followup(self, task, record, snapshot, key, prompt, repair=True, problem=None):
        spec = next(spec for spec in self.plan["tasks"] if spec["id"] == task)
        if not self.approved_assignment(spec, record):
            record["waiting"] = "HOLD: missing or changed approved acceptance contract"
            self.save()
            return
        # Persist intent BEFORE non-idempotent POST; ambiguous replies never cause a replay.
        if record.get("intent"):
            self.halt(task, record, "Unreconciled delivery intent; refusing duplicate agent prompt")
            return
        if repair:
            # A new SHA/run ID alone is not evidence that a repeated defect improved.
            fingerprints = problem_fingerprints(problem if problem is not None else key.split(":")[0])
            windows = record.setdefault("repair_problems", {})
            previous = record.get("repair_window", {})
            if previous:
                windows.setdefault(previous["fingerprint"], previous)
            for fingerprint in fingerprints:
                if fingerprint not in windows:
                    window = {"fingerprint": fingerprint, "attempts": 0}
                    # Preserve old delivered keys without replaying an uncertain run.
                    if key in record.get("delivered", []):
                        if not dispatched_run_seen(record, snapshot):
                            record["waiting"] = "Await observation of previously delivered correction"
                            return
                        window.update(attempts=1, last_dispatch_at=now())
                    windows[fingerprint] = window
            current = [windows[fingerprint] for fingerprint in fingerprints]
            window = record["repair_window"] = max(current, key=lambda w: w["attempts"])
            if record.get("stalled", {}).get("kind") == "no_progress":
                record.pop("stalled")
            ceiling = self.plan.get("max_corrections_per_assignment", DEFAULT_MAX_CORRECTIONS)
            if record.get("correction_volume", 0) - record.get("correction_base", 0) >= ceiling:
                record["stalled"] = {"kind": "correction_ceiling", "reason":
                    "Assignment reached " + str(ceiling) + " fix passes; further corrections are held. Integration lead must "
                    "inspect the existing agent, PR and review findings for a reworded repeat; observation and merge gates continue"}
                record.pop("waiting", None)
                self.save()
                return
            if window["attempts"] >= self.plan["max_repairs"]:
                record["stalled"] = {"kind": "no_progress", "reason":
                    "Repeated problem exhausted recovery budget; integration lead must inspect the existing agent and PR",
                    "fingerprint": window["fingerprint"]}
                record.pop("waiting", None)
                self.save()
                return
            retry_at = max((dt.datetime.fromisoformat(w["last_dispatch_at"]) + dt.timedelta(
                seconds=min(1800, 300 * 2 ** (w["attempts"] - 1))) for w in current if w["attempts"]), default=None)
            if retry_at and dt.datetime.fromisoformat(now()) < retry_at:
                record["waiting"] = "Repeated problem backoff until " + retry_at.isoformat()
                return
            attempt = [(w["fingerprint"], w["attempts"] + 1) for w in current]
            key += ":recovery:" + hashlib.sha256(json.dumps(attempt).encode()).hexdigest()
            if window["attempts"]:
                prompt = ("The same problem remains after a completed correction. Diagnose why the prior approach "
                    "made no progress, use a different approach within this assignment, and report concrete blockers.\n\n" + prompt)
        elif key in record.get("delivered", []):
            if dispatched_run_seen(record, snapshot):
                self.halt(task, record, "Integration correction finished without advancing its revision")
            return
        if not repair and key.startswith("conflict:") and record.get("sync_count", 0) >= 3:
            self.halt(task, record, "Three integration conflict attempts exhausted")
            return
        if self.occupied >= self.plan["max_implementation_agents"]:
            record["waiting"] = "Correction queued: all Cursor worker slots occupied"
            return
        spec = next(spec for spec in self.plan["tasks"] if spec["id"] == task)
        self.occupied += 1  # Reserve before POST, including uncertain delivery outcomes.
        prompt = (
            "Continue on the same assigned branch and pull request. The current approved assignment below supersedes "
            "any launch-time scope or acceptance instructions. Read docs/build/AGENTS.md, togavsu-core-prd.md, "
            "docs/build/WORKFLOW.md and docs/build/AUTOMATION.md. "
            + (MODULES_PRD if spec.get("module_prd_sections") else "")
            + "Use synthetic data in the isolated lane. Do not merge, push " + self.base
            + ", force-push or change the controller, gates or acceptance criteria. "
            "Keep the original PR body current with actual tests and revisions.\n\n## Current assignment\n\n"
            + json.dumps(spec) + ("\n\nPreserve the exact PR, locked criterion IDs and actual tested SHA." if spec.get("existing_pr") else "") + "\n\n## Correction\n\n" + prompt
        )
        prompt = with_operator_notes(record, prompt, public_only=self.tag_lane(record))
        if self.dry:
            self.effect("followup " + task + " " + key, lambda: None)
            return
        record["intent"] = {"key": key, "previous_run": snapshot.get("run_id"), "time": now(), "repair": repair}
        if repair:
            record["intent"]["problems"] = fingerprints
        self.save()
        try:
            result = self.remote.cursor("POST", "/agents/" + record["agent_id"] + "/runs",
                {"prompt": {"text": prompt + "\n\n" + CI_OWNERSHIP}})
        except DispatchRefused as error:
            # GitHub refused it, so nothing was sent: no uncertain delivery to hold for. Retry, up to three times.
            # A refusal because the lane's withdrawn tag was answered after all keeps the slot for that run.
            record.pop("intent", None)
            if not error.live:
                self.occupied -= 1
            return self.dispatch_refused(task, record, "dispatch", error)
        except WorkersLimited as error:
            # Nothing was recorded or sent: every worker this lane could move to is at its limit. Wait, unstalled.
            record.pop("intent", None)
            self.occupied -= 1
            record["waiting"] = ("Cursor's GitHub app is at its usage limit; this lane stays with Cursor on its branch "
                                 "and resumes after " if error.stays
                                 else "Every build worker is at its usage limit; next try after ") + error.until
            limit = self.remote.limits().get(TAG_WORKER, {}) if error.stays and hasattr(self.remote, "limits") else {}
            if error.stays and not key.startswith("rollover:") and record.get("waiting_noticed") != limit.get("since"):
                # A lane that never hit the limit itself (another lane reported it) is told once per limit too.
                record["waiting_noticed"] = limit.get("since")
                self.add_notice(task, record, {"run_id": "wait:" + key, "from": TAG_WORKER, "to": None,
                                               "until": error.until, "reset_given": limit.get("reset_given"),
                                               "detail": limit.get("detail", ""), "stays": True})
            self.retry_comments(task)
            self.save()
            return
        except Exception:
            self.event(task, "Delivery uncertain; integration lead must verify the dispatched run before reconciliation")
            raise
        self.acknowledge(record, result["run"]["id"])
        self.notice_reroutes(task, record)
        self.event(task, ("Cursor correction dispatched (cycle " + str(record.get("repair_count", 0)) + ")")
                   if repair else "Rollover run dispatched" if key.startswith("rollover:")
                   else "Cursor integration conflict resolution dispatched")

    def acknowledge(self, record, run_id):
        # Only a dispatch response (or independently verified delivery) binds an
        # intent to a run. A different latestRunId alone is not that evidence.
        if not isinstance(run_id, str) or not run_id:
            raise ValueError("Dispatch response missing a valid run ID; delivery remains uncertain")
        intent = record.pop("intent")
        record.pop("dispatch_refusals", None)
        record.setdefault("delivered", []).append(intent["key"])
        if intent["repair"]:
            record["repair_count"] = record.get("repair_count", 0) + 1
            record["correction_volume"] = record.get("correction_volume", 0) + 1
            self.flag_volume(record)
            if intent.get("problems"):
                current = [record["repair_problems"][fingerprint] for fingerprint in intent["problems"]]
                for window in current:
                    window["attempts"] += 1
                    window["last_dispatch_at"] = intent["time"]
                record["repair_window"] = max(current, key=lambda w: w["attempts"])
            elif intent.get("problem"):
                # Reconcile an already-persisted single-window intent once.
                window = record["repair_window"]
                window["attempts"] += 1
                window["last_dispatch_at"] = intent["time"]
                record["repair_problems"][intent["problem"]] = window
        elif intent["key"].startswith("conflict:"):
            # Only conflict resolutions spend the three tries; a tag lane's routine catch-up merge is not a conflict.
            record["sync_count"] = record.get("sync_count", 0) + 1
        record["last_dispatched_run"] = run_id
        record.pop("last_dispatched_run_observed", None)
        record.pop("last_dispatch_stale_runs", None)
        record["last_dispatch_source_run"] = intent["previous_run"]
        record["last_dispatch_at"] = intent["time"]
        if record.get("halted") in {"Delivery outcome uncertain; no automatic replay",
                "Unreconciled delivery intent; refusing duplicate agent prompt"}:
            record.pop("halted")
        record.pop("waiting", None)
        self.save()

    def verify_dispatched_run(self, task, record, snapshot):
        # A newer latest run can hide the acknowledged run between ticks. Fetch
        # that exact run; any failure leaves the reservation in place.
        expected = record.get("last_dispatched_run")
        latest = snapshot.get("run_id")
        if (not isinstance(expected, str) or not expected or record.get("last_dispatched_run_observed")
                or not isinstance(latest, str) or not latest or latest == expected):
            return
        run = self.remote.run(record, expected)
        stale = record.get("last_dispatch_stale_runs", [])
        if latest in stale:
            # Reported earlier while the acknowledged run was unseen; newer only if creation times prove it.
            latest_at, expected_at = parse_time(snapshot.get("created_at")), parse_time(run.get("created_at"))
            if latest_at and expected_at and latest_at > expected_at:
                stale.remove(latest)
        record["last_dispatched_run_observed"] = True
        self.event(task, "Acknowledged run " + expected + " verified directly; later latest run " + latest + " is newer")
        self.save()

    def reconcile_intent(self, task, run_id, operator):
        # Operator path for an uncertain delivery: bind the persisted intent to a
        # run verified by ID. Never posts a prompt.
        record = self.tasks.get(task)
        if not record or not record.get("intent"):
            raise ValueError("Task " + str(task) + " has no outstanding delivery intent")
        if not isinstance(operator, str) or not operator.strip():
            raise ValueError("Operator name is required for an audited reconciliation")
        if not isinstance(run_id, str) or not run_id.strip():
            raise ValueError("Run ID is required")
        intent = record["intent"]
        if run_id in {intent.get("previous_run"), record.get("last_dispatched_run")}:
            raise ValueError("Run " + run_id + " predates this intent and cannot be its delivery")
        run = self.remote.run(record, run_id)
        created, after = run.get("created_at"), intent.get("time")
        if created and after:
            stamp = parse_time(created)
            if not stamp:
                raise ValueError("Run " + run_id + " has an unreadable creation time")
            if stamp < parse_time(after):
                raise ValueError("Run " + run_id + " was created before the intent was persisted")
            timing = "created " + created + " after intent " + after
        else:
            timing = "creation time unavailable; ID and agent verified only"
        if self.dry:
            print("WOULD reconcile " + task + " intent " + intent["key"] + " to run " + run_id, flush=True)
            return
        self.acknowledge(record, run_id)
        record["last_dispatched_run_observed"] = True  # Verified by ID just now.
        record.setdefault("reconciled", []).append({"time": now(), "operator": operator, "key": intent["key"],
            "run_id": run_id, "evidence": timing})
        self.event(task, "Operator " + operator + " reconciled delivery intent " + intent["key"] + " to run "
            + run_id + " (" + timing + "); no prompt sent")
        self.save()

    def rehome(self, task, operator):
        # Operator path: retire a stopped Cursor record so the next tick launches the task as a fresh lane.
        record = self.tasks.get(task)
        if (self.plan.get("worker_backend", "cursor") not in {"claude-actions", "cursor", TAG_WORKER}
                or not isinstance(self.remote, ActionsRemote) or self.remote.new_on_cursor):
            raise ValueError("Rehoming needs a lane backend (cursor, cursor-tag or claude-actions)")
        if not record or record.get("completed"):
            raise ValueError("Task " + str(task) + " has no unfinished record")
        if not isinstance(operator, str) or not operator.strip():
            raise ValueError("Operator name is required for an audited rehome")
        registry = self.remote.load()
        lane = registry.get(record["agent_id"])
        if lane and (lane.get("worker") == TAG_WORKER or not lane["runs"]):
            # A lane whose first dispatch was refused has sent nothing on any worker; retire it the same way.
            return self.retire_tag_lane(task, record, registry, operator)
        if lane:
            raise ValueError("Task " + task + " already runs as a lane")
        if record.get("pr") or record.get("merge_intent"):
            raise ValueError("Task " + task + " has a pull request; finish or close it first")
        if record.get("agent_status") not in {"ERROR", "EXPIRED", "CANCELLED"}:
            # A halt alone is not enough: a halted agent may still be running and could push untracked work.
            raise ValueError("Task " + task + " has no terminal Cursor status; rehome only a stopped agent")
        if self.dry:
            print("WOULD rehome " + task + " from Cursor agent " + record["agent_id"], flush=True)
            return
        self.state.setdefault("retired_records", {}).setdefault(task, []).append(
            {"time": now(), "operator": operator, "reason": "rehomed to a " + self.remote.worker + " lane", "record": record})
        del self.tasks[task]
        self.event(task, "Operator " + operator + " retired Cursor agent " + record["agent_id"]
            + " for a fresh " + {"cursor": "Cursor CLI", "codex": "Codex", TAG_WORKER: "Cursor"}.get(self.remote.worker, "Claude Code")
            + " lane launch")
        self.save()

    def retire_tag_lane(self, task, record, registry, operator):
        # Operator path for a Cursor tag lane that cannot go on, such as one whose tag Cursor never answered: the
        # lane is retired only once its pull request is closed without merge, so nothing of it can still land.
        # The next tick launches the task fresh, on a new agent ID and so a new branch and pull request.
        lane = registry[record["agent_id"]]
        if record.get("merge_intent"):
            raise ValueError("Task " + task + " has a merge in progress; finish it first")
        number = lane.get("pr") or record.get("pr")
        if not number:
            # A launch GitHub refused before any pull request existed: retire it only if no tag may have been
            # posted and GitHub shows no pull request on the branch, so nothing of it can be running or land.
            if any(r.get("comment_id") or r.get("tag_posted") for r in lane["runs"]):
                raise ValueError("Lane " + lane["branch"] + " may have posted a tag; inspect it before retiring")
            if self.remote.gh("pulls?state=all&head=CharitonMedia:" + urllib.parse.quote(lane["branch"], safe="")):
                raise ValueError("Lane " + lane["branch"] + " has a pull request the controller did not record; inspect it")
            if self.dry:
                print("WOULD retire " + task + " lane " + lane["branch"] + " (no pull request, no tag)", flush=True)
                return
            lane["retired"] = {"time": now(), "operator": operator, "pr": None}
            self.remote.store(registry)
            self.state.setdefault("retired_records", {}).setdefault(task, []).append(
                {"time": now(), "operator": operator, "reason": "Lane retired; launch refused before any pull "
                 "request or tag", "record": record})
            del self.tasks[task]
            self.event(task, "Operator " + operator + " retired lane " + lane["branch"]
                       + " (launch refused before any pull request or tag) for a fresh launch")
            self.save()
            return
        pull = self.remote.gh("pulls/" + str(number))
        if pull.get("head", {}).get("ref") != lane["branch"]:
            raise ValueError("Pull request #" + str(number) + " is not on lane branch " + lane["branch"])
        if pull.get("state") != "closed" or pull.get("merged") or pull.get("merged_at"):
            raise ValueError("Close pull request #" + str(number) + " without merging before retiring its lane")
        # Closing a pull request does not stop Cursor: retire only when nothing on it can still run or start one.
        comments = self.remote.tag_comments(number)
        working = [c["id"] for c in comments if c["user"]["login"] == TAG_BOT and TAG_WORKING in (c.get("body") or "")]
        if working:
            # Saved on the newest unfinished run, so a later attempt still waits for it even if the comment goes.
            unfinished = [r for r in lane["runs"] if not r.get("published")]
            if unfinished and not self.dry:
                acks = unfinished[-1].setdefault("acks", [])
                acks.extend(a for a in working if a not in acks)
                self.remote.store(registry)
            raise ValueError("Cursor still says it is taking a look on pull request #" + str(number)
                             + "; retire the lane once it finishes")
        # A saved acknowledgement of an unpublished run counts as Cursor still working unless it is still on the
        # pull request and edited past "Taking a look"; a deleted one can't show that Cursor stopped.
        bodies = {c["id"]: c.get("body") or "" for c in comments if c["user"]["login"] == TAG_BOT}
        live = [a for r in lane["runs"] if not r.get("published") for a in r.get("acks", [])
                if a not in bodies or TAG_WORKING in bodies[a]]
        if live:
            raise ValueError("Cursor's acknowledgement " + str(live[0]) + " on pull request #" + str(number) + " is gone "
                             "or still says it is taking a look, so Cursor may still be running; retire the lane "
                             "once its agent has stopped")
        open_runs = {r["id"] for r in lane["runs"] if not r.get("published")}
        marks = [m for rid in open_runs for m in ("<!-- togavsu-lane-run: " + rid + " -->", TAG_REREQUEST_MARK.format(id=rid))]
        tags = [c for c in comments if c["user"]["login"] == TAG_AUTHOR and any(m in (c.get("body") or "") for m in marks)]
        if self.dry:
            print("WOULD retire " + task + " lane " + lane["branch"] + " (pull request #" + str(number) + " closed, "
                  + str(len(tags)) + " open tag(s) deleted)", flush=True)
            return
        for tag in tags:  # An open tag deleted can't start a late Cursor run on the retired branch.
            try:
                self.remote.gh("issues/comments/" + str(tag["id"]), "DELETE")
            except RuntimeError as error:
                if "HTTP 404" not in str(error):
                    raise ValueError("Could not delete tag " + str(tag["id"]) + " on pull request #" + str(number)
                                     + "; the lane stays: " + str(error)[-200:]) from error
        lane["retired"] = {"time": now(), "operator": operator, "pr": number}
        self.remote.store(registry)
        self.state.setdefault("retired_records", {}).setdefault(task, []).append(
            {"time": now(), "operator": operator, "reason": "Lane retired; pull request #" + str(number)
             + " closed without merge", "record": record})
        del self.tasks[task]
        self.event(task, "Operator " + operator + " retired lane " + lane["branch"] + " (pull request #"
                   + str(number) + " closed without merge) for a fresh launch")
        self.save()

    def flag_volume(self, record):
        # Soft supervision signal only: corrections and observation continue.
        threshold = self.plan.get("correction_attention_threshold", DEFAULT_CORRECTION_ATTENTION)
        if record.get("correction_volume", 0) >= threshold and not record.get("stalled"):
            record["stalled"] = {"kind": "high_correction_volume", "reason": "Assignment has had "
                + str(record["correction_volume"]) + " corrections; integration lead should check for a reworded repeated "
                "finding. Corrections continue until the per-assignment ceiling"}

    def reset_fixed_problems(self, task, record, kinds, evidence):
        # Fixed-key budgets count consecutive repeats; progress starts a new streak.
        windows = record.get("repair_problems", {})
        reset = []
        for kind in kinds:
            fingerprint = problem_fingerprints(kind)[0]
            found = windows.pop(fingerprint, None) is not None
            if record.get("repair_window", {}).get("fingerprint") == fingerprint:
                record.pop("repair_window")
                found = True
            if record.get("stalled", {}).get("kind") == "no_progress" and record["stalled"].get("fingerprint") == fingerprint:
                record.pop("stalled")
            if found:
                reset.append(kind)
        if reset:
            self.event(task, "Progress (" + evidence + ") reset consecutive budget for " + ", ".join(reset))

    def pr_for(self, record, snapshot):
        if record.get("pr"):
            return self.remote.gh("pulls/" + str(record["pr"]))
        for branch in snapshot.get("git", {}).get("branches", []):
            url = branch.get("prUrl", "")
            match = re.fullmatch(r"https://github.com/CharitonMedia/togavsu/pull/(\d+)", url)
            if match:
                record["pr"] = int(match.group(1))
                self.save()
                return self.remote.gh("pulls/" + str(record["pr"]))
            if branch.get("branch"):
                query = "pulls?state=all&head=CharitonMedia:" + urllib.parse.quote(branch["branch"], safe="")
                prs = self.remote.gh(query)
                if len(prs) == 1:
                    record["pr"] = prs[0]["number"]
                    self.save()
                    return prs[0]
        return None

    def published_result_ready(self, record, snapshot):
        return snapshot["status"] == "FINISHED"

    def process(self, spec, record, snapshot, main):
        validate_snapshot(snapshot)  # Direct callers cannot bypass the observation boundary.
        observe_dispatch(record, snapshot)
        task = spec["id"]
        if not self.approved_assignment(spec, record):
            record["waiting"] = "HOLD: missing or changed approved acceptance contract"
            self.save()
            return False
        if record.get("halted") == LEGACY_REPAIR_HALT:
            record.setdefault("recovered_halts", []).append({"reason": record.pop("halted"), "time": now()})
            self.event(task, "Recovered obsolete lifetime correction cap; history retained, bounded recovery policy applies")
            self.save()
        stopped = record.get("halted") or ""
        if stopped == LEGACY_REVIEW_HALT or stopped.startswith("Review unavailable after retry: "):
            record.setdefault("recovered_halts", []).append({"reason": record.pop("halted"), "time": now()})
            self.event(task, "Recovered obsolete review halt; check again for a valid review")
            self.save()
        if record.get("intent"):
            # No acknowledgement survived. The snapshot may be any older run,
            # not just previous_run, so it cannot establish delivery identity.
            record["waiting"] = "Integration lead must verify delivery and reconcile the existing intent; no replay"
            if not record.get("halted"):
                self.halt(task, record, "Delivery outcome uncertain; no automatic replay")
            return False
        if unobserved_run(record, snapshot):
            record["waiting"] = "Await observation of acknowledged Cursor run; no duplicate prompt"
            # Legacy records have no dispatch time. Start an honest inspection
            # clock on first uncertainty instead of inventing a historical time.
            since = record.get("last_dispatch_at") or record.setdefault("dispatch_visibility_since", now())
            if age(since) >= 900:
                record["stalled"] = {"kind": "run_observation", "reason":
                    "Acknowledged Cursor run not observed within 15 minutes; inspect existing run, do not replay"}
            return False
        record.pop("dispatch_visibility_since", None)
        if record.get("stalled", {}).get("kind") == "run_observation":
            record.pop("stalled")
            record.pop("waiting", None)
        if record.get("halted") or record.get("completed"):
            return False
        self.notice_reroutes(task, record)  # A switch from any path, announced once and commented once a PR exists.
        self.flag_volume(record)
        record["agent_status"] = snapshot["status"]
        if not record.get("expected_branch"):
            branches = snapshot.get("git", {}).get("branches", [])
            if len(branches) == 1 and branches[0].get("repoUrl", "").removeprefix("https://").rstrip("/") == "github.com/" + REPO:
                record["expected_branch"] = branches[0]["branch"]
                self.save()
        if snapshot["status"] in ACTIVE:
            run_id = snapshot.get("run_id")
            if not isinstance(run_id, str) or not run_id:
                run_id = None
            record["waiting"] = ("Cursor run active; awaiting completion" if run_id else
                "Cursor run active; run ID unavailable; original observation deadline retained")
            watch = record.setdefault("active_watch", {"run_id": run_id, "since": now()})
            if run_id and watch.get("run_id") and watch["run_id"] != run_id:
                watch = record["active_watch"] = {"run_id": run_id, "since": now()}
                if record.get("stalled", {}).get("kind") == "active_run":
                    record.pop("stalled")
            elif run_id and not watch.get("run_id"):
                watch["run_id"] = run_id  # Binding an unknown run does not prove a new run started.
            watch["observed_run_id"] = run_id
            if (age(watch["since"]) >= self.plan.get("active_run_timeout_seconds", 1800)
                    and record.get("stalled", {}).get("kind") in {None, "active_run", "high_correction_volume"}):
                record["stalled"] = {"kind": "active_run", "reason":
                    "Cursor run exceeded observation deadline; integration lead must inspect this run before any replacement",
                    "run_id": watch["run_id"], "since": watch["since"]}
            return False
        record.pop("active_watch", None)
        if record.get("stalled", {}).get("kind") == "active_run":
            record.pop("stalled")
        if self.published_result_ready(record, snapshot):
            self.reset_fixed_problems(task, record, ["interrupted"], "run finished")
        if not self.published_result_ready(record, snapshot) and snapshot.get("limit"):
            self.roll_over(task, record, snapshot)
            return False
        if not self.published_result_ready(record, snapshot):
            self.followup(task, record, snapshot, "interrupted:" + str(snapshot.get("run_id")),
                "Your previous run ended with status " + str(snapshot["status"]) + ". Resume the same assignment and branch, "
                "diagnose the interruption, finish tests and PR evidence, and push. Do not merge or bypass gates.")
            return False
        pr = self.pr_for(record, snapshot)
        if not pr:
            self.followup(task, record, snapshot, "missing-pr:" + str(snapshot.get("run_id")),
                "Your run finished without a discoverable pull request. Complete your assigned work, tests and push, "
                "then open the PR on the same branch. Report genuine blockers. Do not merge or bypass checks.")
            return False
        self.reset_fixed_problems(task, record, ["missing-pr"], "PR found")
        if not record.get("expected_branch") or pr["head"].get("ref") != record["expected_branch"]:
            self.halt(task, record, "PR branch does not match the branch pinned to this Cursor assignment")
            return False
        if any(other != task and value.get("pr") == pr["number"] for other, value in self.tasks.items()):
            self.halt(task, record, "PR is already assigned to another task")
            return False
        if pr["head"]["repo"]["full_name"] != REPO or pr["base"]["ref"] != self.base:
            self.halt(task, record, "Unexpected PR repository or target branch")
            return False
        head, number = pr["head"]["sha"], pr["number"]
        credited = (snapshot or {}).get("validated_head")
        if credited and credited != head:
            # A tag lane's head is reviewed and merged only as the head its request ID check covered.
            record["waiting"] = "PR head " + head[:12] + " is not the head credited to its Cursor request"
            return False
        if record.get("last_submission", {}).get("head") != head:
            if record.get("last_submission"):
                self.reset_fixed_problems(task, record, FIXED_PROBLEMS, "new PR head")
            record.pop("merge_blocked", None)  # A held merge belongs to one head only.
            record.pop("review_hold", None)
            if record.get("stalled", {}).get("kind") == "merge_blocked":
                record.pop("stalled")
            record["last_submission"] = {"head": head, "observed_at": now()}
        if record.get("merge_intent", {}).get("result_sha"):
            return self.verify_merge(task, record, pr)  # Reconcile, never resubmit an accepted merge.
        if pr.get("merged"):
            # Merged work is a bounded dependency, never a declaration of product/phase acceptance.
            if not record.get("merge_intent") or record["merge_intent"]["head"] != head:
                self.halt(task, record, "PR merged outside this controller; verify evidence before adopting completion")
                return False
            return self.verify_merge(task, record, pr)
        if pr["state"] != "open":
            self.halt(task, record, "Assignment PR closed without merge")
            return False
        expected_label = "togavsu-task:" + task
        task_labels = [label["name"] for label in pr.get("labels", []) if label["name"].startswith("togavsu-task:")]
        review_task = "unassigned" if spec.get("existing_pr") else task
        if task_labels and (review_task == "unassigned" or task_labels != [expected_label]):
            self.halt(task, record, "PR assignment label contradicts pinned task identity")
            return False
        if not task_labels and review_task != "unassigned":
            def bind_label():
                try:
                    self.remote.gh("labels/" + urllib.parse.quote(expected_label, safe=""))
                except RuntimeError as error:
                    if "HTTP 404" not in str(error):
                        raise
                    self.remote.gh("labels", "POST", {"name": expected_label, "color": "1d76db"})
                self.remote.gh("issues/" + str(number) + "/labels", "POST", {"labels": [expected_label]})
            self.effect("bind task label on PR " + str(number), bind_label)
            record["waiting"] = "Assignment label added; await task-bound Codex review"
            return False
        try:
            changed_files = self.remote.changed_files(number)
        except ValueError as error:
            self.halt(task, record, str(error))
            return False
        for file in changed_files:
            paths = {file["filename"], file.get("previous_filename", "")}
            if paths & PROTECTED or any(p.startswith(("deploy/controller/", ".cursor/")) for p in paths):
                self.halt(task, record, "Worker changed protected control-plane file; requires independent control-plane review")
                return False
        if pr.get("draft"):
            self.followup(task, record, snapshot, "draft:" + head,
                "Your assignment is still a draft PR. Resolve its remaining bounded blockers, run tests and mark it ready "
                "when complete. Do not claim product acceptance or merge. Report an actual external blocker explicitly.")
            return False
        self.reset_fixed_problems(task, record, ["draft"], "PR ready")
        comparison = self.remote.gh("compare/" + main + "..." + head)
        if comparison["behind_by"]:
            if record.get("updated_for") == [head, main]:
                record.setdefault("update_requested_at", now())
                elapsed = (dt.datetime.now(dt.timezone.utc) - dt.datetime.fromisoformat(record["update_requested_at"])).total_seconds()
                if elapsed > 900:
                    self.halt(task, record, "Accepted branch update did not advance the head within 15 minutes")
                    return False
            if pr.get("mergeable") is None:
                return False
            if pr.get("mergeable") is False and self.lane_worker(record) == "codex":
                # The Codex sandbox can't write .git and its packaging makes single-parent commits, so a Codex
                # lane has no way to publish a merge of the target.
                self.halt(task, record, "Codex lane conflicts with " + self.base + " and cannot publish a merge; "
                          "the integration lead resolves it")
                return False
            if pr.get("mergeable") is False:
                self.followup(task, record, snapshot, "conflict:" + head + ":" + main,
                    "Merge origin/" + self.base + " into your existing PR branch and resolve integration conflicts, preserving both sides' "
                    "requirements, tests and debt entries. You may edit shared files solely to reconcile this integration. "
                    "Run complete applicable tests, refresh the ORIGINAL PR body with current revision/results, commit and push. "
                    "Do not force-push, merge the PR, weaken checks or discard another domain's work.", repair=False)
            elif self.tag_lane(record):
                # GitHub's branch update makes a merge commit no request ID can be put on, so a tag lane's agent
                # merges the target itself, under the request ID of the follow-up that asks it to.
                self.followup(task, record, snapshot, "behind:" + head + ":" + main,
                    "Merge origin/" + self.base + " into your existing PR branch with a merge commit. Run complete "
                    "applicable tests, commit and push. Do not force-push, rebase, merge the PR or weaken checks.", repair=False)
            elif record.get("updated_for") != [head, main]:
                if not self.dry:
                    record["updated_for"] = [head, main]
                    record["update_requested_at"] = now()
                    self.save()  # A lost update response must still have a bounded deadline.
                self.effect("update branch PR " + str(number), lambda: self.remote.gh("pulls/" + str(number) + "/update-branch",
                    "PUT", {"expected_head_sha": head}))
                self.event(task, "Refresh branch against " + self.base + "; await fresh tests and Codex")
            return False
        checks = self.remote.checks(head)
        existing_protection = self.remote.gh("branches/" + self.base + "/protection")
        required = REQUIRED | set(spec.get("required_checks", [])) | set(
            (existing_protection.get("required_status_checks") or {}).get("contexts", []))
        if not required <= checks.keys() or any(c["status"] != "completed" for c in checks.values()):
            record["waiting"] = "Checks pending for " + head
            if record.get("check_wait", {}).get("head") != head:
                record["check_wait"] = {"head": head, "since": now()}
            elapsed = (dt.datetime.now(dt.timezone.utc) - dt.datetime.fromisoformat(record["check_wait"]["since"])).total_seconds()
            missing = sorted(required - checks.keys())
            if missing and elapsed > 900 and checks and all(c["status"] == "completed" for c in checks.values()):
                if getattr(self, "enforce_acceptance_locks", False):
                    self.hold_review(record, head, "Missing CI contexts require integration-lead attribution; no automatic correction")
                    return False
                self.followup(task, record, snapshot, "missing-checks:" + head,
                    "Your PR is missing required executable CI jobs: " + ", ".join(missing) + ". Wire the actual tests into CI, "
                    "run them and push on the same branch. Do not add placeholder success jobs or weaken required checks.",
                    problem={"missing_checks": missing})
            elif missing and elapsed > 5400:
                # Only a required check that never reported halts the task. A check that is still
                # running is left to finish; GitHub's own job limit is the only cap on its runtime.
                self.halt(task, record, "Required CI missing for 90 minutes; no merge or duplicate job launch")
            return False
        record.pop("waiting", None)
        record.pop("check_wait", None)
        codex = checks["Codex checkpoint"]
        try:
            report, context = self.remote.review(codex)
            validate_review(report, context, pr, main, review_task)
        except ReviewPending:
            record["waiting"] = "Codex workflow attempt queued or running"
            return False
        except ReviewSuperseded as error:
            self.wait_for_review(record, pr, str(error))
            return False
        except (ValueError, KeyError, RuntimeError, subprocess.TimeoutExpired, zipfile.BadZipFile):
            self.hold_review(record, head, UNAVAILABLE_REVIEW)
            return False
        record.pop("review_hold", None)
        record.pop("evidence_wait", None)
        locked = getattr(self, "enforce_acceptance_locks", False)
        if locked and (not re.fullmatch(r"[0-9a-f]{64}", report.get("contract_digest", ""))
                       or report["contract_digest"] != context.get("contract_digest")
                       or (spec.get("existing_pr") and report["contract_digest"] != spec.get("contract_digest"))):
            self.hold_review(record, head, "HOLD: review does not attest to an approved acceptance lock")
            return False
        if report["verdict"] == "fail":
            if locked and any(f.get("kind") == "regression" for f in report["findings"]):
                self.hold_review(record, head, "New regression evidence requires owner disposition; no automatic correction")
                return False
            if locked:
                if any(f.get("kind") == "scope" for f in report["findings"]):
                    instruction = "Remove or split only the unauthorized scope identified below. Do not repair or add tests for removed features."
                else:
                    instruction = "Resolve only the failed locked acceptance criteria below. Do not add requirements, tests outside the approved contract, or unrelated fixes."
                self.followup(task, record, snapshot, "review:" + head,
                    "Independent checkpoint returned your existing PR #" + str(number) + ". " + instruction +
                    " Keep the assignment and approved tests fixed, report actual results, and do not merge.\n\n" + json.dumps(report),
                    problem=review_problem(report["findings"]))
                return False
            self.followup(task, record, snapshot, "review:" + head,
                "Independent Codex checkpoint failed for your existing PR #" + str(number) + ". Resolve ALL findings below "
                "with regression tests on the SAME branch. Preserve PRD scope. Do not merge or weaken gates. "
                "Rerun the complete applicable test suite and REWRITE THE ORIGINAL PR BODY with the tested revision, current "
                "commands/results and per-finding resolutions. New pushes automatically rerun review.\n\n" + json.dumps(report),
                problem=review_problem(report["findings"]))
            return False
        failures = self.remote.test_failures(checks)
        infra = self.remote.infrastructure_failures(failures) if failures else {}
        if failures and {f["name"] for f in failures} <= set(infra):
            # Every failure is CI infrastructure: no fix pass can help.
            self.hold_infrastructure(task, record, head, infra)
            return False
        if record.pop("infra_hold", None) and record.get("stalled", {}).get("kind") == "infrastructure":
            record.pop("stalled")
            self.event(task, "Infrastructure hold cleared on " + head)
        if failures:
            if locked:
                self.hold_review(record, head, "CI failed: integration lead must attribute failure to a locked criterion or concrete regression; no automatic correction")
                return False
            code = [f for f in failures if f["name"] not in infra]
            aside = ("" if not infra else " These checks also failed because CI could not reach a server; they are not "
                     "yours to fix and will rerun: " + ", ".join(sorted(infra)) + ".")
            self.followup(task, record, snapshot, "tests:" + head,
                "Codex review passed, but CI failed on your existing PR #" + str(number) + ". Read the failing Actions logs, "
                "fix the causes with regression tests, rerun all applicable tests and update original PR evidence. "
                "Do not bypass checks or merge. Failures: " + json.dumps(code) + aside,
                problem={"failed_checks": sorted(c["name"] for c in code)})
            return False
        if codex.get("conclusion") != "success":
            self.halt(task, record, "Passing review artifact conflicts with failed checkpoint status")
            return False
        if spec.get("report_path"):
            try:
                data = self.remote.gh("contents/" + spec["report_path"] + "?ref=" + head)
                evidence = json.loads(base64.b64decode(data["content"]))
                self.validate_evidence(spec, evidence, head)
            except (ValueError, KeyError, TypeError, RuntimeError) as error:
                if isinstance(error, RuntimeError) and "HTTP 404" not in str(error):
                    raise  # Transient control failures are not implementation defects.
                self.followup(task, record, snapshot, "phase-evidence:" + head,
                    "Your required integration report " + spec["report_path"] + " is invalid: " + str(error) +
                    ". Complete the assigned integration and actual tests, record honest results and push. "
                    "Never fabricate acceptance or change a failed result to pass. Report external blockers explicitly.",
                    problem={"phase_evidence": str(error)})
                return False
        protection = self.remote.gh("branches/" + self.base + "/protection")
        required_config = protection.get("required_status_checks") or {}
        if not (protection_enforces_checkpoints(protection) and self.admins_accepted(protection)):
            self.halt(task, record, PROTECTION_HALT)
            return False
        # Required product jobs must be enforced by GitHub, not just a stale local snapshot.
        enforced = set(required_config.get("contexts", []))
        required |= enforced
        if not required <= enforced:
            prior = {c["context"]: c for c in required_config.get("checks", [])}
            bindings = [dict(prior.get(name, {"context": name, "app_id": -1})) for name in sorted(enforced | required)]
            for binding in bindings:
                if binding["context"] in REQUIRED | set(spec.get("required_checks", [])):
                    binding["app_id"] = APP_ID
            if self.dry:
                self.effect("enforce product checks " + task, lambda: None)
            else:
                self.remote.gh("branches/" + self.base + "/protection/required_status_checks", "PATCH", {"strict": True, "checks": bindings})
                protection = self.remote.gh("branches/" + self.base + "/protection")
                if not required <= set(protection["required_status_checks"].get("contexts", [])):
                    self.halt(task, record, "GitHub did not enforce task-required product checks")
                    return False
        current_checks = self.remote.checks(head)
        if (not required <= current_checks.keys() or any(not check_satisfied(c)
                for c in current_checks.values()) or current_checks["Codex checkpoint"]["id"] != codex["id"]):
            record["waiting"] = "Checks changed during final refresh; await current results"
            return False
        # Final metadata refresh follows product-check enforcement and observation.
        fresh = self.remote.gh("pulls/" + str(number))
        current_main = self.remote.gh("git/ref/heads/" + self.base)["object"]["sha"]
        if (fresh.get("base", {}).get("ref") != self.base
                or fresh.get("head", {}).get("ref") != record["expected_branch"]):
            self.halt(task, record, "PR was retargeted or its pinned branch changed during final refresh")
            return False
        if fresh["head"]["sha"] != head or current_main != main:
            return False
        try:
            validate_review(report, context, fresh, main, review_task)
        except ReviewSuperseded as error:
            self.wait_for_review(record, fresh, str(error))
            return False
        blocked = record.get("merge_blocked")
        if blocked and blocked["head"] != head:
            record.pop("merge_blocked")  # A new head is a new merge candidate.
            if record.get("stalled", {}).get("kind") == "merge_blocked":
                record.pop("stalled")
            blocked = None
        if blocked and blocked.get("held"):
            seen = [fresh.get("mergeable_state"), fresh.get("updated_at")]
            if seen[0] in MERGE_HOLD_STATES or seen == blocked.get("held_on"):
                record["waiting"] = "Merge held after repeated GitHub refusals; await a change to the pull request"
                return False
            # The pull request changed since the hold (threads resolved, review given): one more attempt.
            blocked.pop("held")
            blocked["attempts"] = MERGE_REFUSAL_LIMIT - 1
            if record.get("stalled", {}).get("kind") == "merge_blocked":
                record.pop("stalled")
            self.event(task, "Pull request state changed to " + str(fresh.get("mergeable_state")) + "; retrying held merge once")
        if not protection.get("enforce_admins", {}).get("enabled"):
            gaps = self.bypass_gaps(protection, number, head)
            if gaps:
                record["waiting"] = "Admin enforcement is off; the controller will not merge past " + ", ".join(gaps)
                return False
        if self.dry:
            self.effect("protected merge PR " + str(number), lambda: None)
            return True
        record["merge_intent"] = {"head": head, "base": main, "time": now()}
        self.save()
        try:
            result = self.remote.gh("pulls/" + str(number) + "/merge", "PUT", {"sha": head, "merge_method": "squash"})
        except RuntimeError as error:
            if not MERGE_REFUSED.search(str(error)):
                raise
            result = {"merged": False, "message": " ".join(str(error).split())[-300:]}
        if not result.get("merged"):
            self.merge_refused(task, record, head, number, result.get("message") or "GitHub did not permit merge", fresh)
            return False
        record["merge_intent"]["result_sha"] = result["sha"]
        self.save()
        return self.verify_merge(task, record, self.remote.gh("pulls/" + str(number)))

    def hold_infrastructure(self, task, record, head, found):
        # Every failed check is CI infrastructure: rerun the failed jobs once, then hold and email.
        hold = record.get("infra_hold")
        if not hold or hold.get("head") != head:
            hold = record["infra_hold"] = {"head": head, "reruns": 0}
        names = ", ".join(sorted(found))
        if hold["reruns"] < 1:
            hold["reruns"] += 1
            self.save()
            for run_id in sorted({run for run, _ in found.values()}):
                self.effect("rerun failed jobs " + run_id, lambda run_id=run_id: self.remote.gh(
                    "actions/runs/" + run_id + "/rerun-failed-jobs", "POST"))
            self.event(task, "CI could not reach a server it needs (" + names + "); reran once, no correction sent")
        else:
            line = next(iter(found.values()))[1]
            record["stalled"] = {"kind": "infrastructure", "head": head, "reason":
                "CI could not reach a server it needs, twice on the same revision (" + names + "): " + line
                + ". The code is not the cause, so no fix pass is sent."}
            record.pop("waiting", None)
            self.save()

    def merge_refused(self, task, record, head, number, reason, fresh):
        # Protections stay in force; a refusal on a second cycle holds retries and alerts.
        blocked = record.get("merge_blocked")
        if not blocked or blocked["head"] != head:
            blocked = record["merge_blocked"] = {"head": head, "since": now(), "attempts": 0}
        blocked.update(attempts=blocked["attempts"] + 1, reason=reason, last=now())
        self.event(task, "GitHub refused merge of PR #" + str(number) + " (attempt " + str(blocked["attempts"]) + "): " + reason)
        if blocked["attempts"] >= MERGE_REFUSAL_LIMIT:
            # Remember what GitHub showed at the hold, so the same state never releases it twice.
            blocked.update(held=True, held_on=[fresh.get("mergeable_state"), fresh.get("updated_at")],
                           holds=blocked.get("holds", 0) + 1)
            record["stalled"] = {"kind": "merge_blocked", "head": head, "hold": blocked["holds"], "reason": "GitHub refused to merge PR #"
                + str(number) + " on " + str(blocked["attempts"]) + " controller cycles: " + reason
                + ". Merge retries are held until the pull request changes"}
        self.save()

    def verify_merge(self, task, record, pr):
        if pr.get("base", {}).get("ref") != self.base:
            self.halt(task, record, "Merge target changed; refusing dependency completion outside " + self.base)
            return False
        intent = record["merge_intent"]
        merged = intent.get("result_sha", pr.get("merge_commit_sha"))
        visible = pr.get("merged") and pr.get("merge_commit_sha") == merged and pr["head"]["sha"] == intent["head"]
        current_main = self.remote.gh("git/ref/heads/" + self.base)["object"]["sha"]
        on_main = merged == current_main
        if visible and not on_main and isinstance(merged, str) and re.fullmatch(r"[0-9a-f]{40}", merged):
            graph = self.remote.gh("compare/" + merged + "..." + current_main)
            on_main = graph.get("status") in {"ahead", "identical"} and graph.get("behind_by") == 0
        if not visible or not on_main:
            record.setdefault("merge_verify_since", now())
            elapsed = (dt.datetime.now(dt.timezone.utc) - dt.datetime.fromisoformat(record["merge_verify_since"])).total_seconds()
            record["waiting"] = "Await verified merge commit on " + self.base + "; dependencies remain blocked"
            if elapsed > 900:
                self.halt(task, record, "Merge response could not be verified on " + self.base + " within 15 minutes")
            self.save()
            return False
        record["completed"] = {"pr": pr["number"], "merge_sha": merged, "head": intent["head"], "report": pr["html_url"]}
        record.pop("stalled", None)
        record.pop("merge_blocked", None)
        self.reset_fixed_problems(task, record, FIXED_PROBLEMS, "verified merge")
        self.state["last_productive_progress"] = {"time": now(), "task": task, "merge_sha": merged}
        self.event(task, "Verified protected merge on " + self.base + ": " + merged)
        self.save()
        return True

    def hold_review(self, record, head, reason):
        record["review_hold"] = {"head": head, "reason": reason}
        record["waiting"] = reason

    def wait_for_review(self, record, pr, reason):
        signature = hashlib.sha256(json.dumps({"head": pr["head"]["sha"], "body": pr.get("body"),
            "title": pr.get("title") or "", "labels": pr.get("labels", [])}, sort_keys=True).encode()).hexdigest()
        if record.get("evidence_wait", {}).get("signature") != signature:
            record["evidence_wait"] = {"signature": signature, "since": now()}
        record["waiting"] = reason + "; await fresh matching Codex review"
        elapsed = (dt.datetime.now(dt.timezone.utc) - dt.datetime.fromisoformat(record["evidence_wait"]["since"])).total_seconds()
        if elapsed > 5400:
            self.hold_review(record, pr["head"]["sha"],
                             "The current pull request has waited over 90 minutes for a matching Codex review.")

    def validate_evidence(self, spec, evidence, head):
        if not isinstance(evidence, dict):
            raise ValueError("Integration evidence must be a JSON object")
        if evidence.get("task_id") != spec["id"] or evidence.get("status") != "pass":
            raise ValueError("Integration report absent or not passing")
        tests = evidence.get("tests")
        if not isinstance(tests, list) or not tests or any(
                not isinstance(t, dict) or type(t.get("exit_code")) is not int or t["exit_code"] != 0
                or not isinstance(t.get("command"), str) or not t["command"].strip() for t in tests):
            raise ValueError("Missing or failed actual test commands")
        passed, pending = evidence.get("passed_acceptance_ids"), evidence.get("pending_acceptance_ids")
        if not isinstance(passed, list) or not isinstance(pending, list) or any(
                not isinstance(x, str) for x in passed + pending):
            raise ValueError("Acceptance inventory missing")
        if (len(set(passed)) != len(passed) or len(set(pending)) != len(pending)
                or set(passed) & set(pending) or set(passed) | set(pending) != set(spec["acceptance_ids"])):
            raise ValueError("Acceptance inventory is incomplete, overlapping or unknown")
        if spec.get("full_acceptance") and (pending or set(passed) != set(spec["acceptance_ids"])):
            raise ValueError("Full release acceptance still pending")
        required_cases = spec.get("phase_acceptance", {})
        cases = evidence.get("phase_cases")
        if not required_cases or not isinstance(cases, list) or len(cases) != len(required_cases):
            raise ValueError("Assigned phase case coverage missing")
        seen = set()
        for case in cases:
            if not isinstance(case, dict):
                raise ValueError("Phase case must be a JSON object")
            key = case.get("id")
            if key not in required_cases or key in seen:
                raise ValueError("Unknown or duplicate phase case")
            seen.add(key)
            if (case.get("status") != "pass" or type(case.get("exit_code")) is not int or case["exit_code"] != 0
                    or not isinstance(case.get("command"), str) or not case["command"].strip()
                    or set(case.get("acceptance_ids", [])) != set(required_cases[key])):
                raise ValueError("Phase case not passed with its assigned acceptance mapping")
        tested = evidence.get("tested_revision", "")
        if not isinstance(tested, str) or not re.fullmatch(r"[0-9a-f]{40}", tested):
            raise ValueError("Tested code revision missing")
        if tested != head:
            comparison = self.remote.gh("compare/" + tested + "..." + head)
            files = comparison.get("files", [])
            if ("files" not in comparison or comparison.get("status") not in {"ahead", "identical"} or comparison.get("behind_by") != 0
                    or len(files) >= 300 or any(not f["filename"].startswith("docs/build/reports/")
                    or (f.get("previous_filename") and not f["previous_filename"].startswith("docs/build/reports/")) for f in files)):
                raise ValueError("Tested revision is stale: code changed after the tests")

    def approved_assignment(self, spec, record):
        if not getattr(self, "enforce_acceptance_locks", False):
            return True
        try:
            data = self.remote.gh("contents/docs/build/acceptance-locks.json?ref=main")
            registry = json.loads(base64.b64decode(data["content"]))
            task = spec["id"]
            number = record.get("pr")
            held_prs = {223, 269, 313, 318, 362, 363, 364, 365, 366, 408, 409, 410, 411, 415}
            entry = registry["contracts"].get("pr:" + str(number))
            if number in held_prs and not entry:
                return False
            if record.get("submitted") and not number and not record.get("acceptance_authorized"):
                return False
            entry = entry or registry["contracts"].get("task:" + task, {})
            actual = hashlib.sha256(json.dumps(spec, sort_keys=True, separators=(",", ":"),
                                               ensure_ascii=False).encode()).hexdigest()
            expected = entry.get("assignment_digest") if entry else registry["task_digests"].get(task)
            if registry["version"] != 1 or expected != actual:
                return False
            if entry:
                return (entry.get("repo") == REPO and entry.get("approved_by") == "Patrick Nolan"
                        and bool(entry.get("approval_ref")) and bool(entry.get("criteria")))
            return bool(registry.get("task_contracts", {}).get(task, {}).get("criteria"))
        except (ValueError, KeyError, RuntimeError, TypeError, subprocess.TimeoutExpired):
            return False

    def launch_dependencies_ready(self, spec):
        return all(self.tasks.get(dep, {}).get("completed") for dep in spec["depends_on"])

    def existing_pr_prompt(self, spec, prompt):
        return prompt

    def launch(self, spec, main):
        task = spec["id"]
        if self.occupied >= self.plan["max_implementation_agents"]:
            return
        record = self.tasks.setdefault(task, {"agent_id": "bc-" + str(uuid.uuid4()), "starting_sha": main, "repair_count": 0})
        if not self.approved_assignment(spec, record):
            record["waiting"] = "HOLD: missing or changed approved acceptance contract"
            record["launch_unsent"] = True
            self.save()
            return
        if getattr(self, "enforce_acceptance_locks", False):
            record["acceptance_authorized"] = True
        self.occupied += 1
        # This attempt may reach a worker even if its answer is lost, so it is no longer known unsent.
        record.pop("launch_unsent", None)
        self.save()
        prompt = ("Implement Togavsu assignment " + task + ". Read docs/build/AGENTS.md, the full togavsu-core-prd.md, "
            "docs/build/WORKFLOW.md and docs/build/AUTOMATION.md. "
            + (MODULES_PRD if spec.get("module_prd_sections") else "") + "Your exact approved assignment follows. "
            "Work in your isolated hosted workspace (a Cursor-hosted VM or a GitHub-hosted lane runner) on your own branch using synthetic data only. "
            "Implement working behavior with meaningful success/failure tests and honest pending criteria. "
            "Do not merge, push " + self.base + ", force-push or alter controller/gates/acceptance criteria. "
            "Commit/push explicit paths and open a ready PR when your bounded assignment is complete. "
            "Keep original PR body current with tested code revision and results.\n\n" + json.dumps(spec)
            + "\n\n" + CI_OWNERSHIP)
        if spec.get("existing_pr"):
            prompt = ("Existing approved Togavsu PR #" + str(spec["existing_pr"]) + " only. Read the trusted build rules "
                      "and apply the exact frozen numbered contract below. Evaluate the existing implementation first; "
                      "reuse exact-revision evidence and run only the smallest relevant tests. No new requirements, "
                      "private source, real client data, deployment, publication, direct push, new PR or control-file changes. "
                      "Report each locked ID, actual test commands/results and exact final commit SHA in the existing PR body. "
                      "Add READY FOR INDEPENDENT REVIEW only if all locked criteria are satisfied; otherwise report the blocker. "
                      "Commit bounded changes on local lane; the controller handles GitHub. Synthetic data only.\n\n"
                      + json.dumps(spec) + "\n\n" + CI_OWNERSHIP)
            prompt = self.existing_pr_prompt(spec, prompt)
        try:
            result = self.effect("launch " + task, lambda: self.remote.cursor("POST", "/agents", {
                "agentId": record["agent_id"], "name": "Togavsu " + task, "prompt": {"text": prompt},
                "repos": [{"url": "https://github.com/" + REPO, "startingRef": record["starting_sha"]}],
                "env": {"type": "cloud"}, "autoCreatePR": True, "workOnCurrentBranch": False}))
        except WorkersLimited as error:
            # Nothing was recorded or sent: every worker is at its usage limit. Launch on a later tick.
            self.occupied -= 1
            record["waiting"] = "Every build worker is at its usage limit; launch after " + error.until
            record["launch_unsent"] = True  # Known unsent: no worker is asked about this agent ID until it launches.
            self.save()
            return
        except DispatchRefused as error:
            # GitHub refused the first dispatch, so nothing was sent and no agent is on record. Retry the same
            # create with the same agent ID, up to three times, as for a refused follow-up. launch_refused marks
            # the record as known unsent, so later ticks hold no worker slot for it.
            self.occupied -= 1
            record["launch_refused"] = True
            return self.dispatch_refused(task, record, "launch", error)
        except urllib.error.HTTPError as error:
            if error.code != 409:
                raise
            agent = self.remote.cursor("GET", "/agents/" + record["agent_id"])
            if agent.get("id") != record["agent_id"] or not any(
                    r.get("url", "").rstrip("/") == "https://github.com/" + REPO for r in agent.get("repos", [])):
                raise ValueError("Conflicting agent ID does not identify this assignment repository")
            result = {"agent": agent}
        if not self.dry:
            record["submitted"] = True
            record.pop("launch_refusals", None)
            record.pop("launch_refused", None)
            record.pop("launch_unsent", None)
            record.pop("waiting", None)
            record["url"] = "https://cursor.com/agents/" + record["agent_id"]
            self.save()
        self.event(task, "Cloud assignment launched")

    def tick(self):
        if (self.dir / "STOP").exists():
            print("Paused by STOP file; no mutations", flush=True)
            return
        self.occupied, self.actions = 0, []
        self.state["tick"] += 1
        self.state["last_tick"] = now()
        self.state.pop("tick_error", None)
        self.state.pop("publication_error", None)
        try:
            self._tick()
        except Exception as error:
            self.state["tick_error"] = type(error).__name__ + ": " + str(error)[:1800]
            raise
        finally:
            threshold = self.plan.get("correction_attention_threshold", DEFAULT_CORRECTION_ATTENTION)
            attention = [task for task, rec in self.tasks.items() if not rec.get("completed")
                and (any(rec.get(field) for field in ("halted", "stalled", "review_hold", "last_error", "launch_uncertain", "intent"))
                    or rec.get("correction_volume", 0) >= threshold)]
            self.state["health"] = "needs_attention" if attention or self.state.get("tick_error") else "observing"
            if attention or self.state.get("tick_error"):
                self.state["last_result"] = "Needs supervision: " + (", ".join(attention) or "controller request failed")
            self.save()
            self.alert()
            self.send_rollover_notices()
            self.stage_reports()
            try:
                self.publish()
            except Exception as error:
                self.state["publication_error"] = type(error).__name__ + ": " + str(error)[:1800]
                self.state["health"] = "needs_attention"
                self.state["last_result"] += "; status publication failed"
                self.save()
                self.write_status()  # Local only. Never recursively retry the remote mutation.
                if not self.state.get("tick_error"):
                    raise  # Preserve an already-raised observation error, if any.
            else:
                if not self.state.get("tick_error") and not any(r.get("last_error") or r.get("launch_uncertain")
                        for r in self.tasks.values() if not r.get("completed")):
                    self.state["last_successful_tick"] = now()  # Control heartbeat only, never product progress.
                    self.save()

    def _tick(self):
        self.adopt()
        main = self.remote.gh("git/ref/heads/" + self.base)["object"]["sha"]
        specs = {t["id"]: t for t in self.plan["tasks"]}
        snapshots, unverified = {}, {}
        # Observe ALL workers before any dispatch; a later dictionary entry may already occupy a slot.
        for task, record in list(self.tasks.items()):
            if task not in specs or record.get("completed"):
                continue
            if record.get("launch_unsent") and not record.get("submitted"):
                continue  # Its launch found every worker limited and sent nothing; the launch step retries it.
            if not self.approved_assignment(specs[task], record):
                record["waiting"] = "HOLD: missing or changed approved acceptance contract"
                self.occupied += 1  # Do not assume an unapproved prior worker is idle.
                continue
            try:
                snapshot = self.remote.agent(record)
                validate_snapshot(snapshot)
                snapshots[task] = snapshot
                if not record.get("submitted"):
                    record["submitted"] = True  # Reconcile an uncertain idempotent create.
                    record.pop("launch_uncertain", None)
            except AgentNotFound as error:
                if (not record.get("submitted") and (not record.get("halted") or record.get("launch_refused"))
                        and not record.get("intent") and "last_dispatched_run" not in record):
                    # Only the agent endpoint can establish this case. Retry the
                    # original idempotent create with its existing durable ID.
                    record.pop("launch_uncertain", None)
                    continue
                self.occupied += 1  # A 404 does not prove a submitted worker stopped.
                record["last_error"] = str(error) + "; existing worker requires inspection"
                if not record.get("submitted"):
                    record["launch_uncertain"] = True
                if not record.get("halted"):
                    self.halt(task, record, "Cursor agent unavailable; verify existing worker before recovery")
                continue
            except Exception as error:
                # Includes run-endpoint 404 and every unknown observation outcome; a tag lane whose withdrawn run was
                # answered as its retry went out may have two Cursor agents working.
                self.occupied += getattr(error, "slots", 1)
                if not record.get("submitted"):
                    record["launch_uncertain"] = True
                record["last_error"] = observation_error(error)
                continue
            snapshot = snapshots[task]
            try:
                self.verify_dispatched_run(task, record, snapshot)
            except Exception as error:
                # The record stays unobserved: it keeps its slot and its PR stays blocked.
                unverified[task] = observation_error(error)
            observe_dispatch(record, snapshot)
            if snapshot["status"] in ACTIVE or record.get("intent") or unobserved_run(record, snapshot):
                self.occupied += 1
        for task, snapshot in snapshots.items():
            record = self.tasks[task]
            try:
                if self.process(specs[task], record, snapshot, main):
                    # Main changed: avoid acting against stale base on other PRs this tick.
                    record.pop("last_error", None)
                    self.state["last_result"] = "Merged " + task + "; re-evaluate next tick"
                    self.save()
                    return
                record.pop("last_error", None)
                if task in unverified:
                    record["last_error"] = unverified[task]
            except Exception as error:
                record["last_error"] = type(error).__name__ + ": " + str(error)[:1800]
                self.event(task, "Control error; no bypass: " + record["last_error"])
            self.save()
        for task, spec in specs.items():
            if self.occupied >= self.plan["max_implementation_agents"]:
                break
            record = self.tasks.get(task, {})
            if (record.get("submitted") or record.get("halted") or record.get("launch_uncertain")
                    or record.get("intent") or "last_dispatched_run" in record):
                continue
            if not self.launch_dependencies_ready(spec):
                continue
            if task in self.plan.get("held_tasks", []):
                continue  # Operator hold: launch only after Patrick approves this assignment.
            try:
                self.launch(spec, main)
            except Exception as error:
                self.tasks[task]["last_error"] = "Launch outcome unconfirmed: " + type(error).__name__
                self.event(task, "Launch not confirmed; durable agent ID retained: " + type(error).__name__)
                self.save()
        self.state["last_result"] = "Waiting for agents/checks or ready work"
        self.save()

    def watch_progress(self):
        # Track repeating control errors and unchanged task state between ticks.
        for task, rec in self.tasks.items():
            if rec.get("completed"):
                rec.pop("error_watch", None)
                rec.pop("idle_watch", None)
                continue
            error = rec.get("last_error")
            watch = rec.get("error_watch")
            if not error:
                rec.pop("error_watch", None)
            elif watch and watch["text"] == error:
                watch["ticks"] += 1
            else:
                rec["error_watch"] = {"text": error, "since": now(), "ticks": 1}
            digest = hashlib.sha256(json.dumps({f: rec.get(f) for f in PROGRESS_FIELDS}, sort_keys=True).encode()).hexdigest()
            if rec.get("idle_watch", {}).get("digest") != digest:
                rec["idle_watch"] = {"digest": digest, "since": now()}
        error = self.state.get("tick_error")
        watch = self.state.get("tick_error_watch")
        if not error:
            self.state.pop("tick_error_watch", None)
        elif watch and watch["text"] == error:
            watch["ticks"] += 1
        else:
            self.state["tick_error_watch"] = {"text": error, "since": now(), "ticks": 1}

    def alert_conditions(self):
        # Returns {condition key: (task, headline, detail, what the controller does now)}.
        idle_limit = self.plan.get("idle_alert_seconds", DEFAULT_IDLE_ALERT_SECONDS)
        found = {}
        for task, rec in self.tasks.items():
            if rec.get("completed"):
                continue
            if rec.get("halted"):
                found["halted:" + task + ":" + rec["halted"]] = (task, "Stopped", rec["halted"],
                    "It stays stopped until the integration lead clears it.")
            stalled = rec.get("stalled")
            if stalled:
                marker = stalled.get("fingerprint") or stalled.get("head") or stalled.get("run_id") or ""
                if stalled.get("hold"):
                    marker += ":" + str(stalled["hold"])  # A merge held again after its one retry alerts again.
                action = {"merge_blocked": "Merge retries are held until the pull request changes, for example when its "
                              "review threads are resolved or a new commit lands.",
                          "no_progress": "No more agent runs for this problem until the integration lead resumes it.",
                          "correction_ceiling": "No more corrections until the integration lead inspects it.",
                          "infrastructure": "No fix passes are sent while CI cannot reach its servers; the "
                              "controller clears this when the checks pass."}.get(
                              stalled["kind"], "Flagged for inspection; the controller keeps watching.")
                found["stalled:" + task + ":" + stalled["kind"] + ":" + marker] = (
                    task, "Stalled (" + stalled["kind"] + ")", stalled["reason"], action)
            review_hold = rec.get("review_hold")
            if review_hold:
                found["review_hold:" + task + ":" + review_hold["head"]] = (
                    task, "Codex review needs inspection", review_hold["reason"],
                    "The controller waits for a valid review without rerunning the check or sending a correction.")
            watch = rec.get("error_watch")
            if watch and watch["ticks"] >= ERROR_ALERT_TICKS:
                found["error:" + task + ":" + hashlib.sha256(watch["text"].encode()).hexdigest()] = (
                    task, "Same control error on " + str(watch["ticks"]) + " ticks", watch["text"],
                    "The controller keeps checking; nothing is pushed or merged while this error repeats.")
            idle = rec.get("idle_watch")
            if (idle and not rec.get("halted") and not stalled and not review_hold and rec.get("agent_status") not in ACTIVE
                    and age(idle["since"]) >= idle_limit):
                found["idle:" + task + ":" + idle["digest"]] = (
                    task, "No progress for " + str(int(age(idle["since"]) // 60)) + " minutes",
                    rec.get("waiting") or "No change in this assignment's state while no agent run was active.",
                    "The controller keeps watching; nothing has changed since " + idle["since"] + ".")
        watch = self.state.get("tick_error_watch")
        if watch and watch["ticks"] >= ERROR_ALERT_TICKS:
            found["tick-error:" + hashlib.sha256(watch["text"].encode()).hexdigest()] = (
                "controller", "Controller tick failed " + str(watch["ticks"]) + " times in a row", watch["text"],
                "Each tick stops at this error before doing any work.")
        return found

    def stage_reports(self):
        # Never raises. When a task marked stage_report merges, its PR's Stage report section is posted on the
        # tracking issue and emailed to alert_email, once each. A failed send is retried after ALERT_RETRY_SECONDS.
        if self.dry:
            return
        specs = {spec["id"]: spec for spec in self.plan.get("tasks", [])}
        to = alert_email(self.plan)
        for task, rec in self.tasks.items():
            done = rec.get("completed")
            if not done or not specs.get(task, {}).get("stage_report") or rec.get("stage_report_sent"):
                continue
            failure = rec.get("stage_report_failure")
            if failure and age(failure["time"]) < ALERT_RETRY_SECONDS:
                continue
            try:
                pr = self.remote.gh("pulls/" + str(done["pr"]))
                section = stage_report_section(pr.get("body") or "")
                body = ("The Togavsu build finished a stage: " + task + ", PR #" + str(done["pr"]) + ", merged as "
                        + str(done["merge_sha"]) + ".\n\n"
                        + (section or "The pull request has no Stage report section; the pull request is the record.")
                        + "\n\nhttps://github.com/" + REPO + "/pull/" + str(done["pr"])
                        + "\nController status: https://github.com/" + REPO + "/issues/1\n")
                if not rec.get("stage_report_posted"):
                    self.remote.gh("issues/1/comments", "POST", {"body": "Stage report: " + task + "\n\n" + body})
                    rec["stage_report_posted"] = now()
                    self.save()
                if to:
                    if self.mailer is None:
                        raise RuntimeError("No mailer configured for alert_email")
                    self.mailer.send(to, "Togavsu build stage done: " + task, body)
                rec["stage_report_sent"] = now()
                rec.pop("stage_report_failure", None)
                self.event(task, "Stage report posted and emailed")
            except Exception as error:
                rec["stage_report_failure"] = {"time": now(), "error": type(error).__name__ + ": " + str(error)[:300]}
                self.state["health"] = "needs_attention"
                self.event(task, "Stage report failed: " + rec["stage_report_failure"]["error"])
            self.save()

    def alert(self):
        # Never raises: a failed alert is recorded and shown as needs_attention, then retried later.
        to = alert_email(self.plan)
        if not to or self.dry:
            return
        try:
            self.watch_progress()
            found = {hashlib.sha256(key.encode()).hexdigest()[:20]: item for key, item in self.alert_conditions().items()}
            sent = self.state.setdefault("alerts_sent", {})
            for key in [k for k in sent if k not in found]:
                sent.pop(key)  # Cleared; a recurrence alerts again.
            new = [(key, item) for key, item in found.items() if key not in sent]
            if not new:
                self.state.pop("alert_failure", None)
                return
            failure = self.state.get("alert_failure")
            if failure and age(failure["time"]) < ALERT_RETRY_SECONDS:
                self.state["health"] = "needs_attention"
                return
            if self.mailer is None:
                raise RuntimeError("No mailer configured for alert_email")
            tasks = sorted({item[0] for _, item in new})
            subject = "Togavsu build needs you: " + (tasks[0] if len(tasks) == 1 else str(len(tasks)) + " assignments")
            body = "The Togavsu build controller stopped or flagged the work below and won't keep retrying it silently.\n\n"
            for _, (task, headline, detail, action) in new:
                rec = self.tasks.get(task, {})
                body += task + (" (PR #" + str(rec["pr"]) + ")" if rec.get("pr") else "") + ": " + headline + "\n"
                body += detail.strip() + "\n" + action + "\n"
                if rec.get("pr"):
                    body += "https://github.com/" + REPO + "/pull/" + str(rec["pr"]) + "\n"
                body += "\n"
            body += "Controller status: https://github.com/" + REPO + "/issues/1\n"
            self.mailer.send(to, subject, body)
            for key, _ in new:
                sent[key] = now()
            self.state.pop("alert_failure", None)
            self.event("controller", "Alert emailed: " + ", ".join(tasks))
        except Exception as error:
            self.state["alert_failure"] = {"time": now(), "error": type(error).__name__ + ": " + str(error)[:300]}
            self.state["health"] = "needs_attention"
            self.event("controller", "Alert email failed: " + self.state["alert_failure"]["error"])
        finally:
            self.save()

    def roll_over(self, task, record, snapshot):
        # The run stopped on its worker's usage limit. That is not a defect in the work, so it uses no repair budget:
        # the lane's next run goes to the next worker in the rollover order (ActionsRemote.reroute) with the
        # instruction the stopped run was working on, and notice_reroutes tells Patrick and the pull request.
        limit, run_id = snapshot["limit"], str(snapshot.get("run_id"))
        self.reset_fixed_problems(task, record, ["interrupted"], "worker reached its usage limit")
        name, key = WORKER_NAMES.get(limit["worker"], limit["worker"]), "rollover:" + run_id
        previous = self.remote.run_prompt(record["agent_id"], run_id) if hasattr(self.remote, "run_prompt") else None
        if previous:
            # Only the instruction itself, not the assignment and rules every prompt repeats: a rollover's own
            # forwarded instruction, else a correction, else the whole launch prompt.
            previous = previous.removesuffix("\n\n" + CI_OWNERSHIP)
            for mark in (ROLLOVER_MARK, "\n\n## Correction\n\n"):
                if mark in previous:
                    previous = previous.rsplit(mark, 1)[1]
                    break
            if len(previous) > 40_000:  # Keep the end, where a correction's findings are.
                previous = "[The start of this instruction was cut to fit.]\n\n" + previous[-40_000:]
        self.followup(task, record, snapshot, key,
            "Your previous run stopped because the build worker (" + name + ") reached its usage limit, not because "
            "of a problem in the work. You are taking over the same assignment, branch and pull request. Check what is "
            "already committed on the branch and in the PR body, then finish the remaining work, tests and PR "
            "evidence, and push. Do not merge or bypass gates."
            + (ROLLOVER_MARK + previous if previous else ""), repair=False)
        if key in record.get("delivered", []):
            return  # Sent: notice_reroutes, run after the dispatch, announced the switch.
        if not str(record.get("waiting", "")).startswith(("Every build worker", "Cursor's GitHub app")):
            return  # Queued for a worker slot: the switch is announced once it is sent.
        notices = self.state.setdefault("rollover_notices", [])
        kept = next((n for n in notices if n.get("run_id") == run_id), None)
        if kept:
            # Announced already; a PR comment that failed is tried again on later ticks, as for a move.
            self.retry_comments(task)
            return
        # A first tag's draft pull request may not be on the task record yet; the snapshot names it.
        url = next((b.get("prUrl") for b in snapshot.get("git", {}).get("branches", []) if b.get("prUrl")), "")
        number = re.search(r"/pull/(\d+)$", url or "")
        self.add_notice(task, record, {"run_id": run_id, "from": limit["worker"], "to": None, "until": limit["until"],
                                       "pr": record.get("pr") or (int(number.group(1)) if number else None),
                                       "reset_given": limit.get("reset_given"), "detail": limit.get("detail", ""),
                                       "stays": str(record.get("waiting", "")).startswith("Cursor's GitHub app")})

    def notice_reroutes(self, task, record):
        # Every move of this task's lane to another worker, whatever dispatch made it, joins the next rollover email
        # once, and gets one PR comment once the lane has a pull request (a lane that moved before its first commit
        # gets its comment when the replacement opens one).
        if not hasattr(self.remote, "load") or self.dry:
            return
        registry = self.remote.load()
        lane = registry.get(record.get("agent_id"))
        moves = (lane or {}).get("rollovers", [])
        pr = (lane or {}).get("pr") or record.get("pr")
        todo = [m for m in moves if not m.get("noticed") or (pr and not m.get("commented"))]
        if not todo:
            return
        for move in todo:
            limit = move.get("limit") or {}
            notice = {"run_id": None, "from": move["from"], "to": move["to"], "until": limit.get("until", ""),
                      "reset_given": limit.get("reset_given"), "detail": limit.get("detail", ""), "pr": pr}
            if not move.get("noticed"):
                self.add_notice(task, record, notice, comment=False)
                move["noticed"] = now()
            if pr and not move.get("commented") and self.switch_comment(task, notice):
                move["commented"] = now()
        self.remote.store(registry)

    def add_notice(self, task, record, notice, comment=True):
        notice = dict({"task": task, "pr": record.get("pr"), "time": now(), "sent": False}, **notice)
        notice["pr"] = notice.get("pr") or record.get("pr")
        notices = self.state.setdefault("rollover_notices", [])
        notices.append(notice)
        # Keep the recent history only, and every notice whose email has not gone yet: its move is already marked
        # noticed, so a dropped unsent notice could not be rebuilt.
        sent = [n for n in notices if n.get("sent")]
        keep = {id(n) for n in sent[-50:]}
        notices[:] = [n for n in notices if not n.get("sent") or id(n) in keep]
        name, target = WORKER_NAMES.get(notice["from"], notice["from"]), notice.get("to")
        self.event(task, name + " reached its usage limit; " + ("moved to " + WORKER_NAMES.get(target, target)
                   if target else "waiting for a free worker") + "; " + name + " is tried again " + self.retry_words(notice))
        if comment and notice["pr"]:
            notice["commented"] = self.switch_comment(task, notice)
        self.save()

    def retry_comments(self, task):
        # A waiting notice's PR comment that failed is tried again on later ticks, as a move's is.
        for notice in self.state.get("rollover_notices", []):
            if notice.get("task") == task and notice.get("pr") and notice.get("commented") is False:
                if self.switch_comment(task, notice):
                    notice["commented"] = True
                    self.save()

    @staticmethod
    def retry_words(notice):
        return ("at its reset time, " + notice["until"] if notice.get("reset_given")
                else "after " + notice["until"] + ", since it gave no reset time")

    def switch_comment(self, task, notice):
        # One comment on the lane's pull request for one switch. True once posted; a failure is retried next tick.
        if self.dry:
            return False
        name, target = WORKER_NAMES.get(notice["from"], notice["from"]), notice.get("to")
        text = ("Build worker switch: " + name + " reached its usage limit on this assignment. "
                + ("The work continues on " + WORKER_NAMES.get(target, target) + ", on this branch and pull request. "
                   if target else "Its app can still push to this branch, so the work stays with it here; new "
                   "assignments go to the next free worker. " if notice.get("stays")
                   else "Every other build worker is at its limit too, so the work waits on this branch. ")
                + name + " gets new work again " + self.retry_words(notice) + ".")
        try:
            self.remote.gh("issues/" + str(notice["pr"]) + "/comments", "POST", {"body": text})
            return True
        except Exception as error:  # The comment is a courtesy; the email and status carry the switch.
            self.event(task, "Rollover comment failed: " + type(error).__name__)
            return False

    def send_rollover_notices(self):
        # Never raises: one email per tick lists every worker switch not yet sent; a failed send is retried later.
        to = alert_email(self.plan)
        pending = [n for n in self.state.get("rollover_notices", []) if not n.get("sent")]
        if not to or self.dry or not pending:
            return
        failure = self.state.get("rollover_mail_failure")
        if failure and age(failure["time"]) < ALERT_RETRY_SECONDS:
            return
        try:
            if self.mailer is None:
                raise RuntimeError("No mailer configured for alert_email")
            subject = "Togavsu build: " + (WORKER_NAMES.get(pending[0]["from"], pending[0]["from"]) + " hit its usage "
                      "limit" if len(pending) == 1 else str(len(pending)) + " build worker switches")
            body = "A build worker reached its usage limit, so the controller moved the work on. Nothing is needed from you.\n\n"
            for n in pending:
                name = WORKER_NAMES.get(n["from"], n["from"])
                body += (n["task"] + (" (PR #" + str(n["pr"]) + ")" if n.get("pr") else "") + ": " + name
                         + " hit its limit; " + ("now on " + WORKER_NAMES.get(n["to"], n["to"]) if n.get("to")
                         else "staying with Cursor on its branch until the reset; new assignments go to the next free "
                         "worker" if n.get("stays") else "waiting for the next free worker") + ".\n")
                body += ("  " + name + " is tried again " + ("at its reset time, " + n["until"] if n.get("reset_given")
                         else "after " + n["until"] + " (it gave no reset time)") + ".\n")
                if n.get("detail"):
                    body += "  Its message: " + n["detail"][:300] + "\n"
                if n.get("pr"):
                    body += "  https://github.com/" + REPO + "/pull/" + str(n["pr"]) + "\n"
                body += "\n"
            body += "Controller status: https://github.com/" + REPO + "/issues/1\n"
            self.mailer.send(to, subject, body)
            for n in pending:
                n["sent"] = now()
            self.state.pop("rollover_mail_failure", None)
            self.event("controller", "Rollover email sent: " + ", ".join(n["task"] for n in pending))
        except Exception as error:
            self.state["rollover_mail_failure"] = {"time": now(), "error": type(error).__name__ + ": " + str(error)[:300]}
            self.event("controller", "Rollover email failed: " + self.state["rollover_mail_failure"]["error"])
        finally:
            self.save()

    def lane_worker(self, record):
        if not isinstance(self.remote, ActionsRemote):
            return None
        return (self.remote.load().get(record.get("agent_id")) or {}).get("worker")

    def tag_lane(self, record):
        # Whether TASK's agent is a Cursor tag lane, whose prompts are public pull request comments.
        return self.lane_worker(record) == TAG_WORKER

    def note(self, task, operator, text, public=False):
        # Operator path: instructions the integration lead adds to every later fix pass for TASK. A note
        # is guidance inside the assignment; it never changes owned paths, gates, budgets or halts.
        record = self.tasks.get(task)
        if not isinstance(operator, str) or not operator.strip():
            raise ValueError("Operator name is required for an audited note")
        if not isinstance(text, str) or not text.strip():
            raise ValueError("Operator note text is required")
        if len(text) > NOTE_LIMIT:
            raise ValueError("Operator note is longer than " + str(NOTE_LIMIT) + " characters")
        if not record or record.get("completed"):
            raise ValueError("Task " + str(task) + " has no unfinished record")
        if not public and self.tag_lane(record):
            raise ValueError("Task " + task + " runs on a Cursor tag lane, which posts its instructions as public pull "
                             "request comments; add the note with --public if it may be posted there")
        if self.dry:
            print("WOULD add an operator note to " + task, flush=True)
            return
        record.setdefault("operator_notes", []).append({"time": now(), "operator": operator, "text": text.strip()})
        if public:
            record["operator_notes"][-1]["public"] = True
        self.event(task, "Operator " + operator + " added instructions for later fix passes")
        self.save()

    def clear_notes(self, task, operator):
        record = self.tasks.get(task)
        if not isinstance(operator, str) or not operator.strip():
            raise ValueError("Operator name is required for an audited note")
        if not record or not record.get("operator_notes"):
            raise ValueError("Task " + str(task) + " has no operator notes")
        if self.dry:
            print("WOULD clear operator notes on " + task, flush=True)
            return
        record.pop("operator_notes")
        self.event(task, "Operator " + operator + " cleared instructions")
        self.save()

    def resume(self, task, operator):
        # Operator path: after a fix lands, give a stalled assignment one fresh attempt. Halts are not touched.
        record = self.tasks.get(task)
        if not isinstance(operator, str) or not operator.strip():
            raise ValueError("Operator name is required for an audited resume")
        if not record or record.get("completed"):
            raise ValueError("Task " + str(task) + " has no unfinished record")
        stalled = record.get("stalled") or {}
        if stalled.get("kind") not in {"no_progress", "merge_blocked", "correction_ceiling", "infrastructure"}:
            raise ValueError("Task " + task + " is not stalled on a repeated problem, a fix-pass limit, CI "
                             "infrastructure or a held merge")
        if self.dry:
            print("WOULD resume " + task + " from " + stalled["kind"], flush=True)
            return
        if stalled["kind"] == "no_progress":
            # Every exhausted problem gets the fresh attempt: a correction for [A, B] spends both budgets.
            for window in record.get("repair_problems", {}).values():
                if window.get("attempts", 0) >= self.plan["max_repairs"]:
                    window["attempts"] = 0
            if record.get("repair_window", {}).get("attempts", 0) >= self.plan["max_repairs"]:
                record["repair_window"]["attempts"] = 0
        elif stalled["kind"] == "correction_ceiling":
            # A fresh allowance of fix passes; the lifetime count stays in correction_volume.
            record["correction_base"] = record.get("correction_volume", 0)
        elif stalled["kind"] == "infrastructure":
            record.pop("infra_hold", None)
        else:
            record.pop("merge_blocked", None)
        record.pop("stalled")
        self.state.setdefault("operator_resumes", []).append({"time": now(), "task": task, "operator": operator,
            "stalled": stalled})
        self.event(task, "Operator " + operator + " resumed " + stalled["kind"] + " stall")
        self.save()

    def write_status(self):
        if self.dry:
            return
        summary = {"updated": now(), "tick": self.state["tick"], "health": self.state.get("health", "unknown"),
            "last_productive_progress": self.state.get("last_productive_progress"),
            "tick_error": self.state.get("tick_error"), "publication_error": self.state.get("publication_error"),
            "alert_failure": self.state.get("alert_failure"), "tasks": {
            k: {field: v[field] for field in ("pr", "agent_status", "repair_count", "correction_volume", "repair_window", "last_submission", "active_watch",
                "completed", "halted", "stalled", "review_hold", "last_error", "waiting", "launch_uncertain", "intent") if field in v}
            for k, v in self.tasks.items()}}
        if isinstance(self.remote, ActionsRemote):
            summary["workers"] = self.remote.worker_status()  # Which build workers can take work, and until when not.
        atomic(self.dir / "status.json", summary)
        return summary

    def publish(self):
        if self.dry:
            return
        summary = self.write_status()
        # Only publish a changed state, not every timer heartbeat.
        public = dict(summary)
        public.pop("updated")
        public.pop("tick")
        digest = hashlib.sha256(json.dumps(public, sort_keys=True).encode()).hexdigest()
        if digest != self.state.get("published_digest"):
            body = "## Automatic build controller\n\nUpdated: " + summary["updated"] + "\n\n"
            body += "Health: " + summary["health"] + ". Timer heartbeat is not product progress.\n\n"
            progress = summary["last_productive_progress"]
            if progress:
                body += "Last verified protected merge: " + progress["task"] + " at " + progress["time"] + " (" + progress["merge_sha"] + ").\n\n"
            if summary["tick_error"]:
                body += "Control error: " + summary["tick_error"] + "\n\n"
            if summary["alert_failure"]:
                body += "Alert email failed: " + summary["alert_failure"]["error"] + "\n\n"
            body += "| Assignment | PR | State | Corrections |\n|---|---|---|---|\n"
            for task, rec in self.tasks.items():
                status = ("merged" if rec.get("completed") else "STOPPED: " + rec["halted"] if rec.get("halted")
                    else "STALLED: " + rec["stalled"]["reason"] if rec.get("stalled")
                    else "CONTROL ERROR: " + rec["last_error"] if rec.get("last_error")
                    else "Launch outcome uncertain; inspect durable agent ID" if rec.get("launch_uncertain")
                    else rec.get("waiting", rec.get("agent_status", "submitted")))
                if rec.get("review_hold"):
                    reason = rec["review_hold"]["reason"]
                    status = ("Review hold: " + reason if status == reason
                              else status + " Review hold: " + reason)
                body += "| " + task + " | " + ("#" + str(rec["pr"]) if rec.get("pr") else "pending") + " | " + status.replace("|", "/") + " | " + str(rec.get("repair_count", 0)) + " |\n"
            body += "\nProtected checks stay enforced. Merged assignments are bounded work, not completed product acceptance.\n"
            if self.state.get("status_comment"):
                self.remote.gh("issues/comments/" + str(self.state["status_comment"]), "PATCH", {"body": body})
            else:
                comment = self.remote.gh("issues/1/comments", "POST", {"body": body})
                self.state["status_comment"] = comment["id"]
            self.state["published_digest"] = digest
            self.save()


def select_remote(plan, state, dry=False):
    # worker_backend selects who runs new assignments: "cursor" (the default; Cursor's CLI in a GitHub lane,
    # on the Cursor subscription), "claude-actions" (Claude Code in a GitHub lane) or "cursor-cloud" (Cursor
    # Cloud Agents, billed to Cursor's separate prepaid balance). Agents already running keep their own
    # backend until they finish. Every gate after the PR is unchanged.
    # worker_backend "cursor-tag" starts Cursor's GitHub app by tagging @cursor on the lane's pull request, as
    # Patrick's linked Cursor account, with no key on the build server. worker_shares (lane backends only) splits
    # new lanes by weight across "cursor-tag", "cursor", "claude" and "codex"; the backend's own worker must have a
    # share. Codex lanes run on the LawLab Codex runner on Patrick's ChatGPT sign-in, with the plan's codex_model.
    backend = plan.get("worker_backend", "cursor")
    lane = {"cursor": "cursor", "claude-actions": "claude", TAG_WORKER: TAG_WORKER,
            "free-first": "local"}.get(backend)
    if lane:
        retry = plan.get("worker_limit_retry_minutes", 60)
        if isinstance(retry, bool) or not isinstance(retry, int) or retry < 1:
            raise ValueError("worker_limit_retry_minutes must be a whole number of minutes, at least 1")
        return ActionsRemote(state, state.resolve().parent, dry, worker=lane, model=plan.get("cursor_model", "auto"),
                             base=base_branch(plan), shares=plan.get("worker_shares"), codex_model=plan.get("codex_model"),
                             models={name: plan.get(setting) for name, setting in OPENCODE_WORKERS.items()},
                             rollover=plan.get("worker_rollover"), limit_retry=dt.timedelta(minutes=retry),
                             worker_retry=plan.get("worker_limit_retry"), lane_limits=plan.get("worker_lane_limits"),
                             shared_dir=state.resolve().parent, free_first=backend == "free-first")
    if plan.get("worker_shares") or plan.get("worker_rollover"):
        raise ValueError("worker_shares and worker_rollover need a lane worker_backend (cursor-tag, cursor or claude-actions)")
    if backend != "cursor-cloud":
        raise ValueError("Unknown worker_backend: " + str(backend))
    if (state / "lane-agents.json").exists():
        return ActionsRemote(state, state.resolve().parent, dry, new_on_cursor=True, base=base_branch(plan))
    return Remote()


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--plan", required=True)
    parser.add_argument("--state", required=True)
    parser.add_argument("--dry-run", action="store_true")
    parser.add_argument("--reconcile-intent", nargs=2, metavar=("TASK", "RUN_ID"),
        help="bind TASK's outstanding delivery intent to RUN_ID after verifying it; runs no tick")
    parser.add_argument("--rehome", metavar="TASK",
        help="retire TASK's stopped Cursor record so the next tick launches it as a lane; runs no tick")
    parser.add_argument("--resume", metavar="TASK",
        help="give TASK's repeated-problem, fix-pass-limit, CI-infrastructure or held-merge stall a fresh attempt; runs no tick")
    parser.add_argument("--note", nargs=2, metavar=("TASK", "TEXT"),
        help="add instructions to every later fix pass for TASK; runs no tick")
    parser.add_argument("--public", action="store_true",
        help="with --note: the note may be posted in public pull request comments (needed for Cursor tag lanes)")
    parser.add_argument("--clear-notes", metavar="TASK", help="remove TASK's operator notes; runs no tick")
    parser.add_argument("--adopt-protection", action="store_true",
        help="accept main's current protection, including admin enforcement turned off, and clear protection halts; runs no tick")
    parser.add_argument("--test-alert", action="store_true", help="email a test alert to the plan's alert_email; runs no tick")
    parser.add_argument("--workers", action="store_true",
        help="print each build worker's share, rollover place, model and usage-limit state as JSON; runs no tick")
    parser.add_argument("--operator",
        help="name recorded with --reconcile-intent, --rehome, --resume, --note, --clear-notes or --adopt-protection")
    args = parser.parse_args()
    if (args.reconcile_intent or args.rehome or args.resume or args.note or args.clear_notes
            or args.adopt_protection) and not args.operator:
        parser.error("--reconcile-intent, --rehome, --resume, --note, --clear-notes and --adopt-protection require --operator")
    plan = json.loads(Path(args.plan).read_text())
    if args.workers:
        # Read-only, so it needs neither the alert address nor the tick lock: agents can ask while a tick runs.
        remote = select_remote(plan, Path(args.state), dry=True)
        print(json.dumps(remote.worker_status() if isinstance(remote, ActionsRemote) else {}, indent=2))
        return
    to = alert_email(plan)
    if not to and (not args.dry_run or args.test_alert):
        raise SystemExit("Set alert_email in the plan or TOGAVSU_ALERT_EMAIL in the environment")
    state = Path(args.state)
    state.mkdir(parents=True, exist_ok=True)
    with open(state / "controller.lock", "w") as lock, open(state.resolve().parent / "worker-rollover.lock", "w") as shared:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            print("Another controller tick owns the lock")
            return
        if plan.get("worker_rollover"):
            # The main and batch2 controllers share provider accounts, worker limits and lane caps: one of them
            # ticks at a time, so a limit or the one OpenRouter slot is never read and written by both at once.
            fcntl.flock(shared, fcntl.LOCK_EX)
        remote = select_remote(plan, state, args.dry_run)
        controller = Controller(remote, plan, state, args.dry_run, Mailer())
        controller.enforce_acceptance_locks = True
        if args.test_alert:
            if args.dry_run:
                print("WOULD email a test alert to " + to, flush=True)
                return
            controller.mailer.send(to, "Togavsu build controller: test alert",
                "This is a test of the Togavsu build controller's stall alerts. No action is needed.\n")
        elif args.reconcile_intent:
            controller.reconcile_intent(*args.reconcile_intent, args.operator)
        elif args.rehome:
            controller.rehome(args.rehome, args.operator)
        elif args.resume:
            controller.resume(args.resume, args.operator)
        elif args.note:
            task, text = args.note
            controller.note(task, args.operator, text, public=args.public)
        elif args.clear_notes:
            controller.clear_notes(args.clear_notes, args.operator)
        elif args.adopt_protection:
            controller.adopt_protection(args.operator)
        else:
            controller.tick()


if __name__ == "__main__":
    main()
