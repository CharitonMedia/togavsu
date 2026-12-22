"""Isolated intake for the seven already-approved existing PRs. No general dispatch API."""
import argparse
import base64
import fcntl
import hashlib
import json
from pathlib import Path
import re
import sqlite3
import sys
import uuid

from build_controller import (ActionsRemote, Controller, LaneRejected, DispatchRefused,
                              atomic, now, select_remote, protection_enforces_checkpoints, REQUIRED, check_satisfied, validate_review)

REPO = "CharitonMedia/togavsu"
ASSIGNMENTS = {
    "t3": [(318, "claude/release-add-pdf-module"), (313, "claude/staff-full-access")],
    "pasu": [(362, "pasu/05-inference"), (363, "pasu/06-chat"),
             (364, "pasu/07-bot-runtime"), (365, "pasu/08-assistant-ui"),
             (366, "pasu/09-acceptance")],
}
BASE = {"t3": "main", "pasu": "build/pasu"}
# Reviewed admission snapshots: #313 explicitly reached review round seven;
# #362 has extensive corrective history without durable pass accounting, so
# conservatively exhaust its automated allowance rather than invent a reset.
# The remaining exact heads are planning/brief-only, not prior correction passes.
HISTORY = {
    318: ("2101edae1567fb784eb31e32337357581fd42c69", 0),
    313: ("704058c80c6675f2f38180f23ad9360dc4f19058", 7),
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
    if not required <= checks.keys() or any(not check_satisfied(checks[n]) for n in required):
        raise ValueError("Predecessor required checks not verified")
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


def spec_for(locks, number, branch, previous=None):
    lock = locks["pr:" + str(number)]
    if (lock.get("repo") != REPO or lock.get("approved_by") != "Patrick Nolan"
            or not lock.get("approval_ref") or not lock.get("scope") or not lock.get("criteria")):
        raise ValueError("Missing owner contract")
    return {"id": "pr-" + str(number), "existing_pr": number, "branch": branch,
            "depends_on": [] if previous is None else ["pr-" + str(previous)],
            "contract_digest": digest(lock), "scope": lock["scope"], "criteria": lock["criteria"]}


def exact_pr(pr, spec, base, open_only=True):
    return (pr.get("number") == spec["existing_pr"] and
            pr.get("head", {}).get("ref") == spec["branch"] and
            pr.get("base", {}).get("ref") == base and
            (pr.get("head", {}).get("repo") or {}).get("full_name") == REPO and
            (pr.get("base", {}).get("repo") or {}).get("full_name") == REPO and
            bool(re.fullmatch(r"[0-9a-f]{40}", pr.get("head", {}).get("sha", ""))) and
            (not open_only or (pr.get("state") == "open" and not pr.get("merged"))))


class ScopedRemote(ActionsRemote):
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
        if agent.get("prior_corrections", 3) >= 3 or agent.get("prior_corrections", 3) + len(agent["runs"]) >= 4:
            raise DispatchRefused("Initial run plus three corrections exhausted", halt=True)
        if agent["runs"] and not any(agent["runs"][-1].get(k) for k in ("published", "rejected", "refused", "lost", "stopped")):
            raise DispatchRefused("Earlier scoped run is unresolved", halt=True)
        expected = agent.get("expected_head")
        if pr["head"]["sha"] != expected or (checked_head is not None and checked_head != expected):
            raise DispatchRefused("Scoped revision changed outside controller", halt=True)
        return super().dispatch_on(registry, agent_id, prompt, expected)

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
        # local worktree. Dot owns the control-only sync and any read-only protection.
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
        if not self.approved_assignment(spec, record):
            return self.halt(spec["id"], record, "Trusted contract changed")
        if snapshot["status"] == "FINISHED" and not record.get("halted") and not record.get("completed"):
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
                # A worker cannot directly mark ready. Require an explicit exact-head
                # evidence handoff before the independent checkpoint is asked to accept it.
                body = pr.get("body") or ""
                if ("READY FOR INDEPENDENT REVIEW" not in body or pr["head"]["sha"] not in body
                        or not all(i in body for i in spec["criteria"])):
                    record["waiting"] = "Draft evidence incomplete; integration lead disposition, no extra coding cycle"
                    self.save()
                    return False
                self.remote.graphql("mutation($id:ID!){markPullRequestReadyForReview(input:{pullRequestId:$id}){pullRequest{id}}}",
                                    {"id": pr["node_id"]})
                record["waiting"] = "Await fresh independent checkpoint"
                self.save()
                return False
        return super().process(spec, record, snapshot, main)

    def followup(self, task, record, snapshot, key, prompt, repair=True, problem=None):
        # Only a validated checkpoint's locked-criterion/scope failures get an
        # automatic correction. Infrastructure, interruption and integration
        # conflicts are disposition events, not an excuse for another build.
        if not key.startswith(("review:", "rollover:")):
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
    specs = [spec_for(locks, n, b, numbers[i-1] if i else None)
             for i, (n, b) in enumerate(ASSIGNMENTS[scope])]
    state_path = state / "controller.json"
    controller_state = json.loads(state_path.read_text()) if state_path.exists() else {"tasks": {}, "events": [], "tick": 0}
    for spec in specs[:numbers.index(number)]:
        p = remote.gh("pulls/" + str(spec["existing_pr"]))
        if not p.get("merged") or not exact_pr(p, spec, BASE[scope], open_only=False):
            raise ValueError("Predecessor has not merged into assigned branch")
        rec = controller_state["tasks"].setdefault(spec["id"], {})
        completed = rec.get("completed")
        if not completed or completed.get("head") != p["head"]["sha"] or completed.get("merge_sha") != p.get("merge_commit_sha"):
            rec["completed"] = verify_predecessor(remote, spec, p, BASE[scope], state)
            rec["pr"] = p["number"]
            rec["expected_branch"] = spec["branch"]
            atomic(state_path, controller_state)
    spec = specs[numbers.index(number)]
    pr = remote.gh("pulls/" + str(number))
    if not exact_pr(pr, spec, BASE[scope]):
        raise ValueError("Existing PR identity invalid")
    path = state / "requests.json"
    released = json.loads(path.read_text()) if path.exists() else {}
    key = str(number)
    if key in released and released[key] != spec["contract_digest"]:
        raise ValueError("Previously requested contract changed")
    if key not in released:
        if pr["head"]["sha"] != HISTORY[number][0]:
            raise ValueError("Admission head changed; prior correction usage must be reconciled")
        atomic(path, dict(released, **{key: spec["contract_digest"]}))
    return {"requested": number, "scope": scope, "dispatch": "queued; controller preflight required"}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("scope", choices=ASSIGNMENTS)
    parser.add_argument("command", choices=("request", "tick", "status"))
    parser.add_argument("number", type=int, nargs="?")
    args = parser.parse_args()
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
        plan.update(base_branch=BASE[args.scope], max_implementation_agents=1,
            max_corrections_per_assignment=3, max_repairs=3, tasks=[], held_tasks=[])
        remote = select_remote(plan, state)
        remote.__class__ = ScopedRemote
        if args.command == "request":
            print(json.dumps(request_number(state, args.scope, args.number, remote)))
            return
        released = json.loads(path.read_text()) if path.exists() else {}
        locks = contracts(remote)
        previous = None
        for number, branch in ASSIGNMENTS[args.scope]:
            spec = spec_for(locks, number, branch, previous)
            plan["tasks"].append(spec)
            if released.get(str(number)) != spec["contract_digest"]:
                plan["held_tasks"].append(spec["id"])
            previous = number
        remote.specs = {s["id"]: s for s in plan["tasks"]}
        remote.released = released
        controller = ScopedController(remote, plan, state)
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
