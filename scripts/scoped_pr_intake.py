"""Isolated intake for the explicitly approved existing PR assignments. No general dispatch API."""
import argparse
import base64
from contextlib import contextmanager
import fcntl
import hashlib
import json
import io
import zipfile
import build_controller as b
from pathlib import Path
import re
import sqlite3
import subprocess
import tempfile
from types import SimpleNamespace
import sys
import uuid

from build_controller import (ActionsRemote, Controller, LaneRejected, DispatchRefused,
                              atomic, now, select_remote, protection_enforces_checkpoints, REQUIRED, check_satisfied, validate_review)

REPO = "CharitonMedia/togavsu"
ASSIGNMENTS = {
    "t3": [(318, "claude/release-add-pdf-module"), (313, "claude/staff-full-access"),
           (408, "remedial/core-share-with-client"),
           (409, "remedial/core-document-classification"),
           (410, "remedial/core-financial-history-ui"),
           (411, "remedial/core-provenance-matter-fields"),
           (415, "remedial/intake-core-release-blockers")],
    "pasu": [(362, "pasu/05-inference"), (363, "pasu/06-chat"),
             (364, "pasu/07-bot-runtime"), (365, "pasu/08-assistant-ui"),
             (366, "pasu/09-acceptance")],
}
# The new core remediation PRs are independent of the older #318/#313 work.
# Keep the existing #313 -> #318 dependency, but do not serialize the new
# assignments behind an unrelated or halted historical PR.
T3_DEPENDENCIES = {318: (), 313: (318,), 408: (), 409: (), 410: (), 411: (), 415: ()}
BASE = {"t3": "main", "pasu": "build/pasu"}
PARALLEL_PASU = {363, 364, 365}
T3_PASU_PR = 364
EXTERNAL_T3 = {"openrouter", "cheaper-free", "cheaper-paid"}

def assignment_owner(number):
    return "t3" if number == T3_PASU_PR or number in dict(ASSIGNMENTS["t3"]) else "pasu"

def state_scope(number):
    return "t3" if number in dict(ASSIGNMENTS["t3"]) else "pasu"
LOCAL_MODELS = ("qwen4-xenithium-b70-2", "qwen4-xenithium-b70-1")
RECOVERY_EXHAUSTED = "Three verified recoveries of identical worker failure exhausted"
# Older installed controllers classified an unmatched attempt as a hard halt.
# Keep that record for audit, but permit independently verified fresh direction.
UNMATCHED_RECOVERY_HALTS = ("No current finding matches the limited attempt",
                            "No current finding matches the interrupted attempt")

# A lost dispatch is unknown, not a terminal workflow receipt. Keep its
# reserved physical model even if the generic controller stopped observing it.
RUN_TERMINAL_KEYS = ("published", "rejected", "refused")
# Reviewed admission snapshots: #313 explicitly reached review round seven;
# #362 has extensive corrective history without durable pass accounting, so
# conservatively exhaust its automated allowance rather than invent a reset.
# The remaining exact heads are planning/brief-only, not prior correction passes.
HISTORY = {
    318: ("2101edae1567fb784eb31e32337357581fd42c69", 0),
    313: ("704058c80c6675f2f38180f23ad9360dc4f19058", 7),
    408: ("abb1a74f6a403efcc6e3e57b9eeddc40a8ec54a7", 0),
    409: ("c3d4fe42b9d674f46ba340d517d6f494fdf426d4", 0),
    410: ("112f60d25f04cf96851b4a928f95f04115ff2fa3", 0),
    411: ("4040f772eff42ae173b6b805339f0119da22c42e", 0),
    415: ("c2b89a18d0cca2c26c5e05f99b06329377d41932", 0),
    362: ("c2b3e84fddb1c9ffd61307e2a454e4ccc72c4756", 3),
    363: ("86a876edf0cb8224ed17e2aa637ccc860c9188ea", 0),
    364: ("8657f7d46b19c01dd593fc3f9739a43b44ac034a", 0),
    365: ("a31c71a32177ed932544e8a78212e67ac32f042c", 0),
    366: ("469ab7acd6123c92821307efa31b4f2cf46cd4a8", 0),
}
ROOT = Path.home() / "togavsu-control"
PLAN = Path.home() / ".local/share/togavsu-controller/controller-plan.json"


# These are external owner dispositions, not candidate-authored approval strings.
OWNER_RESET = {313: 7933993265, 362: 7933993632}
RESET_BODY = ("Owner disposition (Patrick Nolan, December 21, 2026): the previous review rounds "
              "operated under the old rules. Authorize three correction passes under the new, "
              "already locked acceptance contract on the current pinned head. Preserve prior history, "
              "do not expand requirements, and use the scoped LawLab intake only after #381 is merged. "
              "No migration, deployment, or unrelated releases.")


def prior_budget(remote, number):
    if number not in OWNER_RESET:
        return HISTORY[number][1]
    try:
        comment = remote.gh("issues/comments/" + str(OWNER_RESET[number]))
        if (comment["id"] == OWNER_RESET[number]
                and comment["issue_url"].endswith("/repos/CharitonMedia/togavsu/issues/" + str(number))
                and comment["user"]["login"] == "pattalkslaw-del"
                and comment["body"].strip() == RESET_BODY
                and remote.gh("collaborators/pattalkslaw-del/permission")["permission"] == "admin"):
            return 0
    except (RuntimeError, KeyError, TypeError, AttributeError):
        pass
    return HISTORY[number][1]


def integrated_head(remote, actual, expected, pending):
    """Accept only an exact head or the exact tree/parents of a requested clean base merge."""
    if actual == expected:
        return True
    if not pending or pending[0] != expected:
        return False
    try:
        target = pending[1]
        remote.git("fetch", "--no-tags", "--quiet", remote.push_url, actual, expected, target)
        if remote.git("show", "-s", "--format=%P", actual).split() != [expected, target]:
            return False
        tree = remote.git("merge-tree", "--write-tree", expected, target).splitlines()[0]
        return remote.git("show", "-s", "--format=%T", actual) == tree
    except (RuntimeError, ValueError, IndexError):
        return False


def verify_predecessor(remote, spec, pr, base, state):
    """No dependency credit for a bare merged flag or an administrator bypass."""
    head, merged = pr["head"]["sha"], pr.get("merge_commit_sha")
    if not isinstance(merged, str) or not re.fullmatch(r"[0-9a-f]{40}", merged):
        raise ValueError("Predecessor merge SHA missing")
    protection = remote.gh("branches/" + base + "/protection")
    if not protection_enforces_checkpoints(protection):
        raise ValueError("Predecessor target protection missing")
    guard = Controller(remote, {"base_branch": base}, state)
    if not guard.admins_accepted(protection) or guard.bypass_gaps(protection, pr["number"], head):
        raise ValueError("Predecessor administrator/review safeguards not verified")
    checks = remote.checks(head)
    required = REQUIRED | set(protection["required_status_checks"]["contexts"])
    if not required <= checks.keys() or any(not check_satisfied(check) for check in checks.values()):
        raise ValueError("Predecessor checks not verified")
    report, context = remote.review(checks["Codex checkpoint"])
    validate_review(report, context, pr, context["base"], "unassigned")
    if (report.get("verdict") != "pass" or report.get("contract_digest") != spec["contract_digest"]
            or context.get("contract_digest") != spec["contract_digest"]):
        raise ValueError("Predecessor locked review not verified")
    parents = [p["sha"] for p in remote.gh("commits/" + merged)["parents"]]
    if parents not in ([context["base"]], [context["base"], head]):
        raise ValueError("Predecessor merge was not against the independently reviewed base")
    current = remote.gh("git/ref/heads/" + base)["object"]["sha"]
    for older, newer in ((merged, current), (context["base"], merged)):
        if older != newer:
            graph = remote.gh("compare/" + older + "..." + newer)
            if graph.get("behind_by") != 0 or graph.get("status") not in ("ahead", "identical"):
                raise ValueError("Predecessor merge ancestry not verified")
    return {"pr": pr["number"], "merge_sha": merged, "head": head, "report": pr["html_url"]}


def digest(value):
    return hashlib.sha256(json.dumps(value, sort_keys=True, separators=(",", ":"),
                                     ensure_ascii=False).encode()).hexdigest()


def contracts(remote):
    obj = remote.gh("contents/docs/build/acceptance-locks.json?ref=main")
    registry = json.loads(base64.b64decode(obj["content"]))
    if registry.get("version") != 1:
        raise ValueError("Unknown trusted registry")
    return registry["contracts"]


def spec_for(locks, number, branch, previous=None, *, dependencies=None):
    lock = locks["pr:" + str(number)]
    if (lock.get("repo") != REPO or lock.get("approved_by") != "Patrick Nolan"
            or not lock.get("approval_ref") or not lock.get("scope") or not lock.get("criteria")):
        raise ValueError("Missing owner contract")
    dep_numbers = ([previous] if previous is not None else []) if dependencies is None else list(dependencies)
    return {"id": "pr-" + str(number), "existing_pr": number, "branch": branch,
            "depends_on": ["pr-" + str(dep) for dep in dep_numbers],
            "contract_digest": digest(lock), "scope": lock["scope"], "criteria": lock["criteria"]}


def assignment_specs(locks, scope):
    specs = []
    previous = None
    for number, branch in ASSIGNMENTS[scope]:
        if scope == "t3":
            spec = spec_for(locks, number, branch, dependencies=T3_DEPENDENCIES[number])
        else:
            spec = spec_for(locks, number, branch, previous)
        specs.append(spec)
        previous = number
    return specs


def dependency_ancestors(spec, specs):
    by_id = {item["id"]: item for item in specs}
    needed = set()
    pending = list(spec["depends_on"])
    while pending:
        dep = pending.pop()
        if dep in needed:
            continue
        if dep not in by_id:
            raise ValueError("Unknown assigned predecessor")
        needed.add(dep)
        pending.extend(by_id[dep]["depends_on"])
    return [item for item in specs if item["id"] in needed]


def exact_pr(pr, spec, base, open_only=True):
    return (pr.get("number") == spec["existing_pr"] and
            pr.get("head", {}).get("ref") == spec["branch"] and
            pr.get("base", {}).get("ref") == base and
            (pr.get("head", {}).get("repo") or {}).get("full_name") == REPO and
            (pr.get("base", {}).get("repo") or {}).get("full_name") == REPO and
            bool(re.fullmatch(r"[0-9a-f]{40}", pr.get("head", {}).get("sha", ""))) and
            (not open_only or (pr.get("state") == "open" and not pr.get("merged"))))


def scoped_workers(number):
    if number in dict(ASSIGNMENTS["pasu"]) or number in dict(ASSIGNMENTS["t3"]):
        return EXTERNAL_T3 if assignment_owner(number) == "t3" else {"local"}
    return set()


def configure_scoped_routing(remote, scope):
    if not remote.free_first:
        raise ValueError("Scoped lanes require free-first budget routing")
    if scope == "pasu":
        remote.shares = {"local": 1}
        remote.rollover = ["local"]
        remote.models["local"] = list(LOCAL_MODELS)
        remote.lane_limits["local"] = 2
    elif scope == "t3":
        remote.shares = {"openrouter": 1, "cheaper-free": 1}
        remote.rollover = ["openrouter", "cheaper-free", "cheaper-paid"]
    else:
        raise ValueError("Unknown scoped lane")


@contextmanager
def assignment_routing(remote, number):
    # The Pasu state and dependency chain are unchanged; only #364's calls
    # to pick/reroute use the separately approved T3 external routes.
    old = remote.shares, remote.rollover, dict(remote.lane_limits)
    try:
        configure_scoped_routing(remote, assignment_owner(number))
        yield
    finally:
        remote.shares, remote.rollover, remote.lane_limits = old


ALLOWED={'pr-'+str(n) for scope in ASSIGNMENTS.values() for n,_ in scope}
INTERRUPTED='Non-contract blocker; no automatic correction: interrupted'
OBSOLETE_RUN_CAP='Dispatch refused, nothing was sent: Initial run plus three corrections exhausted'
LIMIT_HALT='Non-contract blocker; no automatic correction: rollover'

def finding_fingerprint(finding):
    return b.problem_fingerprints(b.review_problem([finding]))[0]


def authorized_finding(finding, spec, changed_files, *, allow_regression=False):
    kind = finding.get("kind")
    if kind == "acceptance":
        return finding.get("criterion") in spec["criteria"]
    if kind == "scope":
        return True
    if kind != "regression" or not allow_regression:
        return False
    base, head = finding.get("base_evidence"), finding.get("head_evidence")
    path = b.review_problem([finding])["review_findings"][0]["file"]
    return (not finding.get("criterion") and not finding.get("criterion_text")
            and isinstance(base, str) and isinstance(head, str)
            and bool(base.strip()) and bool(head.strip()) and base.strip() != head.strip()
            and bool(path) and any(path in (f["filename"], f.get("previous_filename")) for f in changed_files))


def finding_bucket(finding):
    path = b.review_problem([finding])["review_findings"][0]["file"]
    return [finding["kind"], finding.get("criterion", ""), path]


def reconcile_legacy_findings(remote, record, spec, pr, main):
    """Attribute historical windows only from retained, independently
    authenticated review artifacts for actual delivered correction heads."""
    windows = record.get("repair_problems", {})
    history = record.setdefault("scoped_issue_history", {})
    missing = {k for k, w in windows.items() if w.get("attempts", 0) and k not in history}
    if not missing:
        return
    last = record.get("scoped_history_lookup")
    if last and last.get("head")==pr["head"]["sha"] and b.age(last["time"])<300:
        return
    record["scoped_history_lookup"]={"head":pr["head"]["sha"],"time":b.now()}
    heads = {key.split(":")[1] for key in record.get("delivered", [])
             if re.fullmatch(r"review:[0-9a-f]{40}(?::.*)?", key)}
    receipts = record.setdefault("scoped_history_receipts", {})
    for head in sorted(heads):
        if not missing:
            break
        # Native check identity, guarded runner, retained validator verdict,
        # exact recorded review head, original target and immutable contract.
        raw = b.github_rows(lambda page: remote.gh(
            f"commits/{head}/check-runs?per_page=100&page={page}")["check_runs"])
        for check in raw:
            if check.get("name") != "Codex checkpoint" or check.get("conclusion") != "failure":
                continue
            if str(check["id"]) in receipts:
                continue
            try:
                native = remote.native_check(check)
                if not native or native.get("status") != "completed" or native.get("conclusion") != "failure":
                    continue
                report, context = remote.review(native)
                archived = dict(pr, head={"sha": head}, body=context["body"],
                                title=context["title"], labels=[])
                b.validate_review(report, context, archived, context["base"], "unassigned")
                if (report["verdict"] != "fail"
                        or report.get("contract_digest") != spec["contract_digest"]
                        or context.get("contract_digest") != spec["contract_digest"]
                        or remote.gh("compare/"+context["base"]+"..."+main).get("behind_by") != 0):
                    continue
                matched = {}
                for f in report["findings"]:
                    if f.get("kind") not in ("acceptance", "scope") or (f["kind"] == "acceptance" and f.get("criterion") not in spec["criteria"]):
                        continue
                    key = finding_fingerprint(f)
                    if key in missing:
                        matched[key] = finding_bucket(f)
                for key, bucket in matched.items():
                    history[key] = bucket
                    missing.discard(key)
                receipts[str(check["id"])] = {"head": head, "findings": matched}
            except (ValueError, KeyError, RuntimeError, b.ReviewPending, b.ReviewSuperseded, zipfile.BadZipFile):
                # Missing/expired/unverified evidence does not reset a window.
                continue


def finding_span(finding):
    # Only explicit independent source locations establish separateness.
    # Do not infer semantics from reworded descriptions.
    file=finding.get("file") or ""
    path=b.review_problem([finding])["review_findings"][0]["file"]
    if not path or not file.startswith(path):
        return None
    location=file[len(path):]
    match=(re.fullmatch(r":([0-9]+)(?::[0-9]+)?(?:-([0-9]+)(?::[0-9]+)?)?",location)
           or re.fullmatch(r"#L([0-9]+)(?:-L?([0-9]+))?",location))
    if not match:
        return None
    start=int(match.group(1))
    end=int(match.group(2) or start)
    return (start,end) if 0<start<=end else None


def identified_findings(record, findings):
    """Preserve attempted identity; allow genuinely independent findings,
    never ambiguous same-location restatements. Return eligible findings only."""
    windows = record.get("repair_problems", {})
    history = record.setdefault("scoped_issue_history", {})
    current = {}
    for f in findings:
        key=finding_fingerprint(f)
        if key in current and finding_bucket(current[key])!=finding_bucket(f):
            return []
        current[key]=f
    for key, f in current.items():
        bucket=finding_bucket(f)
        if key in history and history[key]!=bucket:
            return []
        if windows.get(key,{}).get("attempts",0)>0:
            history[key]=bucket
    unknown={k for k,w in windows.items() if w.get("attempts",0) and k not in history}
    eligible=[]
    for key,f in current.items():
        bucket=finding_bucket(f)
        if windows.get(key,{}).get("attempts",0)>0:
            eligible.append(f)
            continue
        prior={k for k,v in history.items() if v==bucket and windows.get(k,{}).get("attempts",0)}
        if unknown or not prior<=current.keys():
            continue
        same_bucket=[current[k] for k in prior]
        same_bucket.extend(old for old in eligible if finding_bucket(old)==bucket and finding_fingerprint(old) not in prior)
        if same_bucket:
            span=finding_span(f)
            other_spans=[finding_span(old) for old in same_bucket]
            if (not span or any(not old or not (span[1]<old[0] or old[1]<span[0]) for old in other_spans)):
                continue
        history[key]=bucket
        eligible.append(f)
    return eligible


def identify_findings(record,findings):
    return len(identified_findings(record,findings))==len({finding_fingerprint(f) for f in findings})


def bound_attempt(record, agent, entry, findings):
    """Recover only work authorized for the interrupted run, never a new finding."""
    run = entry["id"]
    bindings = record.setdefault("scoped_attempts", {})
    if run in bindings:
        return bindings[run]
    windows = record.get("repair_problems", {})
    if (record.get("last_dispatched_run") == run and record.get("last_dispatch_at")
            and record.get("delivered", [])[-1:] and record["delivered"][-1].startswith("review:")):
        keys = sorted(k for k, w in windows.items() if w.get("last_dispatch_at") == record["last_dispatch_at"])
        if keys:
            bindings[run] = keys
            return keys
    if len(agent["runs"]) == 1 and not record.get("repair_count"):
        # The initial approved assignment has not spent a correction pass.
        keys = sorted({finding_fingerprint(f) for f in findings})
        bindings[run] = keys
        return keys
    return None


def reviewed_pr_signature(pr):
    """Bind dispatch to the exact PR evidence that was independently reviewed."""
    return digest({"number":pr["number"],"head":pr["head"]["sha"],
        "base":pr["base"].get("sha"),"base_ref":pr["base"]["ref"],
        "body":pr.get("body"),"title":pr.get("title") or "",
        "task_labels":sorted(l["name"] for l in pr.get("labels",[]) if l["name"].startswith("togavsu-task:")),
        "draft":pr.get("draft")})


def save_recovery_proof(controller, record, proof):
    record["pending_scoped_proof"] = proof
    controller.save()
    controller.remote._locked_reliability_proof = proof


def recorded_integration_chain(record,start,end):
    for old,_,updated in record.get("scoped_integrations",[]):
        if start==old:
            start=updated
    return start==end


def bounded_recovery(record, receipt, integrated=False):
    receipts = record.setdefault("worker_recovery_receipts", [])
    prior = next((x for x in receipts if x["run"] == receipt["run"]), None)
    if prior:
        if ("rollover:"+receipt["run"] in record.get("delivered",[]) or
                any(prior.get(k)!=receipt.get(k) for k in ("cause","problems"))):
            return False
        same_head=prior["head"]==receipt["head"]
        if same_head and prior.get("dispatched_problems")==receipt.get("dispatched_problems"):
            return True
        # An undelivered receipt may be narrowed by a fresh locked review
        # or a verified exact direction. Never enlarge its original scope,
        # replace the original receipt, or charge another recovery.
        narrowed=set(receipt.get("dispatched_problems") or [])
        if not narrowed or not narrowed<=set(prior.get("dispatched_problems") or []):
            return False
        if not same_head and (not integrated or not recorded_integration_chain(record,prior["head"],receipt["head"])):
            return False
        authorizations=prior.setdefault("same_head_authorizations" if same_head else "integrated_authorizations",[])
        if not any(all(x.get(k)==receipt.get(k) for k in ("run","head","cause","problems","dispatched_problems")) for x in authorizations):
            authorizations.append(dict(receipt,from_head=prior["head"]))
        return True
    if sum(x["cause"] == receipt["cause"] for x in receipts) >= 3:
        return False
    receipts.append(receipt)
    return True


def verify_integrated_result(remote, record, published, head):
    """Persist verified clean updates as a chain, not one replaceable pair."""
    if not published:
        return False
    current = published
    chain = record.setdefault("scoped_integrations", [])
    for old, target, updated in chain:
        if old == current:
            current = updated
    if current == head:
        return True
    pending = record.get("updated_for")
    if not integrated_head(remote, head, current, pending):
        return False
    chain.append([current, pending[1], head])
    return True


def verified_recovery_dispatch(self, registry, agent_id, prompt, checked_head, proof):
    agent=registry[agent_id]
    if not proof or proof.get('task')!=agent.get('task') or agent.get('task') not in ALLOWED:
        raise DispatchRefused('Invalid scoped repair proof', halt=True)
    pr=self.bound(agent)
    head=pr['head']['sha']; number=pr['number']
    if proof.get("review_signature") != reviewed_pr_signature(pr) or pr.get("mergeable") is not True:
        raise DispatchRefused("Reviewed PR evidence superseded; await current locked checkpoint", halt=False)
    record=json.loads((self.work_dir/'controller.json').read_text())['tasks'][agent['task']]
    intent=record.get('intent',{})
    if (record.get('agent_id')!=agent_id or head!=agent.get('expected_head') or head!=proof.get('head')
        or checked_head not in (None,head) or not intent or record.get('completed') or record.get('halted')
        or not agent['runs'] or intent.get('previous_run') != agent['runs'][-1]['id']
        or record.get('pending_scoped_proof') != proof
        or prior_budget(self,number)!=agent.get('prior_corrections') or agent.get('prior_corrections',3)>=3):
        raise b.DispatchRefused('Exact scoped repair authority does not match persisted intent',halt=True)
    if not agent['runs'][-1].get('published'):
        raise b.DispatchRefused('Earlier scoped run unresolved',halt=True)
    decision=proof.get("agent_disposition")
    if decision and (record.get("agent_disposition")!=decision
                     or (number == T3_PASU_PR and decision.get("agent") != "t3")
                     or not valid_disposition(record,agent["runs"][-1],head)
                     or not set(proof.get("dispatched_problems",proof["problems"]))<=set(decision["problems"])):
        raise DispatchRefused("Agent direction does not match exact persisted current defect authority",halt=True)
    if proof['mode']=='review':
        if decision and decision["mode"]=="repair" and ordinary_repair_exhausted(self,record,agent,agent["runs"][-1]):
            raise DispatchRefused(RECOVERY_EXHAUSTED,halt=True)
        if proof.get('reviewed_base')!=pr['base'].get('sha'):
            raise DispatchRefused('Counted correction lacks current reviewed target',halt=False)
        windows=record.get('repair_problems',{})
        if (not intent.get('repair') or not intent['key'].startswith('review:'+head+':')
            or set(intent.get('problems',[]))!=set(proof['problems']) or not proof['problems']
            or any(windows.get(k,{}).get('attempts',3)>=3 for k in proof['problems'])):
            raise b.DispatchRefused('Three-attempt per-defect guard refused correction',halt=True)
    elif proof['mode'] in ('limit','interruption'):
        if decision and decision["mode"]!="repair":
            raise DispatchRefused("Only an ordinary repair direction may use bounded recovery",halt=True)
        if proof['mode']=='limit' and not agent['runs'][-1].get('limit_marked'):
            raise DispatchRefused('Verified admitted worker limit required',halt=True)
        if (intent.get('repair') or intent.get('key')!='rollover:'+proof['run']
            or proof['run'] != agent['runs'][-1]['id']
            or record.get('scoped_attempts', {}).get(proof['run']) != proof.get('problems')
            or not proof.get('dispatched_problems')
            or not set(proof['dispatched_problems'])<=set(proof.get('problems',[]))):
            raise b.DispatchRefused('Interruption recovery does not match exact terminal run and assigned defects',halt=True)
        rebuild=record.get("scoped_rebuild_targets",{}).get(proof["run"])
        integrated=proof.get("integrated_from")
        retained_target=proof["run"] in record.get("scoped_target_recoveries",[])
        if number in PARALLEL_PASU or rebuild or decision or retained_target:
            if (proof.get("reviewed_base")!=pr["base"]["sha"] or
                    self.gh("compare/"+pr["base"]["sha"]+"..."+head).get("behind_by")!=0):
                raise DispatchRefused("Recovery requires current integrated target and review",halt=False)
        # A current explicitly directed repair may change strategy without
        # resetting the original interrupted attempt or its recovery receipt.
        continued_rebuild = rebuild if not decision else None
        if integrated:
            prior=agent["runs"][-1]
            if ((number not in PARALLEL_PASU and not rebuild and not decision and not retained_target) or integrated!=prior.get("base") or
                    integrated!=prior.get("published",{}).get("head") or
                    not verify_integrated_result(self,record,integrated,head)):
                raise DispatchRefused("Recovery integration chain not verified",halt=True)
            if proof.get("rebuild_target")!=(proof["reviewed_base"] if continued_rebuild else None):
                raise DispatchRefused("Integrated recovery changed the admitted rebuild strategy",halt=True)
        elif proof.get("rebuild_target")!=continued_rebuild:
            raise DispatchRefused("Recovery changed the admitted rebuild strategy",halt=True)
        entries=record.get('worker_recovery_receipts',[])
        def matches(x):
            return (x['run']==proof['run'] and x['head']==head and x['cause']==proof['cause']
                    and x.get('problems')==proof.get('problems') and x.get('dispatched_problems')==proof.get('dispatched_problems'))
        original=next((x for x in entries if x["run"]==proof["run"]),None)
        def authorized_subset():
            if not original or original.get("cause")!=proof["cause"] or original.get("problems")!=proof["problems"]:
                return False
            if not set(proof["dispatched_problems"])<=set(original.get("dispatched_problems",[])):
                return False
            same_head=original["head"]==head
            if not same_head and (not integrated or not recorded_integration_chain(record,original["head"],head)):
                return False
            return any(x.get("from_head")==original["head"] and matches(x)
                       for x in original.get("same_head_authorizations" if same_head else "integrated_authorizations",[]))
        if not original or (not matches(original) and not authorized_subset()):
            raise b.DispatchRefused('Missing verified interruption receipt',halt=True)
        if sum(x['cause']==proof['cause'] for x in entries)>3:
            raise b.DispatchRefused('Three recoveries of same worker failure exhausted',halt=True)
    else:
        raise DispatchRefused('Unknown recovery mode', halt=True)
    if agent.get('worker') not in scoped_workers(number):
        raise b.DispatchRefused('Worker routing violates assigned scope',halt=True)
    latest=latest_review_check(self,head)
    if (not latest or latest.get("status")!="completed" or latest.get("conclusion")!="failure"
            or checkpoint_identity(latest)!=proof.get("checkpoint")):
        raise DispatchRefused("Authorizing checkpoint superseded; await current locked review",halt=False)
    # The independent check lookup may take time; refetch the evidence after it.
    fresh=self.bound(agent)
    if reviewed_pr_signature(fresh)!=proof["review_signature"] or fresh.get("mergeable") is not True:
        raise DispatchRefused("Reviewed PR evidence superseded; await current locked checkpoint",halt=False)
    # Existing ActionsRemote dispatch preserves GitHub workflow admission,
    # persisted registry, gateway budget, and exact base. Only the raw
    # lifetime-launch cap is replaced by the verified per-defect intent.
    return dispatch_scoped_on(self,registry,agent_id,prompt,head)


def available_local_model(remote, registry, agent_id):
    busy=set()
    lanes=dict(registry)
    for path in sorted(remote.shared_dir.glob(".build-state*/lane-agents.json")):
        if path.resolve()==remote.registry_path.resolve():
            continue
        try:
            lanes.update({str(path)+":"+k:v for k,v in json.loads(path.read_text()).items()})
        except (OSError,ValueError):
            return None
    for key,agent in lanes.items():
        if key==agent_id or agent.get("retired") or agent.get("worker")!="local" or not agent.get("runs"):
            continue
        if not any(agent["runs"][-1].get(k) for k in RUN_TERMINAL_KEYS):
            models=set(agent.get("model","").split(",")) & set(LOCAL_MODELS)
            if not models:
                return None
            busy.update(models)
    return next((model for model in LOCAL_MODELS if model not in busy),None)


def dispatch_scoped_on(remote,registry,agent_id,prompt,head):
    agent=registry[agent_id]
    if any(aid != agent_id and other.get("pr") == agent.get("pr") and not other.get("retired")
           for aid, other in registry.items()):
        raise DispatchRefused("Duplicate scoped assignment", halt=True)
    if agent.get("worker") not in scoped_workers(agent.get("pr")) or (
            agent.get("pr")==T3_PASU_PR and not transferred_runtime(agent)):
        raise DispatchRefused("Worker routing violates assigned scope",halt=True)
    if agent.get("worker")=="local":
        model=available_local_model(remote,registry,agent_id)
        if not model:
            raise b.WorkersLimited(remote.soonest_reset())
        # This single identity is persisted by the admitted dispatch. There is no
        # fallback that could send both jobs to the same physical model.
        agent["model"]=model
        remote.store(registry)
    return b.ActionsRemote.dispatch_on(remote,registry,agent_id,prompt,head)


def latest_review_check(remote, head):
    raw=list(b.github_rows(lambda page:remote.gh(f'commits/{head}/check-runs?per_page=100&page={page}')['check_runs']))
    native=[remote.native_check(x) for x in raw if x.get('name')=='Codex checkpoint']
    return b.latest_checks([x for x in native if x is not None]).get('Codex checkpoint')


def checkpoint_identity(check):
    return {"id":check["id"],"details_url":check["details_url"]}


def current_review(self,pr,spec,main):
    check=latest_review_check(self.remote,pr['head']['sha'])
    if not check or check['status']!='completed' or check.get('conclusion') not in ('success','failure'):
        return None,None,None
    report,context=self.remote.review(check)
    b.validate_review(report,context,pr,context['base'],'unassigned')
    if report.get('contract_digest')!=spec['contract_digest'] or context.get('contract_digest')!=spec['contract_digest']:
        raise ValueError('Review contract mismatch')
    if self.remote.gh('compare/'+context['base']+'...'+main).get('behind_by')!=0:
        raise ValueError('Reviewed base no longer an ancestor of target')
    return report,context,check

def compact_prompt(findings,number):
    text='\n'.join('- '+f['file']+': '+f['detail'] for f in findings)
    if any(f.get('kind')=='regression' for f in findings):
        text='Restore only behavior this PR broke, as established by the independent base/head evidence. Do not add new requirements.\n'+text
    guard=('External model policy: use only public Togavsu source and synthetic prompts. Never print token-shaped or credential-bearing values; never read secrets, .env, credential files, or environment contents. '
        'Use targeted source search and show only necessary logic, omitting credential-shaped fixture values entirely. If the gateway refuses content, do not try to evade that guard. Work on safe public source and synthetic noncredential fixtures only. '
        'Commit each finished change immediately on local lane. Limit tool output to small targeted snippets; avoid complete files or large diffs. Keep compaction summaries short. ')
    return ('Existing PR #'+str(number)+'; fix ONLY these verified locked findings. Scope findings mean remove/split unauthorized additions, never add requirements or fix removed features. '
        +guard+'Run only existing affected checks once. Put full final git rev-parse HEAD, locked criterion IDs, actual test results and exact READY FOR INDEPENDENT REVIEW if complete in lane-out/pr-body.md. No deployment, release publication, new PR, direct push, merge or controller changes.\n'+text)

def terminal_worker_cause(log, job):
    steps = [step for step in job.get("steps", []) if step.get("name") == "Run assignment"]
    if len(steps) != 1 or not steps[0].get("started_at") or not steps[0].get("completed_at"):
        return None
    import datetime as dt
    start = dt.datetime.fromisoformat(steps[0]["started_at"].replace("Z", "+00:00"))
    end = dt.datetime.fromisoformat(steps[0]["completed_at"].replace("Z", "+00:00")) + dt.timedelta(seconds=1)
    clean = re.sub(rb"\x1b\[[0-9;]*[A-Za-z]", b"", log)
    lines = []
    for line in clean.splitlines():
        stamp, sep, message = line.partition(b" ")
        if not sep:
            continue
        try:
            at = dt.datetime.fromisoformat(stamp.decode("ascii").replace("Z", "+00:00"))
        except (ValueError, UnicodeError):
            continue
        if start <= at < end:
            lines.append(message.strip())
    exits = [i for i, line in enumerate(lines) if re.fullmatch(rb"##\[error\]Process completed with exit code [1-9][0-9]*\.?", line)]
    if len(exits) != 1 or exits[0] == 0:
        return None
    terminal = lines[exits[0] - 1]
    if any(line.startswith((b"Error:", b"##[error]")) for line in lines[exits[0]+1:]):
        return None
    known = {
        b"Error: Credential-shaped content refused": "credential-shaped content refused",
        b"Error: Compaction summary reached the output token limit": "OpenCode compaction output limit",
    }
    return known.get(terminal)


def verify_interruption(self,record,agent,entry,head,committed=False):
    jid=entry.get('github_run_id')
    base=entry.get('base')
    if (not jid or entry.get('published',{}).get('head')!=head
            or (head!=base)!=committed):
        return None
    run=self.remote.gh('actions/runs/'+str(jid))
    if (run.get('id')!=jid or run.get('path')!='.github/workflows/lane-agent.yml' or run.get('event')!='workflow_dispatch' or run.get('head_branch')!='main'
        or run.get('run_attempt')!=1 or run.get('display_title')!='Lane '+entry['id']
        or run.get('status')!='completed' or run.get('conclusion')!='failure'):
        return None
    ledger=Path.home()/'.config/togavsu-controller/build-budget.sqlite3'
    with sqlite3.connect('file:'+str(ledger)+'?mode=ro',uri=True) as db:
        lease=db.execute('select job from scoped_leases where run=?',(entry['id'],)).fetchone()
    if not lease or lease[0]!=str(jid):return None
    arts=self.remote.gh('actions/runs/'+str(jid)+'/artifacts')['artifacts']
    found=[a for a in arts if a['name']=='lane-'+entry['id'] and not a['expired']
           and a['size_in_bytes']<(b.LANE_ARTIFACT_LIMIT if committed else 1000000)]
    if len(found)!=1:return None
    with zipfile.ZipFile(io.BytesIO(self.remote.gh('actions/artifacts/'+str(found[0]['id'])+'/zip',binary=True))) as z:
        # A failed lane's dirty worktree is not a published commit. The
        # trusted packager creates a bundle only for a changed committed head.
        # Require the exact unchanged result and absence of any commit bundle.
        result=[i for i in z.infolist() if i.filename=='lane-result.json' and i.file_size<1000000]
        bundles=[i for i in z.infolist() if Path(i.filename).name=='lane.bundle']
        if len(result)!=1 or len(bundles)!=int(committed):return None
        d=json.loads(z.read(result[0]))
        if committed:
            if bundles[0].filename!='lane.bundle' or bundles[0].file_size>b.LANE_ARTIFACT_LIMIT:
                return None
            with tempfile.TemporaryDirectory() as directory:
                bundle=Path(directory)/'lane.bundle'
                bundle.write_bytes(z.read(bundles[0]))
                listing=subprocess.run(['git','bundle','list-heads',str(bundle)],check=False,capture_output=True,text=True,timeout=30)
                if listing.returncode or listing.stdout.strip()!=head+' refs/heads/lane':
                    return None
            if self.remote.gh('compare/'+base+'...'+head).get('behind_by')!=0:
                return None
    if not (d.get('agent_id')==record['agent_id'] and d.get('run_id')==entry['id'] and d.get('task')==agent['task'] and d.get('branch')==agent['branch'] and d.get('head')==head and d.get('base')==base
        and d.get('claude_outcome')=='failure' and type(d.get('uncommitted')) is bool):
        return None
    jobs=self.remote.gh('actions/runs/'+str(jid)+'/jobs')['jobs'];jobs=[j for j in jobs if j['name']=='Lane agent' and j.get('run_id')==jid and j['conclusion']=='failure' and j.get('runner_name','').startswith('lawlab-togavsu-')]
    if len(jobs)!=1:return None
    log=self.remote.gh('actions/jobs/'+str(jobs[0]['id'])+'/logs',binary=True)
    if len(log)>30000000:return None
    cause=terminal_worker_cause(log,jobs[0])
    if not cause:return None
    receipt={'run':entry['id'],'job':jid,'artifact':found[0]['id'],'head':head,'cause':cause,'discarded_uncommitted':d['uncommitted'],'time':b.now()}
    if committed:
        receipt['committed_partial']=True
        receipt['base']=base
    return receipt

def refresh_scoped_target(self, spec, record, pr, head, main):
    key = [head, main]
    if record.get("updated_for") == key:
        record.setdefault("update_requested_at", b.now())
        if b.age(record["update_requested_at"]) > 900:
            return self.halt(spec["id"], record, "Accepted clean branch update did not advance within 15 minutes")
    else:
        record["updated_for"] = key
        record["update_requested_at"] = b.now()
        self.save()
        self.remote.gh("pulls/"+str(pr["number"])+"/update-branch", "PUT", {"expected_head_sha":head})
    record["waiting"] = "Await clean target integration and fresh checkpoint"
    self.save()
    return False


def same_checkpoint(current, expected):
    return bool(current and expected and current.get("status")=="completed"
                and current.get("conclusion")==expected.get("conclusion")
                and checkpoint_identity(current)==checkpoint_identity(expected))


def refresh_review_context(self,record,pr,head,main,check):
    marker="## Controller target-review refresh: "+head+" / "+main
    body=pr.get("body") or ""
    if marker in body:
        record["waiting"]="Await fresh checkpoint for current target; no duplicate update"
        self.save()
        return False
    fresh=self.remote.gh("pulls/"+str(pr["number"]))
    if (reviewed_pr_signature(fresh)!=reviewed_pr_signature(pr)
            or not same_checkpoint(latest_review_check(self.remote,head),check)):
        return False
    self.remote.gh("pulls/"+str(pr["number"]),"PATCH",
        {"body":body.rstrip()+"\n\n"+marker+"\nTarget advanced; independent review must attest to the current target. No new product requirement or test claim.\n"})
    record["waiting"]="Await fresh exact target checkpoint"
    self.save()
    return False


def known_refused_merge(record):
    intent=record.get("merge_intent",{})
    refused=record.get("merge_blocked",{})
    if not intent or intent.get("result_sha") or refused.get("head")!=intent.get("head"):
        return False
    attempted=b.parse_time(intent.get("time"))
    observed=b.parse_time(refused.get("last"))
    return bool(attempted and observed and observed>=attempted and refused.get("attempts",0))


def preserve_refused_merge(record):
    if known_refused_merge(record):
        record.setdefault("refused_merge_intents",[]).append(record.pop("merge_intent"))


def valid_disposition(record,entry,head):
    decision=record.get("agent_disposition")
    return bool(decision and decision.get("mode") in ("repair","rebuild")
                and decision.get("run")==entry["id"]
                and decision.get("head")==head
                and decision.get("published")==entry.get("published",{}).get("head")
                and decision.get("job")==entry.get("github_run_id")
                and not any(x.get("run")==entry["id"] for x in record.get("agent_dispositions",[])))


def terminal_admitted(remote,entry):
    jid=entry.get("github_run_id")
    if not jid or not entry.get("published",{}).get("head"):
        return False
    run=remote.gh("actions/runs/"+str(jid))
    if not (run.get("id")==jid and run.get("path")==".github/workflows/lane-agent.yml"
            and run.get("event")=="workflow_dispatch" and run.get("head_branch")=="main"
            and run.get("display_title")=="Lane "+entry["id"] and run.get("run_attempt")==1
            and run.get("status")=="completed" and run.get("conclusion") in ("success","failure")):
        return False
    jobs=remote.gh("actions/runs/"+str(jid)+"/jobs")["jobs"]
    admitted=[j for j in jobs if j.get("name")=="Lane agent" and j.get("run_id")==jid
              and j.get("runner_name","").startswith("lawlab-togavsu-")
              and j.get("status")=="completed" and j.get("conclusion")==run["conclusion"]]
    if len(admitted)!=1:
        return False
    ledger=Path.home()/".config/togavsu-controller/build-budget.sqlite3"
    with sqlite3.connect("file:"+str(ledger)+"?mode=ro",uri=True) as db:
        lease=db.execute("SELECT job FROM scoped_leases WHERE run=?",(entry["id"],)).fetchone()
    return bool(lease and lease[0]==str(jid))


def ordinary_repair_exhausted(remote,record,agent,entry):
    """An ordinary direction cannot race the persisted same-cause bound."""
    published=entry.get("published",{}).get("head")
    if not published or published!=entry.get("base"):
        return False  # A genuinely committed partial is a counted correction.
    receipts=record.get("worker_recovery_receipts",[])
    prior=[x for x in receipts if x["run"]!=entry["id"] or "rollover:"+entry["id"] in record.get("delivered",[])]
    exhausted={x["cause"] for x in prior if sum(y["cause"]==x["cause"] for y in prior)>=3}
    if not exhausted:
        return False
    if entry.get("limit_marked"):
        return "provider usage limit" in exhausted
    result=verify_interruption(SimpleNamespace(remote=remote),record,agent,entry,published)
    return bool(result and result["cause"] in exhausted)


def request_disposition(state,scope,number,mode,head,remote,*,actor=None):
    actor = actor or scope
    choices=dict(ASSIGNMENTS[scope])
    if number not in choices or actor != assignment_owner(number) or mode not in ("repair","rebuild") or not re.fullmatch(r"[0-9a-f]{40}",head):
        raise ValueError("Disposition outside assigned PR scope")
    specs=assignment_specs(contracts(remote),scope)
    spec=next(item for item in specs if item["existing_pr"]==number)
    released=json.loads((state/"requests.json").read_text())
    if released.get(str(number))!=spec["contract_digest"]:
        raise ValueError("Missing exact approved assignment")
    path=state/"controller.json"
    data=json.loads(path.read_text());record=data["tasks"].get(spec["id"],{})
    if record.get("completed") or record.get("intent") or record.get("merge_intent") or record.get("pr")!=number:
        raise ValueError("No safely disposable existing assignment")
    remote.specs={spec["id"]:spec}
    remote.released=released
    registry=remote.load();agent=registry.get(record["agent_id"],{})
    if number == T3_PASU_PR and not transferred_runtime(agent):
        raise ValueError("Pasu runtime handoff not verified")
    entry=agent["runs"][-1]
    pr=remote.bound(agent)
    if not exact_pr(pr,spec,BASE[scope]) or pr["head"]["sha"]!=head or agent.get("expected_head")!=head:
        raise ValueError("Disposition head moved")
    if any(l["name"].startswith("togavsu-task:") for l in pr.get("labels",[])):
        raise ValueError("Pinned assignment label changed")
    changed_files=remote.changed_files(number)
    for f in changed_files:
        paths={f["filename"],f.get("previous_filename","")}
        if paths & b.PROTECTED or any(p.startswith(("deploy/controller/",".cursor/",".github/")) for p in paths):
            raise ValueError("Protected control files cannot be disposed")
    if not verify_integrated_result(remote,record,entry.get("published",{}).get("head"),head) or not terminal_admitted(remote,entry):
        raise ValueError("Latest worker not independently verified terminal")
    if record.get("halted") not in (None,INTERRUPTED,OBSOLETE_RUN_CAP,LIMIT_HALT,RECOVERY_EXHAUSTED)+UNMATCHED_RECOVERY_HALTS:
        raise ValueError("Unsafe or unresolved non-worker halt")
    if mode=="repair" and (record.get("halted")==RECOVERY_EXHAUSTED or
            ordinary_repair_exhausted(remote,record,agent,entry)):
        raise ValueError("Identical recovery exhausted; only a distinct rebuild strategy may be considered")
    main=remote.gh("git/ref/heads/"+BASE[scope])["object"]["sha"]
    report,context,check=current_review(SimpleNamespace(remote=remote),pr,spec,main)
    if not report or report["verdict"]!="fail" or not report["findings"] or any(
            not authorized_finding(f, spec, changed_files, allow_regression=mode=="repair")
            for f in report["findings"]):
        raise ValueError("No current authorized defect for disposition")
    findings=identified_findings(record,report["findings"])
    if not findings:
        reconcile_legacy_findings(remote,record,spec,pr,main)
        findings=identified_findings(record,report["findings"])
    problems=sorted({finding_fingerprint(f) for f in findings
                    if record.get("repair_problems",{}).get(finding_fingerprint(f),{}).get("attempts",0)<3})
    if not problems:
        raise ValueError("No remaining per-defect allowance")
    if mode=="rebuild" and set(problems)!={finding_fingerprint(f) for f in report["findings"]}:
        raise ValueError("Rebuild cannot bypass exhausted or ambiguous current findings")
    if mode=="rebuild" and any(x.get("mode")=="rebuild" and set(x.get("problems",[]))&set(problems)
                                for x in record.get("agent_dispositions",[])):
        raise ValueError("Rebuild already attempted for this defect; no repeat")
    old=record.get("agent_disposition")
    if old:
        stale_regression = (any(f.get("kind")=="regression" for f in report["findings"])
                            and old.get("checkpoint")!=checkpoint_identity(check))
        pre_transfer = number == T3_PASU_PR and actor == "t3" and old.get("agent") == "pasu"
        if (old.get("agent")==actor and valid_disposition(record,entry,head)
                and old.get("mode")==mode and not stale_regression):
            return {"queued":number,"mode":mode,"head":head,"duplicate":True,"status":"already queued"}
        if (old.get("head")!=head or stale_regression or pre_transfer) and valid_disposition(record,entry,old.get("head")):
            # A changed head, checkpoint, or owner requires fresh authority.
            # Retain the old direction in history.
            record.setdefault("superseded_agent_dispositions",[]).append(record.pop("agent_disposition"))
        else:
            raise ValueError("Existing unresolved agent disposition")
    decision={"agent":actor,"mode":mode,"head":head,"run":entry["id"],"job":entry["github_run_id"],
              "published":entry["published"]["head"],"contract":spec["contract_digest"],
              "problems":problems,"checkpoint":checkpoint_identity(check),"time":b.now()}
    record["agent_disposition"]=decision
    atomic(path,data)
    return {"queued":number,"mode":mode,"head":head,"status":"verified disposition queued; controller dispatch only"}


PARALLEL_RESTRICTION = ("Parallel development: work only on independent portions of your locked criteria in this PR. "
    "Do not implement, invent, duplicate or import unmerged predecessor interfaces. Record genuinely dependency-blocked work honestly; "
    "the controller holds corrections/readiness/merge until predecessors are verified merged, refreshes the target and reviews the exact integrated head.")


def rebuild_prompt(target,prompt):
    return ("The assigned agent requested replacement of the broken implementation. Rebuild this SAME PR from trusted target "+target+
            " in the isolated lane using a normal forward commit preserving all existing history. Restore the tracked tree to that exact target, then implement ONLY the existing approved contract. Do not reset, force-push, change PR/branch identity, copy unapproved code from the broken version, change protected files or introduce new requirements. Work in small commits and keep model/tool output compact.\n"+prompt)


def recovery_prompt(record,entry,number,prompt,new_target=None,*,directed_repair=False):
    # Honor the current exact repair direction; the historical rebuild
    # record remains intact but its replacement instruction is not replayed.
    target=None if directed_repair else record.get("scoped_rebuild_targets",{}).get(entry["id"])
    if directed_repair:
        prompt="The assigned agent requested targeted correction of these current locked defects, not replacement. "+prompt
    if target:
        target=new_target or target
        prompt=rebuild_prompt(target,prompt)
    if number in PARALLEL_PASU:
        prompt=PARALLEL_RESTRICTION+"\n"+prompt
    return prompt,target


def process_reliability(self,spec,record,snapshot,main):
    task=spec.get('id');number=spec.get('existing_pr')
    if (task not in ALLOWED or snapshot.get('status') not in ('FINISHED','ERROR')
        or any(record.get(k) for k in ('intent','completed')) or (record.get('merge_intent') and not known_refused_merge(record)) or record.get('halted') not in (None,INTERRUPTED,OBSOLETE_RUN_CAP,LIMIT_HALT,RECOVERY_EXHAUSTED)+UNMATCHED_RECOVERY_HALTS):
        return self._process_existing(spec,record,snapshot,main)
    b.validate_snapshot(snapshot)
    if not self.approved_assignment(spec,record):return self._process_existing(spec,record,snapshot,main)
    registry=self.remote.load();agent=registry[record['agent_id']];entry=agent['runs'][-1]
    requires_current_target=bool(number in PARALLEL_PASU or record.get("scoped_rebuild_targets",{}).get(entry["id"])
                                 or record.get("agent_disposition",{}).get("mode") in ("repair","rebuild")
                                 or entry["id"] in record.get("scoped_target_recoveries",[]))
    if b.unobserved_run(record,snapshot) or snapshot.get('run_id')!=entry['id']:
        record['waiting']='Await verified latest dispatch; no replay'
        self.save()
        return False
    pr=self.remote.gh('pulls/'+str(number))
    if pr.get('merged'):
        return self._process_existing(spec,record,snapshot,main)
    pr=self.remote.bound(agent);head=pr['head']['sha']
    published=entry.get('published',{}).get('head')
    expected=agent.get('expected_head')
    if head!=expected:
        if not integrated_head(self.remote,head,expected,record.get('updated_for')):
            return self.halt(task,record,'Scoped head changed outside controller')
        agent['expected_head']=head
        self.remote.store(registry)
    if not verify_integrated_result(self.remote,record,published,head):
        record['waiting']='Await verified published result at current head'
        self.save()
        return False
    queued=record.get("agent_disposition")
    if queued and (queued.get("head")!=head or
                   (number == T3_PASU_PR and queued.get("agent")!="t3")) and valid_disposition(record,entry,queued.get("head")):
        record.setdefault("superseded_agent_dispositions",[]).append(record.pop("agent_disposition"))
        record["waiting"]="Agent disposition head changed; request fresh direction on exact current head"
        self.save()
        return False
    decision=record.get("agent_disposition") if valid_disposition(record,entry,head) else None
    if record.get("halted")==RECOVERY_EXHAUSTED and (not decision or decision["mode"]!="rebuild"):
        return self._process_existing(spec,record,snapshot,main)
    self.save()
    protection=self.remote.gh('branches/'+self.base.replace('/','%2F')+'/protection')
    if not protection_enforces_checkpoints(protection):
        return self.halt(task,record,'Branch protection missing')
    if pr.get('mergeable') is False:
        return self.halt(task,record,'Integration conflict; no automatic correction')
    if pr.get('mergeable') is None:
        record['waiting']='Await known integration status'
        self.save()
        return False
    behind = self.remote.gh('compare/'+main+'...'+head).get('behind_by')
    if not isinstance(behind,int):
        record['waiting']='Await verified target comparison'
        self.save()
        return False
    # Preserve the original identity/protected-file gates before any
    # clean branch integration, even while review evidence is pending.
    if any(label["name"].startswith("togavsu-task:") for label in pr.get("labels", [])):
        return self.halt(task,record,"PR assignment label contradicts pinned task identity")
    try:
        changed_files=self.remote.changed_files(number)
    except ValueError as error:
        return self.halt(task,record,str(error))
    for f in changed_files:
        paths={f['filename'],f.get('previous_filename','')}
        if paths & b.PROTECTED or any(p.startswith(('deploy/controller/','.cursor/','.github/')) for p in paths):
            return self.halt(task,record,'Worker changed protected control files')
    # A completed draft needs the same safe clean update as a ready PR.
    # An interrupted unchanged run must first recover its exact admitted head.
    try:
        report,context,check=current_review(self,pr,spec,main)
    except (ValueError,KeyError,RuntimeError,b.ReviewPending,b.ReviewSuperseded,zipfile.BadZipFile):
        if behind and snapshot['status']=='FINISHED':
            return refresh_scoped_target(self,spec,record,pr,head,main)
        record['waiting']='Await exact locked review evidence';self.save();return False
    if not report:
        if behind and snapshot['status']=='FINISHED':
            return refresh_scoped_target(self,spec,record,pr,head,main)
        record['waiting']='Await current checkpoint; no extra code dispatch';self.save();return False
    findings=report['findings']
    has_regression=any(f.get('kind')=='regression' for f in findings)
    regression_direction=bool(decision and decision.get('mode')=='repair'
        and decision.get('agent')==assignment_owner(number)
        and decision.get('contract')==spec['contract_digest']
        and decision.get('checkpoint')==checkpoint_identity(check))
    if report['verdict']=='fail' and (not findings or any(
            not authorized_finding(f,spec,changed_files,allow_regression=regression_direction) for f in findings)):
        return self.hold_review(record,head,'Unapproved or regression finding; no automatic correction')
    limit_result=bool(snapshot.get('limit') and entry.get('limit_marked') and published)
    if record.get('halted')==LIMIT_HALT and not limit_result:
        return False
    if record.get('halted')==OBSOLETE_RUN_CAP:
        record.setdefault('recovered_halts',[]).append({'reason':record.pop('halted'),'time':b.now(),
            'disposition':'Obsolete lifetime-launch refusal; exact independent locked review and retained history govern'})
        self.save()
    evidence_only=bool(findings) and all(f.get('kind')=='acceptance' and f.get('file')=='review-context.json' and 'no source change is required' in f.get('detail','').lower() for f in findings)
    interruption_result=None
    # An exact no-commit terminal receipt was saved before requesting a
    # clean target update. The verified integration chain above connects that
    # original published head to this fresh head; never verify the old job
    # as if it had run on the new head.
    integrated_interruption=False
    if snapshot['status']=='ERROR' and not limit_result and published!=head:
        prior=record.get('verified_interrupted_results',{}).get(entry['id'],{})
        if (prior.get('run')==entry['id'] and prior.get('head')==published==entry.get('base')
                and prior.get('job')==entry.get('github_run_id') and type(prior.get('job')) is int
                and type(prior.get('artifact')) is int
                and prior.get('cause') in ('OpenCode compaction output limit','credential-shaped content refused')
                and type(prior.get('discarded_uncommitted')) is bool):
            interruption_result=prior
            integrated_interruption=True
    if snapshot['status']=='ERROR' and not limit_result and not interruption_result and (
            evidence_only or report['verdict']=='pass' or
            (requires_current_target and published==entry.get("base")==head)):
        try:
            interruption_result=verify_interruption(self,record,agent,entry,published)
        except (ValueError,KeyError,RuntimeError,sqlite3.Error,zipfile.BadZipFile):
            interruption_result=None
        if interruption_result:
            record.setdefault('verified_interrupted_results',{})[entry['id']]=interruption_result
            self.save()
    partial_result=None
    if snapshot["status"]=="ERROR" and not limit_result and published!=entry.get("base") and (agent.get("worker")=="local" or decision):
        try:
            partial_result=verify_interruption(self,record,agent,entry,published,committed=True)
        except (ValueError,KeyError,RuntimeError,sqlite3.Error,zipfile.BadZipFile,OSError,subprocess.TimeoutExpired):
            partial_result=None
        if partial_result and partial_result.get("cause")!="OpenCode compaction output limit":
            if not (decision and number in (313,318) and partial_result.get("cause")=="credential-shaped content refused"):
                partial_result=None
        if partial_result:
            record.setdefault("verified_partial_results",{})[entry["id"]]=partial_result
            self.save()
    # An explicit agent instruction is bound to a real terminal run and
    # same contract. It does not erase earlier attempts or a worker safety cap.
    directed=False
    if decision and decision.get("mode")=="repair" and ordinary_repair_exhausted(self.remote,record,agent,entry):
        record.setdefault("superseded_agent_dispositions",[]).append(record.pop("agent_disposition"))
        return self.halt(task,record,RECOVERY_EXHAUSTED)
    if decision and decision.get("contract")==spec["contract_digest"]:
        if decision["published"]==published and terminal_admitted(self.remote,entry):
            if snapshot["status"]=="FINISHED" or partial_result or limit_result or interruption_result:
                directed=True
            elif snapshot["status"]=="ERROR":
                try:
                    directed=bool(verify_interruption(self,record,agent,entry,published))
                except (ValueError,KeyError,RuntimeError,sqlite3.Error,zipfile.BadZipFile):
                    directed=False
    if has_regression and not directed:
        return self.hold_review(record,head,'Introduced regression requires verified terminal exact-head repair direction')
    # Resume the same no-commit attempt only for its bound defects. A
    # fresh independent checkpoint can replace them with a genuinely distinct
    # locked finding, with or without integration. Honor a fresh exact direction as a counted
    # correction, retaining the original attempt and all recovery receipts.
    directed_recovery=bool(directed and decision["mode"]=="repair" and
        snapshot["status"]=="ERROR" and published==entry.get("base"))
    if directed_recovery:
        prior=bound_attempt(record,agent,entry,findings)
        requested=set(decision["problems"]) & {finding_fingerprint(f) for f in findings}
        if not requested and report["verdict"]=="fail":
            record.setdefault("superseded_agent_dispositions",[]).append(record.pop("agent_disposition"))
            record["waiting"]="Repair direction superseded by fresh locked findings; request on current head"
            self.save()
            return False
        if prior and requested and not (set(prior) & requested):
            directed_recovery=False
        else:
            directed=False
    terminal_result=limit_result or bool(interruption_result) or bool(partial_result)
    current_target_terminal=(requires_current_target and snapshot["status"]=="ERROR" and
                       published==entry.get("base") and (limit_result or interruption_result))
    if current_target_terminal:
        # Persist the verified original attempt before any head refresh,
        # even when an explicit rebuild was requested. The direction can
        # expire on integration; the terminal classification and bound
        # recovery allowance must not expire with it.
        bound_attempt(record,agent,entry,findings)
        retained=record.setdefault("scoped_target_recoveries",[])
        if entry["id"] not in retained:
            retained.append(entry["id"])
        self.save()
        if not directed:
            if behind:
                return refresh_scoped_target(self,spec,record,pr,head,main)
            if context.get("base")!=main:
                return refresh_review_context(self,record,pr,head,main,check)
    if (requires_current_target and snapshot["status"]=="ERROR" and not directed
            and published==entry.get("base") and not current_target_terminal and (behind or context.get("base")!=main)):
        record["waiting"]="Await verified terminal result before target integration"
        self.save()
        return False
    completed_result=snapshot['status']=='FINISHED' or (terminal_result and (evidence_only or report['verdict']=='pass'))
    if behind and (completed_result or directed or partial_result):
        return refresh_scoped_target(self,spec,record,pr,head,main)
    if (completed_result or directed or partial_result) and context.get('base')!=main:
        return refresh_review_context(self,record,pr,head,main,check)
    if terminal_result and completed_result and record.get('halted') in (INTERRUPTED,LIMIT_HALT):
        record.setdefault('recovered_halts',[]).append({'reason':record.pop('halted'),'time':b.now(),
            'disposition':'Verified terminal published result; independent evidence disposition, no extra worker'})
        self.save()
    if completed_result and (evidence_only or (report['verdict']=='pass' and pr.get('draft'))):
        return reconcile_evidence(self,spec,record,pr,head,report,context,check,protection,evidence_only)
    if terminal_result and report['verdict']=='pass':
        return reconcile_terminal_pass(self,spec,record,snapshot,pr,head,main,report,context,check,protection)
    if report['verdict']=='pass' or evidence_only:
        return self._process_existing(spec,record,snapshot,main)
    # Current bound PR is open and the refusal happened after this exact
    # intent; retain history, but do not let that obsolete merge intent
    # block a newly validated correction. Unknown/accepted merges stay held.
    preserve_refused_merge(record)
    self.save()
    identified=identified_findings(record,findings)
    if len(identified)<len(findings):
        reconcile_legacy_findings(self.remote,record,spec,pr,main)
        identified=identified_findings(record,findings)
    if not identified:
        record['waiting']='Ambiguous defect identity; prior attempts retained, no new correction'
        self.save()
        return False
    findings=identified
    # Required locked review and protected-file checks precede any rollover;
    # never continue an earlier prompt on an undirected regression or unknown head.
    integrated_rollover=bool(current_target_terminal and published!=head and not directed)
    if integrated_rollover:
        bindings=record.get("scoped_attempts",{}).get(entry["id"],[])
        integrated_rollover=bool(set(bindings)&{finding_fingerprint(f) for f in findings})
    limit = limit_result and (published == head or integrated_rollover)
    if limit and not directed and snapshot['status']=='ERROR' and entry.get('base')==published:
        problems=bound_attempt(record,agent,entry,findings)
        if problems is None:
            return self.halt(task,record,'Worker limit attempt identity unavailable')
        current=[f for f in findings if finding_fingerprint(f) in problems
                 and (not directed_recovery or finding_fingerprint(f) in decision["problems"])]
        if not current:
            # Never replay an old attempt for a distinct current finding.
            # Waiting preserves eligibility for a fresh exact agent direction.
            record["waiting"]="Prior recovery findings no longer match; await fresh locked disposition"
            self.save()
            return False
        dispatched=sorted({finding_fingerprint(f) for f in current})
        receipt={'run':entry['id'],'head':head,'cause':'provider usage limit','problems':problems,
                 'dispatched_problems':dispatched,'time':b.now()}
        if not bounded_recovery(record,receipt,integrated=integrated_rollover):
            return self.halt(task,record,'Three verified recoveries of identical worker failure exhausted')
        prompt,rebuild_target=recovery_prompt(record,entry,number,compact_prompt(current,number),main if integrated_rollover else None,directed_repair=directed_recovery)
        proof=dict(receipt,task=task,mode='limit',review_signature=reviewed_pr_signature(pr),checkpoint=checkpoint_identity(check))
        if directed_recovery:
            proof["agent_disposition"]=decision
        if requires_current_target:
            proof["reviewed_base"]=context["base"]
        if integrated_rollover:
            proof["integrated_from"]=published
        if rebuild_target:
            proof["rebuild_target"]=rebuild_target
        old=record.pop('halted',None)
        if old:
            record.setdefault('recovered_halts',[]).append({'reason':old,'time':b.now(),'run':entry['id'],'disposition':'Verified provider limit'})
        save_recovery_proof(self,record,proof)
        try:
            self.followup(task,record,snapshot,'rollover:'+entry['id'],
                'Continue the same approved correction after the verified provider limit. '+prompt,repair=False)
        finally:
            self.remote._locked_reliability_proof=None
        return False
    prompt=compact_prompt(findings,number)
    if snapshot['status']=='ERROR' and (integrated_rollover or not (directed or partial_result or integrated_interruption or (limit_result and (entry.get('base')!=head or published!=head)))):
        if integrated_rollover:
            receipt=dict(interruption_result,head=head,source_head=published)
        elif interruption_result and published==head:
            receipt=dict(interruption_result)
        else:
            try:receipt=verify_interruption(self,record,agent,entry,head)
            except (ValueError,KeyError,RuntimeError,sqlite3.Error,zipfile.BadZipFile):receipt=None
        if not receipt:return self._process_existing(spec,record,snapshot,main)
        problems=bound_attempt(record,agent,entry,findings)
        if problems is None:
            return self.halt(task,record,'Interrupted attempt identity not verified')
        findings=[f for f in findings if finding_fingerprint(f) in problems
                  and (not directed_recovery or finding_fingerprint(f) in decision["problems"])]
        if not findings:
            # Never replay an old attempt for a distinct current finding.
            # Waiting preserves eligibility for a fresh exact agent direction.
            record["waiting"]="Prior recovery findings no longer match; await fresh locked disposition"
            self.save()
            return False
        prompt=compact_prompt(findings,number)
        receipt['problems']=problems
        receipt['dispatched_problems']=sorted({finding_fingerprint(f) for f in findings})
        if not bounded_recovery(record,receipt,integrated=integrated_rollover):
            return self.halt(task,record,'Three verified recoveries of identical worker failure exhausted')
        old=record.pop('halted',None)
        record.setdefault('recovered_halts',[]).append({'reason':old,'time':b.now(),'run':receipt['run'],'disposition':'Verified failed worker produced no commit; same approved assignment, safe bounded recovery','cause':receipt['cause']})
        self.save()
        proof={'task':task,'head':head,'mode':'interruption','run':receipt['run'],'cause':receipt['cause'],'problems':problems,'dispatched_problems':receipt['dispatched_problems'],'review_signature':reviewed_pr_signature(pr),'checkpoint':checkpoint_identity(check)}
        if directed_recovery:
            proof["agent_disposition"]=decision
        prompt,rebuild_target=recovery_prompt(record,entry,number,prompt,main if integrated_rollover else None,directed_repair=directed_recovery)
        if requires_current_target:
            proof["reviewed_base"]=context["base"]
        if integrated_rollover:
            proof["integrated_from"]=published
        if rebuild_target:
            proof["rebuild_target"]=rebuild_target
        # Explicitly avoid replaying credential-shaped content. A new prompt,
        # not the old session/tool output, goes through the unchanged gateway.
        save_recovery_proof(self,record,proof)
        try:
            self.followup(task,record,snapshot,'rollover:'+entry['id'],'Recover after verified '+receipt['cause']+'. Start a clean session from the same exact head. '+prompt,repair=False)
        finally:self.remote._locked_reliability_proof=None
        return False
    if behind:
        return refresh_scoped_target(self,spec,record,pr,head,main)
    if context.get('base')!=main:
        return refresh_review_context(self,record,pr,head,main,check)
    if directed_recovery:
        record["waiting"]="Ordinary no-commit direction requires matching authenticated recovery findings"
        self.save()
        return False
    if directed:
        if decision["mode"]=="rebuild" and {finding_fingerprint(f) for f in report["findings"]}!=set(decision["problems"]):
            record["waiting"]="Rebuild disposition superseded by fresh locked findings; request on current head"
            record.setdefault("superseded_agent_dispositions",[]).append(record.pop("agent_disposition"))
            self.save()
            return False
        findings=[f for f in findings if finding_fingerprint(f) in decision["problems"]]
        if not findings:
            record["waiting"]="Agent disposition superseded by fresh locked findings; request on current head"
            record.setdefault("superseded_agent_dispositions",[]).append(record.pop("agent_disposition"))
            self.save()
            return False
        prompt=compact_prompt(findings,number)
    problem=b.review_problem(findings);fingerprints=b.problem_fingerprints(problem)
    windows=record.get('repair_problems',{})
    exhausted={k for k in fingerprints if windows.get(k,{}).get('attempts',0)>=3}
    if exhausted:
        if directed and decision["mode"]=="rebuild":
            record["waiting"]="Rebuild refused: current defect correction limit exhausted"
            self.save()
            return False
        findings=[f for f in findings if not exhausted.intersection(b.problem_fingerprints(b.review_problem([f])))]
        if not findings:
            record['stalled']={'kind':'no_progress','reason':'Three tries on the same exact locked defect exhausted; no additional repeat','fingerprints':sorted(exhausted)}
            self.save()
            return False
        problem=b.review_problem(findings)
        fingerprints=b.problem_fingerprints(problem)
        prompt=compact_prompt(findings,number)
    if record.get('stalled',{}).get('kind')=='correction_ceiling':
        record.setdefault('recovered_halts',[]).append({'reason':record.pop('stalled'),'time':b.now(),'disposition':'Owner rule: distinct exact defect has its own three-try window; prior history retained','head':head,'fingerprints':fingerprints})
    record['agent_status']=snapshot['status']
    if directed or partial_result or limit_result or integrated_interruption:
        if record.get('halted') in (INTERRUPTED,LIMIT_HALT,RECOVERY_EXHAUSTED)+UNMATCHED_RECOVERY_HALTS:
            record.setdefault('recovered_halts',[]).append({'reason':record.pop('halted'),'time':b.now(),'disposition':'Verified terminal published result, fresh locked review; prior history retained'})
    if directed and decision["mode"]=="rebuild":
        prompt=rebuild_prompt(main,prompt)
    elif directed:
        prompt="The assigned agent requested a targeted correction of these current locked defects. "+prompt
    b.observe_dispatch(record,snapshot);self.save()
    proof={'task':task,'head':head,'mode':'review','problems':fingerprints,'reviewed_base':context['base'],'review_signature':reviewed_pr_signature(pr),'checkpoint':checkpoint_identity(check)}
    if directed:
        proof["agent_disposition"]=decision
    save_recovery_proof(self,record,proof)
    old=self.plan.get('max_corrections_per_assignment',3)
    # Only for this exact authenticated review; three-per-problem logic and
    # all fingerprints stay in the original followup implementation.
    self.plan['max_corrections_per_assignment']=max(old,record.get('correction_volume',0)-record.get('correction_base',0)+1)
    try:
        self.followup(task,record,snapshot,'review:'+head,prompt,repair=True,problem=problem)
    finally:
        self.plan['max_corrections_per_assignment']=old
        self.remote._locked_reliability_proof=None
    return False


def reconcile_terminal_pass(self,spec,record,snapshot,pr,head,main,report,context,check,protection):
    """A published, independently accepted result can be merge-ready despite
    the worker's terminal interruption. Preserve its actual ERROR outcome and re-use
    the same normal protected merge path, never synthesize a CI or worker receipt."""
    checks=self.remote.checks(head)
    required=b.REQUIRED|set(spec.get("required_checks",[]))|set(protection["required_status_checks"]["contexts"])
    if (not required<=set(protection["required_status_checks"]["contexts"]) or not required<=checks.keys()
            or not same_checkpoint(checks.get("Codex checkpoint"),check)
            or not all(b.check_satisfied(x) for x in checks.values()) or check.get("conclusion")!="success"):
        record["waiting"]="Await exact-head native checks for published terminal result"
        self.save()
        return False
    fresh=self.remote.gh("pulls/"+str(pr["number"]))
    if not exact_pr(fresh,spec,self.base) or reviewed_pr_signature(fresh)!=reviewed_pr_signature(pr):
        return False
    b.validate_review(report,context,fresh,main,"unassigned")
    record["verified_terminal_result"]={"head":head,"run":snapshot["run_id"],"worker_status":snapshot["status"],
        "check":check["id"],"time":b.now(),"basis":"Published result independently accepted with all native CI verified"}
    self.save()
    # Explicit scoped completion disposition; the actual ERROR snapshot
    # remains unchanged. The base controller's ordinary review and merge gates
    # run again. The in-memory authority is not reused by later ticks.
    self._verified_terminal_completion=(record["agent_id"],snapshot["run_id"],head)
    try:
        return self._process_existing(spec,record,snapshot,main)
    finally:
        self._verified_terminal_completion=None


def reconcile_evidence(self,spec,record,pr,head,report,context,check,protection,evidence_only):
    body=pr.get('body') or ''
    checks=self.remote.checks(head)
    required=b.REQUIRED|set(spec.get('required_checks',[]))|set(protection['required_status_checks']['contexts'])
    if (not required<=set(protection['required_status_checks']['contexts']) or not required<=checks.keys() or any(x['status']!='completed' for x in checks.values())
        or not same_checkpoint(checks.get('Codex checkpoint'),check)
        or any(not b.check_satisfied(x) for k,x in checks.items() if k!='Codex checkpoint')):
        record['waiting']='Await exact-head hosted checks; no coding pass for evidence';self.save();return False
    if evidence_only:
        marker='## Integration-lead CI receipt: '+head
        if marker in body:
            record['waiting']='Exact-head CI already documented; no duplicate edit or extra repair';self.save();return False
        lines=[marker,'','Verified native GitHub checks at exact revision `'+head+'` (worker test evidence above remains as originally reported):','']
        for name,x in sorted(checks.items()):
            if name!='Codex checkpoint' and b.check_satisfied(x):
                lines.append('- '+name+': '+('not selected by verified product routing' if x.get('not_selected') else x['conclusion'])+' — '+x['details_url'])
        fresh=self.remote.gh('pulls/'+str(pr['number']))
        if (not exact_pr(fresh,spec,self.base) or reviewed_pr_signature(fresh)!=reviewed_pr_signature(pr)
                or not same_checkpoint(latest_review_check(self.remote,head),check)):
            return False
        b.validate_review(report,context,fresh,fresh['base']['sha'],'unassigned')
        self.remote.gh('pulls/'+str(pr['number']),'PATCH',{'body':body.rstrip()+'\n\n'+'\n'.join(lines)+'\n'})
        record['waiting']='Fresh checkpoint after exact-head CI receipt';self.event(spec['id'],'Added exact-head CI evidence without coding pass');self.save();return False
    # A valid independent pass and actual green CI are stronger readiness
    # evidence than the worker's magic phrase. Integration lead records the
    # disposition; ready-for-review starts the normal fresh checkpoint.
    if check.get('conclusion')!='success' or not all(b.check_satisfied(x) for x in checks.values()):
        return False
    fresh=self.remote.gh('pulls/'+str(pr['number']))
    if (not fresh.get('draft') or not exact_pr(fresh,spec,self.base)
            or reviewed_pr_signature(fresh)!=reviewed_pr_signature(pr)
            or not same_checkpoint(latest_review_check(self.remote,head),check)):
        return False
    b.validate_review(report,context,fresh,fresh['base']['sha'],'unassigned')
    record.setdefault('integration_ready_dispositions',[]).append({'head':head,'check':check['id'],'time':b.now(),
        'basis':'Exact locked independent pass and all native checks verified; no invented test evidence'})
    self.save()
    self.remote.graphql('mutation($id:ID!){markPullRequestReadyForReview(input:{pullRequestId:$id}){pullRequest{id}}}',{'id':fresh['node_id']})
    record['waiting']='Await fresh protected checkpoint following verified readiness';self.save();return False


# Provisioned guarded Render-1 identities for these scoped lanes only.
SCOPED_CODEX_RUNNERS = {"render-1-codex": 21, "render-1-codex-2": 30, "render-1-codex-3": 43,
                       "render-1-codex-4": 44, "render-1-codex-5": 45, "render-1-codex-6": 46}


def transferred_runtime(agent):
    transfer=agent.get("owner_transfer",{})
    return (agent.get("pr")==T3_PASU_PR and transfer.get("to")=="t3"
            and transfer.get("contract")==agent.get("contract_digest")
            and agent.get("worker") in EXTERNAL_T3)

def transfer_runtime(remote, state):
    """One existing record, one verified terminal predecessor run; historical
    local lease remains an audit receipt but cannot be used after publication."""
    data=json.loads((state/"controller.json").read_text())
    record=data["tasks"].get("pr-364",{})
    registry=remote.load()
    agent=registry.get(record.get("agent_id"),{})
    if (record.get("pr")!=364 or agent.get("pr")!=364 or agent.get("retired")
            or any(a is not agent and not a.get("retired") and a.get("pr")==364 for a in registry.values())):
        return False
    if transferred_runtime(agent):
        return True
    if (record.get("completed") or record.get("intent")
            or record.get("merge_intent") or agent.get("worker")!="local"
            or agent.get("owner_transfer") or not agent.get("runs")):
        return False
    entry=agent["runs"][-1]
    pr=remote.bound(agent)
    head=pr["head"]["sha"]
    if (head!=agent.get("expected_head") or not terminal_admitted(remote,entry)
            or not verify_integrated_result(remote,record,entry["published"]["head"],head)):
        return False
    # The pre-transfer record is retained on the same agent. No historical
    # corrections, receipts or lease rows are removed or rewritten.
    with assignment_routing(remote,364):
        worker=remote.pick(registry)
        model=remote.worker_model(worker)
    if worker not in EXTERNAL_T3 or not model:
        return False
    agent["owner_transfer"]={"from":"pasu","to":"t3","worker":agent["worker"],
        "model":agent["model"],"run":entry["id"],"job":entry["github_run_id"],
        "head":head,"contract":agent["contract_digest"],"time":now()}
    agent["worker"],agent["model"]=worker,model
    remote.store(registry)
    return True


class ScopedRemote(ActionsRemote):
    def reroute(self,registry,agent_id):
        agent=registry[agent_id]
        if agent.get("pr")==T3_PASU_PR:
            if not transferred_runtime(agent):
                raise DispatchRefused("Await verified terminal scoped handoff",halt=False)
            with assignment_routing(self,T3_PASU_PR):
                if agent["worker"] == "cheaper-paid":
                    others = {aid: other for aid, other in registry.items() if aid != agent_id}
                    for worker in self.shares:
                        if self.limited(worker) or self.full(worker, others):
                            continue
                        model = self.worker_model(worker)
                        if not model:
                            continue
                        undo = {"worker": agent["worker"], "model": agent.get("model")}
                        agent.setdefault("rollovers", []).append({
                            "from": agent["worker"], "to": worker, "time": now(),
                            "reason": "Free route available at dispatch", "undo": undo,
                        })
                        agent["worker"], agent["model"] = worker, model
                        self.store(registry)
                        return {"head": None}
                return super().reroute(registry,agent_id)
        return super().reroute(registry,agent_id)

    def checkpoint_runner_allowed(self, job):
        name = job.get("runner_name")
        return name in SCOPED_CODEX_RUNNERS and job.get("runner_id") == SCOPED_CODEX_RUNNERS[name]

    def bound(self, agent):
        spec = self.specs[agent["task"]]
        if ((self.work_dir / "STOP").exists() or self.released.get(str(spec["existing_pr"])) != spec["contract_digest"]
                or agent.get("contract_digest") != spec["contract_digest"] or agent.get("pr") != spec["existing_pr"] or agent.get("branch") != spec["branch"]):
            raise LaneRejected("Scoped lane not admitted")
        if digest(contracts(self)["pr:" + str(agent["pr"])]) != spec["contract_digest"]:
            raise LaneRejected("Trusted acceptance contract changed")
        pr = self.gh("pulls/" + str(agent["pr"]))
        if not exact_pr(pr, spec, self.base):
            raise LaneRejected("Existing PR identity changed")
        return pr

    def dispatch_on(self, registry, agent_id, prompt, checked_head=None):
        agent = registry[agent_id]
        pr = self.bound(agent)
        if agent.get("worker") not in scoped_workers(agent["pr"]) or (
                agent.get("pr")==T3_PASU_PR and not transferred_runtime(agent)):
            raise DispatchRefused("Worker routing violates assigned scope", halt=True)
        proof = getattr(self, "_locked_reliability_proof", None)
        if proof is not None:
            return verified_recovery_dispatch(self, registry, agent_id, prompt, checked_head, proof)
        if agent.get("prior_corrections", 3) >= 3 or agent.get("prior_corrections", 3) + len(agent["runs"]) >= 4:
            raise DispatchRefused("Initial run plus three corrections exhausted", halt=True)
        if agent["runs"] and not any(agent["runs"][-1].get(k) for k in ("published", "rejected", "refused", "lost", "stopped")):
            raise DispatchRefused("Earlier scoped run is unresolved", halt=True)
        expected = agent.get("expected_head")
        if pr["head"]["sha"] != expected or (checked_head is not None and checked_head != expected):
            raise DispatchRefused("Scoped revision changed outside controller", halt=True)
        return dispatch_scoped_on(self,registry,agent_id,prompt,expected)

    def publish(self, agent_id, agent, entry, github):
        pr = self.bound(agent)
        if pr["head"]["sha"] != entry["base"] or agent.get("expected_head") != entry["base"]:
            raise LaneRejected("Scoped PR changed during admitted run")
        ledger = Path.home() / ".config/togavsu-controller/build-budget.sqlite3"
        with sqlite3.connect("file:" + str(ledger) + "?mode=ro", uri=True) as db:
            lease = db.execute("SELECT job FROM scoped_leases WHERE run=?", (entry["id"],)).fetchone()
        if not lease or lease[0] != str(github["id"]):
            raise LaneRejected("Result is not from the admitted scoped job")
        result = super().publish(agent_id, agent, entry, github)
        if result.get("head"):
            agent["expected_head"] = result["head"]
        return result


class ScopedController(Controller):
    def launch_dependencies_ready(self,spec):
        if super().launch_dependencies_ready(spec):
            return True
        if self.base!="build/pasu" or spec.get("existing_pr") not in PARALLEL_PASU:
            return False
        # Only already released and admitted predecessor PRs can be developed
        # ahead of merge. The initial provider-catalog predecessor must be merged.
        return bool(self.tasks.get("pr-362",{}).get("completed")) and all(
            self.tasks.get(dep,{}).get("submitted") or self.tasks.get(dep,{}).get("completed")
            for dep in spec["depends_on"])

    def existing_pr_prompt(self,spec,prompt):
        if self.base=="build/pasu" and not super().launch_dependencies_ready(spec):
            return prompt+"\n\n"+PARALLEL_RESTRICTION
        return prompt

    def approved_assignment(self, spec, record):
        try:
            number = spec["existing_pr"]
            expected = spec_for(contracts(self.remote), number, spec["branch"],
                                int(spec["depends_on"][0][3:]) if spec["depends_on"] else None)
            return (expected == spec and record.get("pr") == number
                    and record.get("expected_branch") == spec["branch"]
                    and self.remote.released.get(str(number)) == spec["contract_digest"])
        except (KeyError, ValueError, RuntimeError, TypeError):
            return False

    def launch(self, spec, main):
        task, number = spec["id"], spec["existing_pr"]
        record = self.tasks.setdefault(task, {"agent_id": "bc-" + str(uuid.uuid4()),
            "pr": number, "expected_branch": spec["branch"], "repair_count": 0})
        if not self.approved_assignment(spec, record):
            return self.halt(task, record, "Scoped acceptance lock missing or changed")
        prior = prior_budget(self.remote, number)
        record["historical_corrections"] = HISTORY[number][1]
        if number in OWNER_RESET and prior == 0:
            record["correction_reset_approval"] = OWNER_RESET[number]
        record["correction_volume"] = max(record.get("correction_volume", 0), prior)
        record["repair_count"] = max(record.get("repair_count", 0), prior)
        if prior >= 3:
            return self.halt(task, record, "Prior correction allowance exhausted or unverified; no automated reset")
        pr = self.remote.gh("pulls/" + str(number))
        if not exact_pr(pr, spec, self.base):
            return self.halt(task, record, "Existing PR identity changed")
        if any(l["name"].startswith("togavsu-task:") for l in pr.get("labels", [])):
            return self.halt(task, record, "Unexpected task label; do not substitute another assignment")
        protection = self.remote.gh("branches/" + self.base + "/protection")
        if not protection_enforces_checkpoints(protection):
            return self.halt(task, record, "Branch protection missing")
        # Pasu must have the actual approved registry/rules sync first, not merely a
        # local worktree. Control-plane approval and any read-only protection are
        # verified from trusted main before runtime dispatch.
        if self.base == "build/pasu":
            data = self.remote.gh("contents/docs/build/acceptance-locks.json?ref=build%2Fpasu")
            pasu = json.loads(base64.b64decode(data["content"]))["contracts"]
            if digest(pasu.get("pr:" + str(number))) != spec["contract_digest"]:
                record["waiting"] = "Pasu trusted rule sync not merged"
                self.save()
                return
        head = pr["head"]["sha"]
        expected = record.get("expected_head", HISTORY[number][0])
        if not integrated_head(self.remote, head, expected, record.get("update_requested")):
            return self.halt(task, record, "Admission head changed outside controller")
        record["expected_head"] = head
        self.save()
        compare = self.remote.gh("compare/" + main + "..." + head)
        if compare.get("behind_by") != 0:
            key = [head, main]
            if pr.get("mergeable") is False:
                return self.halt(task, record, "Integration conflict; bounded lead disposition required")
            if pr.get("mergeable") is True and record.get("update_requested") != key:
                record["update_requested"] = key
                self.save()
                self.remote.gh("pulls/" + str(number) + "/update-branch", "PUT", {"expected_head_sha": head})
            record["waiting"] = "Await current target integration and exact-head checks"
            self.save()
            return
        registry = self.remote.load()
        agent = registry.get(record["agent_id"])
        if agent is None:
            if number==T3_PASU_PR:
                record["waiting"]="Await existing runtime handoff; no replacement agent"
                self.save()
                return
            worker = self.remote.pick(registry)
            record["starting_sha"] = head
            registry[record["agent_id"]] = {"task": task, "branch": spec["branch"],
                "pr": number, "pr_url": pr["html_url"], "starting_sha": head, "expected_head": head,
                "assignment": "", "prior_corrections": prior, "contract_digest": spec["contract_digest"], "worker": worker, "model": self.remote.worker_model(worker),
                "created_at": now(), "runs": []}
            self.remote.store(registry)
            self.save()
        elif agent.get("expected_head") != head:
            return self.halt(task, record, "Stored lane head changed before dispatch")
        super().launch(spec, main)

    def process(self, spec, record, snapshot, main):
        if self.base=="build/pasu":
            if spec["existing_pr"]==T3_PASU_PR and not transferred_runtime(self.remote.load().get(record.get("agent_id"),{})):
                record["waiting"]="Await verified terminal handoff to T3"
                self.save()
                return False
            predecessors=[s for s in self.plan["tasks"] if s["existing_pr"]<spec["existing_pr"]]
            if not all(self.tasks.get(prev["id"],{}).get("completed") for prev in predecessors):
                # Active work remains observed by the normal tick. A terminal
                # later PR cannot request a correction, mark ready or merge
                # until the entire preceding sequence is verified complete.
                record["agent_status"]=snapshot["status"]
                record["waiting"]="Parallel development: await verified predecessor merge before integration"
                self.save()
                return False
            for prev in predecessors:
                receipt=self.tasks.get(prev["id"],{}).get("completed",{})
                prior=self.remote.gh("pulls/"+str(prev["existing_pr"]))
                if (not prior.get("merged") or not exact_pr(prior,prev,self.base,open_only=False)
                        or receipt.get("head")!=prior["head"]["sha"] or receipt.get("merge_sha")!=prior.get("merge_commit_sha")):
                    record["waiting"]="Predecessor merge receipt does not match GitHub"
                    self.save()
                    return False
        # A lost merge response is reconciled under the existing exact merge
        # intent, not by dispatching a worker or inventing a success snapshot.
        receipt=record.get("verified_terminal_result", {})
        merge=record.get("merge_intent", {})
        if (merge and not known_refused_merge(record) and receipt.get("head")==merge.get("head")
                and receipt.get("run")==snapshot.get("run_id")
                and receipt.get("worker_status")==snapshot.get("status")=="ERROR"):
            self._verified_terminal_completion=(record["agent_id"],snapshot["run_id"],receipt["head"])
            try:
                return self._process_existing(spec,record,snapshot,main)
            finally:
                self._verified_terminal_completion=None
        return process_reliability(self, spec, record, snapshot, main)

    def published_result_ready(self, record, snapshot):
        receipt=record.get("verified_terminal_result", {})
        authority=getattr(self,"_verified_terminal_completion",None)
        return (super().published_result_ready(record,snapshot)
                or (snapshot["status"]=="ERROR" and receipt.get("worker_status")=="ERROR"
                    and receipt.get("run")==snapshot.get("run_id")
                    and authority==(record.get("agent_id"),snapshot.get("run_id"),receipt.get("head"))))

    def _process_existing(self, spec, record, snapshot, main):
        if not self.approved_assignment(spec, record):
            return self.halt(spec["id"], record, "Trusted contract changed")
        if self.published_result_ready(record,snapshot) and not record.get("halted") and not record.get("completed"):
            pr = self.remote.gh("pulls/" + str(spec["existing_pr"]))
            if not exact_pr(pr, spec, self.base, open_only=not bool(record.get("merge_intent"))):
                return self.halt(spec["id"], record, "Existing PR identity changed")
            if not pr.get("merged"):
                registry = self.remote.load()
                agent = registry[record["agent_id"]]
                expected = agent.get("expected_head")
                head = pr["head"]["sha"]
                if not integrated_head(self.remote, head, expected, record.get("updated_for")):
                    return self.halt(spec["id"], record, "Scoped head changed outside controller")
                if head != expected:
                    agent["expected_head"] = head
                    self.remote.store(registry)
            if pr.get("draft"):
                record["waiting"] = "Await exact verified independent review and native CI"
                self.save()
                return False
        if self.published_result_ready(record,snapshot) and not record.get("completed") and not record.get("halted"):
            protection = self.remote.gh("branches/" + self.base.replace("/", "%2F") + "/protection")
            required = REQUIRED | set(spec.get("required_checks", []))
            if not protection_enforces_checkpoints(protection) or not required <= set(protection["required_status_checks"]["contexts"]):
                return self.halt(spec["id"], record, "Required branch protection absent; no automatic protection change")
        return super().process(spec, record, snapshot, main)

    def acknowledge(self, record, run_id):
        proof = record.get("pending_scoped_proof")
        if proof:
            record.setdefault("scoped_attempts", {})[run_id] = proof.get("dispatched_problems",proof["problems"])
            rebuild_target=proof.get("rebuild_target")
            if proof.get("agent_disposition") and record.get("agent_disposition")==proof["agent_disposition"]:
                decision=record.pop("agent_disposition")
                record.setdefault("agent_dispositions",[]).append(dict(decision,dispatched_run=run_id))
                if decision["mode"]=="rebuild":
                    rebuild_target=proof["reviewed_base"]
            if rebuild_target:
                record.setdefault("scoped_rebuild_targets",{})[run_id]=rebuild_target
            if proof.get("mode") in ("limit","interruption") and proof.get("reviewed_base"):
                retained=record.setdefault("scoped_target_recoveries",[])
                if run_id not in retained:
                    retained.append(run_id)
            record.pop("pending_scoped_proof")
        super().acknowledge(record, run_id)

    def followup(self, task, record, snapshot, key, prompt, repair=True, problem=None):
        # Only a validated checkpoint's locked-criterion/scope failures get an
        # automatic correction. Infrastructure, interruption and integration
        # conflicts are disposition events, not an excuse for another build.
        if not key.startswith(("review:", "rollover:")) or not getattr(self.remote, "_locked_reliability_proof", None):
            self.halt(task, record, "Non-contract blocker; no automatic correction: " + key.split(":")[0])
            return
        return super().followup(task, record, snapshot, key, prompt, repair, problem)

    def publish(self):
        self.write_status()  # No shared legacy status comments.
    def alert(self):
        pass
    def send_rollover_notices(self):
        pass
    def stage_reports(self):
        pass


def request_number(state, scope, number, remote):
    numbers = [n for n, _ in ASSIGNMENTS[scope]]
    if number not in numbers:
        raise ValueError("PR not assigned to this lane")
    locks = contracts(remote)
    specs = assignment_specs(locks, scope)
    path = state / "requests.json"
    released = json.loads(path.read_text()) if path.exists() else {}
    state_path = state / "controller.json"
    controller_state = json.loads(state_path.read_text()) if state_path.exists() else {"tasks": {}, "events": [], "tick": 0}
    spec = next(item for item in specs if item["existing_pr"] == number)
    unmerged_predecessor=False
    for predecessor in dependency_ancestors(spec, specs):
        p = remote.gh("pulls/" + str(predecessor["existing_pr"]))
        if not p.get("merged"):
            if (scope=="pasu" and number in PARALLEL_PASU and predecessor["existing_pr"] in PARALLEL_PASU
                    and exact_pr(p,predecessor,BASE[scope])
                    and released.get(str(predecessor["existing_pr"]))==predecessor["contract_digest"]):
                unmerged_predecessor=True
                continue
            raise ValueError("Predecessor has not merged into assigned branch")
        if unmerged_predecessor:
            raise ValueError("Later predecessor merged while an earlier predecessor remains open")
        if not exact_pr(p, predecessor, BASE[scope], open_only=False):
            raise ValueError("Predecessor identity invalid")
        rec = controller_state["tasks"].setdefault(predecessor["id"], {})
        completed = rec.get("completed")
        if not completed or completed.get("head") != p["head"]["sha"] or completed.get("merge_sha") != p.get("merge_commit_sha"):
            rec["completed"] = verify_predecessor(remote, predecessor, p, BASE[scope], state)
            rec["pr"] = p["number"]
            rec["expected_branch"] = predecessor["branch"]
            atomic(state_path, controller_state)
    pr = remote.gh("pulls/" + str(number))
    if not exact_pr(pr, spec, BASE[scope]):
        raise ValueError("Existing PR identity invalid")
    key = str(number)
    if key in released and released[key] != spec["contract_digest"]:
        raise ValueError("Previously requested contract changed")
    if key not in released:
        if pr["head"]["sha"] != HISTORY[number][0]:
            raise ValueError("Admission head changed; prior correction usage must be reconciled")
        atomic(path, dict(released, **{key: spec["contract_digest"]}))
    return {"requested": number, "scope": scope, "dispatch": "queued; controller preflight required"}


def agent_disposition_command(actor,number,mode,head):
    """Only fixed-owner agent entry points call this internal routine."""
    if number not in dict(ASSIGNMENTS["t3"]+ASSIGNMENTS["pasu"]) or actor!=assignment_owner(number):
        raise ValueError("Direction outside assigned owner scope")
    scope=state_scope(number)
    state=ROOT/(".build-state-scoped-"+scope)
    with (state/"controller.lock").open("w") as own, (ROOT/"worker-rollover.lock").open("w") as shared:
        fcntl.flock(own,fcntl.LOCK_EX)
        fcntl.flock(shared,fcntl.LOCK_EX)
        if (state/"STOP").exists():
            raise ValueError("Scoped lane on hold")
        plan=json.loads(PLAN.read_text())
        plan.update(base_branch=BASE[scope],max_implementation_agents=3 if scope=="pasu" else 1,
            max_corrections_per_assignment=3,max_repairs=3,tasks=[],held_tasks=[])
        remote=select_remote(plan,state)
        remote.__class__=ScopedRemote
        configure_scoped_routing(remote,scope)
        return request_disposition(state,scope,number,mode,head,remote,actor=actor)


def t3_runtime_request():
    state=ROOT/".build-state-scoped-pasu"
    with (state/"controller.lock").open("w") as own, (ROOT/"worker-rollover.lock").open("w") as shared:
        fcntl.flock(own,fcntl.LOCK_EX)
        fcntl.flock(shared,fcntl.LOCK_EX)
        if (state/"STOP").exists():
            raise ValueError("Scoped lane on hold")
        plan=json.loads(PLAN.read_text())
        plan.update(base_branch=BASE["pasu"],max_implementation_agents=3,tasks=[],held_tasks=[])
        remote=select_remote(plan,state)
        remote.__class__=ScopedRemote
        configure_scoped_routing(remote,"pasu")
        result=request_number(state,"pasu",364,remote)
        remote.specs={"pr-364":spec_for(contracts(remote),364,dict(ASSIGNMENTS["pasu"])[364],363)}
        remote.released=json.loads((state/"requests.json").read_text())
        result["owner"]="t3"
        result["transferred"]=transfer_runtime(remote,state)
        if not result["transferred"]:
            result["dispatch"]="await verified terminal handoff; no dispatch"
        return result


def pasu_disposition(number,mode,head):
    return agent_disposition_command("pasu",number,mode,head)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("scope", choices=ASSIGNMENTS)
    parser.add_argument("command", choices=("request", "tick", "status","disposition"))
    parser.add_argument("number", type=int, nargs="?")
    parser.add_argument("mode", choices=("repair","rebuild"), nargs="?")
    parser.add_argument("head", nargs="?")
    args = parser.parse_args()
    if args.command=="disposition":
        # The local Pasu command cannot select T3's queue. The authenticated T3
        # bridge independently fixes its scope without using the public CLI.
        if args.scope!="pasu":
            parser.error("Local disposition command is restricted to the Pasu queue")
        print(json.dumps(pasu_disposition(args.number,args.mode,args.head or "")))
        return
    state = ROOT / (".build-state-scoped-" + args.scope)
    state.mkdir(mode=0o700, exist_ok=True)
    path = state / "requests.json"
    if args.command == "status":
        print(json.dumps({"STOP": (state / "STOP").exists(),
            "requested": json.loads(path.read_text()) if path.exists() else {},
            "status": json.loads((state / "status.json").read_text()) if (state / "status.json").exists() else {}}, indent=2))
        return
    with (state / "controller.lock").open("w") as own, (ROOT / "worker-rollover.lock").open("w") as shared:
        fcntl.flock(own, fcntl.LOCK_EX)
        fcntl.flock(shared, fcntl.LOCK_EX)
        if (state / "STOP").exists():
            raise SystemExit("Scoped lane on hold")
        plan = json.loads(PLAN.read_text())
        plan.update(base_branch=BASE[args.scope], max_implementation_agents=3 if args.scope=="pasu" else 1,
            max_corrections_per_assignment=3, max_repairs=3, tasks=[], held_tasks=[])
        remote = select_remote(plan, state)
        remote.__class__ = ScopedRemote
        configure_scoped_routing(remote, args.scope)
        if args.command == "request":
            if args.number==T3_PASU_PR:
                raise ValueError("Runtime is assigned to authenticated T3 only")
            print(json.dumps(request_number(state, args.scope, args.number, remote)))
            return
        released = json.loads(path.read_text()) if path.exists() else {}
        locks = contracts(remote)
        if args.scope=="pasu":
            # The owner already authorized these exact PRs. Queue a next
            # independent development PR once its predecessor has been admitted;
            # the controller still limits active work to two model slots.
            records=json.loads((state/"controller.json").read_text())["tasks"] if (state/"controller.json").exists() else {}
            for number in (364,365):
                prev=number-1
                if (str(number) not in released and released.get(str(prev))==digest(locks["pr:"+str(prev)])
                        and (records.get("pr-"+str(prev),{}).get("submitted") or records.get("pr-"+str(prev),{}).get("completed"))):
                    try:
                        request_number(state,args.scope,number,remote)
                    except ValueError as error:
                        # Refuse this unverified request without starving the
                        # preceding admitted PR's observation/correction.
                        print("Hold parallel request #"+str(number)+": "+str(error),file=sys.stderr,flush=True)
                    released=json.loads(path.read_text())
        for spec in assignment_specs(locks, args.scope):
            plan["tasks"].append(spec)
            if released.get(str(spec["existing_pr"])) != spec["contract_digest"]:
                plan["held_tasks"].append(spec["id"])
        remote.specs = {s["id"]: s for s in plan["tasks"]}
        remote.released = released
        controller = ScopedController(remote, plan, state)
        if args.scope=="pasu" and "364" in released:
            try:
                transfer_runtime(remote,state)
            except (ValueError,KeyError,RuntimeError,LaneRejected,b.WorkersLimited) as error:
                # A failed handoff must not prevent observation of the scoped Pasu queue.
                print("Hold runtime handoff: "+str(error)[:240],file=sys.stderr,flush=True)
        controller.enforce_acceptance_locks = True
        # Reuse the original audited main-only decision, if present; never
        # substitute an implicit adoption or apply it to Pasu's protection.
        if args.scope == "t3" and not controller.state.get("legacy_adoption_checked"):
            legacy = json.loads((ROOT / ".build-state/controller.json").read_text())
            adoption = legacy.get("adopted_protection")
            if adoption and adoption.get("operator") and adoption.get("time") and adoption.get("enforce_admins") is False:
                controller.state["adopted_protection"] = dict(adoption)
            controller.state["legacy_adoption_checked"] = True
            controller.save()
        controller.tick()


if __name__ == "__main__":
    main()
