import base64
import copy
import datetime as dt
import io
import json
import os
import re
import runpy
import shutil
import stat
import subprocess
import sys
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
import urllib.error
import urllib.parse
import zipfile
import zlib

import build_controller
from build_controller import AgentNotFound, Controller, ObservationError, Remote, ReviewPending, ReviewSuperseded, APP_ID, LEGACY_REPAIR_HALT, atomic, extract_review, latest_checks, problem_fingerprints, review_problem, validate_review

BASE, HEAD, NEW = "a" * 40, "b" * 40, "c" * 40
SPEC = {"id": "one", "depends_on": [], "prompt": "bounded task"}


def check(name, conclusion="success", ident=1):
    return {"name": name, "status": "completed", "conclusion": conclusion, "id": ident,
            "head_sha": HEAD, "app": {"id": APP_ID},
            "details_url": "https://github.com/CharitonMedia/togavsu/actions/runs/123/job/456"}


class FakeRemote:
    def __init__(self):
        self.main = BASE
        self.pr = {"number": 7, "state": "open", "merged": False, "draft": False, "body": "Original evidence",
                   "mergeable": True, "labels": [{"name": "togavsu-task:one"}], "head": {"sha": HEAD, "ref": "cursor/one", "repo": {"full_name": "CharitonMedia/togavsu"}},
                   "base": {"ref": "main"}, "html_url": "https://github.com/CharitonMedia/togavsu/pull/7"}
        self.report = {"task_id": "one", "reviewed_head": HEAD, "reviewed_base": BASE, "verdict": "pass", "findings": [], "summary": "Reviewed"}
        self.context = {"task_id": "one", "head": HEAD, "base": BASE, "pr": 7, "body": "Original evidence"}
        self.behind = 0
        self.calls = []
        self.run_id = "run-old"
        self.run_status = "FINISHED"
        self.runs = {}
        self.fail_post = False
        self.fail_merge = False
        self.infra = {}
        self.check_rows = {name: check(name) for name in ["Setup checks", "Codex checkpoint"]}
        self.protection = {"required_status_checks": {"strict": True, "contexts": ["Setup checks", "Codex checkpoint"]},
                           "enforce_admins": {"enabled": True}, "required_pull_request_reviews": {}}
        self.reviews = []
        self.open_threads = 0

    def gh(self, path, method="GET", payload=None, binary=False):
        self.calls.append((method, path, payload))
        if path == "git/ref/heads/main":
            return {"object": {"sha": self.main}}
        if path == "pulls/7":
            return copy.deepcopy(self.pr)
        if path == "branches/main/protection":
            return copy.deepcopy(self.protection)
        if path == "branches/main/protection/required_status_checks" and method == "PATCH":
            self.protection["required_status_checks"] = {"strict": payload["strict"], "checks": payload["checks"],
                "contexts": [c["context"] for c in payload["checks"]]}
            return copy.deepcopy(self.protection["required_status_checks"])
        if path.startswith("compare/"):
            return {"behind_by": self.behind}
        if path == "pulls/7/merge":
            if self.fail_merge:
                raise RuntimeError(self.fail_merge if isinstance(self.fail_merge, str) else "GitHub protection rejected merge")
            self.pr.update(merged=True,merge_commit_sha=NEW,state="closed")
            self.main=NEW
            return {"merged": True, "sha": NEW}
        if path == "issues/1/comments":
            return {"id": 99}
        if path.startswith("pulls/7/reviews"):
            page = int(path.rsplit("page=", 1)[1])
            return copy.deepcopy(self.reviews[(page - 1) * 100:page * 100])
        return {}

    def unresolved_threads(self, number):
        self.calls.append(("GRAPHQL", "reviewThreads", number))
        return self.open_threads

    def agent(self, record):
        return {"status": self.run_status, "run_id": self.run_id, "git": {}}

    def run(self, record, run_id):
        # Serves the latest run and any run added to self.runs by ID; others are absent.
        self.calls.append(("GET", "/agents/" + record["agent_id"] + "/runs/" + run_id, None))
        if run_id == self.run_id:
            return {"status": self.run_status, "run_id": run_id, "git": {}, "updated_at": None, "created_at": None}
        if run_id in self.runs:
            return dict(self.runs[run_id], run_id=run_id)
        raise urllib.error.HTTPError("https://api.cursor.com/v1/agents/" + record["agent_id"] + "/runs/" + run_id,
            404, "missing run", {}, None)

    def cursor(self, method, path, body=None):
        self.calls.append((method, path, body))
        if self.fail_post:
            raise self.fail_post if isinstance(self.fail_post, Exception) else TimeoutError("ambiguous delivery")
        count = len([c for c in self.calls if c[0] == "POST" and c[1].endswith("/runs")])
        return {"run": {"id": "run-new" + ("-" + str(count) if count > 1 else "")}, "agent": {"id": "bc-one"}}

    def checks(self, head):
        return copy.deepcopy(self.check_rows)

    def changed_files(self, number):
        return []

    def review(self, check):
        return copy.deepcopy(self.report), copy.deepcopy(self.context)

    def test_failures(self, checks):
        return [{"name": c["name"]} for c in checks.values() if c["conclusion"] != "success"]

    def infrastructure_failures(self, failures):
        return {f["name"]: self.infra[f["name"]] for f in failures if f["name"] in self.infra}


class ControllerTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.remote = FakeRemote()
        self.controller = Controller(self.remote, {"tasks": [SPEC], "max_repairs": 3, "max_implementation_agents": 4}, self.temp.name)
        self.record = {"agent_id": "bc-one", "expected_branch": "cursor/one", "submitted": True, "pr": 7, "repair_count": 2}
        self.controller.tasks["one"] = self.record

    def process(self):
        return self.controller.process(SPEC, self.record, self.remote.agent(self.record), BASE)

    def posts(self):
        return [c for c in self.remote.calls if c[0] == "POST" and c[1].endswith("/runs")]

    def failed_review(self):
        self.remote.report.update(verdict="fail", findings=[{"detail": "concrete defect"}])
        self.remote.check_rows["Codex checkpoint"]["conclusion"] = "failure"

    def test_missing_acceptance_lock_prevents_paid_dispatch(self):
        self.controller.enforce_acceptance_locks = True
        registry = {"version": 1, "contracts": {}, "task_digests": {}}
        with patch.object(self.remote, "gh", return_value={
                "content": base64.b64encode(json.dumps(registry).encode()).decode()}):
            self.controller.launch({"id": "unapproved"}, BASE)
        self.assertEqual(self.posts(), [])
        self.assertTrue(self.controller.tasks["unapproved"]["launch_unsent"])
        self.assertIn("HOLD", self.controller.tasks["unapproved"]["waiting"])

    def test_unlocked_review_never_dispatches_or_merges(self):
        self.controller.enforce_acceptance_locks = True
        with patch.object(self.controller, "approved_assignment", return_value=True):
            self.process()
        self.assertIn("approved acceptance lock", self.record["review_hold"]["reason"])
        self.assertFalse(self.record.get("completed"))
        self.assertEqual(self.posts(), [])

    def test_new_regression_requires_operator_before_correction(self):
        self.controller.enforce_acceptance_locks = True
        self.failed_review()
        self.remote.report["contract_digest"] = "e" * 64
        self.remote.report["findings"] = [{"kind": "regression", "detail": "New regression"}]
        self.remote.context["contract_digest"] = "e" * 64
        with patch.object(self.controller, "approved_assignment", return_value=True):
            self.process()
        self.assertIn("owner disposition", self.record["review_hold"]["reason"])
        self.assertEqual(self.posts(), [])

    def test_advisory_notes_do_not_start_corrections_or_hold_merge(self):
        self.remote.report.update(review_complete=True, advisories=["Add a duplicate handoff note."])
        self.process()
        self.assertTrue(self.record["completed"])
        self.assertEqual(self.posts(), [])

    def test_advisory_notes_do_not_override_failed_product_tests(self):
        self.remote.report.update(review_complete=True, advisories=["Add a duplicate handoff note."])
        self.remote.check_rows["API contract tests"] = check("API contract tests", "failure")
        self.process()
        self.assertFalse(self.record.get("completed"))

    def test_full_product_routing_keeps_a_green_pr_mergeable(self):
        self.remote.changed_files = lambda number: [{"filename": "internal/core/app.go"}]
        for name in ("Product test routing / classify", "Core tests", "Supervisor tests", "Backup integration"):
            self.remote.check_rows[name] = check(name)
        self.process()
        self.assertTrue(self.record["completed"])
        self.assertEqual(self.posts(), [])

    def test_unvalidated_review_alerts_without_retry_and_clears_after_valid_review(self):
        for conclusion in ("success", "failure"):
            with self.subTest(conclusion=conclusion):
                self.setUp()
                self.remote.check_rows["Codex checkpoint"]["conclusion"] = conclusion
                for error in (ValueError("Review artifact unavailable"), RuntimeError("HTTP 410"),
                              zipfile.BadZipFile("Invalid review archive")):
                    with patch.object(self.remote, "review", side_effect=error):
                        self.process()
                self.assertFalse(any(c[1].endswith("/rerun") for c in self.remote.calls))
                self.assertEqual(self.posts(), [])
                self.assertNotIn("halted", self.record)
                alert = self.controller.alert_conditions()["review_hold:one:" + HEAD]
                self.assertIn("without rerunning", alert[3])
                self.remote.check_rows["Codex checkpoint"]["conclusion"] = "success"
                self.process()
                self.assertNotIn("review_hold", self.record)
                self.assertTrue(self.record["completed"])

    def test_unvalidated_review_keeps_an_existing_merge_hold_resumable(self):
        self.remote.pr["mergeable_state"] = "blocked"
        existing_hold = {"kind": "merge_blocked", "head": HEAD, "reason": "GitHub refused the merge"}
        self.record.update(last_submission={"head": HEAD}, stalled=existing_hold,
                           merge_blocked={"head": HEAD, "held": True, "held_on": ["blocked", None]})
        self.controller.plan["alert_email"] = "lead@example.invalid"
        self.controller.mailer = FakeMailer()
        self.controller.alert()
        self.assertIn("GitHub refused the merge", self.controller.mailer.sent[0][2])
        self.failed_review()
        with patch.object(self.remote, "review", side_effect=build_controller.ReviewUnvalidated):
            self.process()
            self.controller.alert()
            self.controller.alert()
        self.assertEqual(len(self.controller.mailer.sent), 2)
        self.assertIn("Codex review needs inspection", self.controller.mailer.sent[1][2])
        self.assertNotIn("GitHub refused the merge", self.controller.mailer.sent[1][2])
        alerts = self.controller.alert_conditions()
        self.assertIn("review_hold:one:" + HEAD, alerts)
        self.assertIn("stalled:one:merge_blocked:" + HEAD, alerts)
        published = self.controller.write_status()["tasks"]["one"]
        self.assertEqual(published["review_hold"]["head"], HEAD)
        self.controller.publish()
        body = [call[2]["body"] for call in self.remote.calls if call[1] == "issues/1/comments"][-1]
        self.assertIn("GitHub refused the merge", body)
        self.assertIn("Could not verify the Codex review", body)
        self.remote.report.update(verdict="pass", findings=[])
        self.remote.check_rows["Codex checkpoint"]["conclusion"] = "success"
        self.process()
        self.assertEqual(self.record["stalled"], existing_hold)
        self.assertNotIn("review_hold", self.record)
        self.assertIn("Merge held", self.record["waiting"])
        self.controller.resume("one", "Integration lead")
        self.assertNotIn("merge_blocked", self.record)

    def assert_ci_ownership(self, prompt):
        self.assertEqual(prompt.count("The controller and integration lead own GitHub CI monitoring, review feedback, and future dispatch."), 1)
        self.assertIn("Do not create background CI subscriptions (including github:ci:branch) or CI-wait continuation events", prompt)
        self.assertIn("do not start asynchronous background waits", prompt)
        self.assertIn("Read-only synchronous status checks are allowed", prompt)
        self.assertIn("exact pushed commit SHA, local test commands and results, and links to pending CI checks", prompt)
        self.assertIn("Report pending CI honestly, then finish this run", prompt)
        self.assertIn("the controller will monitor CI and dispatch any further correction", prompt)
        self.assertIn("Do not start another run or subscription to continue waiting", prompt)

    def test_launch_prompt_assigns_ci_monitoring_to_controller(self):
        self.controller.tasks.clear()
        self.controller.tick()
        launches = [c for c in self.remote.calls if c[0] == "POST" and c[1] == "/agents"]
        self.assertEqual(len(launches), 1)
        self.assert_ci_ownership(launches[0][2]["prompt"]["text"])
        self.assertIn("Do not merge, push main, force-push", launches[0][2]["prompt"]["text"])

    def test_launch_prompt_names_modules_prd_only_for_module_tasks(self):
        for spec, expected in ((SPEC, False), (dict(SPEC, module_prd_sections=["4"]), True)):
            with self.subTest(module_task=expected):
                self.setUp()
                self.controller.plan["tasks"] = [spec]
                self.controller.tasks.clear()
                self.controller.tick()
                launches = [c for c in self.remote.calls if c[0] == "POST" and c[1] == "/agents"]
                self.assertEqual(len(launches), 1)
                text = launches[0][2]["prompt"]["text"]
                self.assertEqual("also read the full togavsu-initial-modules-prd.md" in text, expected)
                self.assert_ci_ownership(text)

    def test_initial_and_repeated_correction_prompts_keep_ci_ownership(self):
        self.failed_review()
        with self.advance(0):
            self.process()
        self.finish_correction()
        with self.advance(5):
            self.process()
        self.assertEqual(len(self.posts()), 2)
        for post in self.posts():
            self.assert_ci_ownership(post[2]["prompt"]["text"])
        self.assertIn("Diagnose why the prior approach", self.posts()[1][2]["prompt"]["text"])

    def test_correction_uses_current_assignment_for_existing_lane(self):
        assignment = dict(SPEC, prompt="Current release tooling scope", owned_paths=["scripts/release/"],
                          module_prd_sections=["4"])
        self.controller.plan["tasks"] = [assignment]
        self.failed_review()
        self.process()
        prompt = self.posts()[0][2]["prompt"]["text"]
        self.assertIn("supersedes any launch-time scope", prompt)
        self.assertIn("also read the full togavsu-initial-modules-prd.md", prompt)
        approved, correction = prompt.split("## Current assignment\n\n", 1)[1].split("\n\n## Correction\n\n", 1)
        self.assertEqual(json.loads(approved), assignment)
        self.assertNotIn(SPEC["prompt"], prompt)
        self.assertIn("concrete defect", correction)
        self.assert_ci_ownership(prompt)

    def test_conflict_followup_prompt_keeps_ci_ownership(self):
        self.remote.behind = 1
        self.remote.pr["mergeable"] = False
        self.process()
        self.assertEqual(len(self.posts()), 1)
        self.assert_ci_ownership(self.posts()[0][2]["prompt"]["text"])
        self.assertIn("resolve integration conflicts", self.posts()[0][2]["prompt"]["text"])
        self.assertEqual(self.record["sync_count"], 1)
        self.assertEqual(self.record["repair_count"], 2)

    def test_failed_review_dispatches_exactly_once(self):
        self.failed_review()
        self.process()
        self.process()
        self.assertEqual(len(self.posts()), 1)
        self.assertEqual(self.record["repair_count"], 3)

    def test_active_agent_never_gets_duplicate_prompt(self):
        self.failed_review()
        self.remote.run_status = "RUNNING"
        self.process()
        self.assertFalse(self.posts())

    def test_lifetime_repair_total_does_not_stop_new_work(self):
        self.failed_review()
        self.record["repair_count"] = 38
        self.process()
        self.assertNotIn("halted", self.record)
        self.assertEqual(len(self.posts()), 1)
        self.assertEqual(self.record["repair_count"], 39)
        self.assertEqual(self.record["repair_window"]["attempts"], 1)

    def test_ambiguous_delivery_is_durable_and_not_replayed(self):
        self.failed_review()
        self.remote.fail_post = True
        with self.assertRaises(TimeoutError):
            self.process()
        self.assertTrue(self.record["intent"])
        self.process()
        self.assertEqual(len(self.posts()), 1)
        saved = json.loads((Path(self.temp.name) / "controller.json").read_text())
        self.assertTrue(saved["tasks"]["one"]["intent"])

    def test_refused_dispatch_clears_intent_and_retries_then_halts(self):
        self.failed_review()
        self.remote.fail_post = build_controller.DispatchRefused("gh: Forbidden (HTTP 403)")
        self.process()
        self.assertNotIn("intent", self.record)  # Nothing was sent, so nothing to reconcile.
        self.assertNotIn("halted", self.record)
        self.assertIn("retrying", self.record["waiting"])
        self.process()
        self.process()
        self.assertIn("Dispatch refused, nothing was sent", self.record["halted"])
        self.remote.fail_post = False
        self.record.pop("halted")
        self.process()
        self.assertNotIn("dispatch_refusals", self.record)
        self.assertEqual(len(self.posts()), 4)

    def test_refused_dispatch_that_a_retry_cannot_fix_halts_at_once(self):
        self.failed_review()
        self.remote.fail_post = build_controller.DispatchRefused("Cursor never answered tag or finished its run run-1", halt=True)
        self.process()
        self.assertNotIn("intent", self.record)
        self.assertIn("Cursor never answered tag or finished its run run-1", self.record["halted"])

    def test_ambiguous_delivery_requires_verified_acknowledgement_without_replay(self):
        self.failed_review()
        self.remote.fail_post = True
        with self.assertRaises(TimeoutError):
            self.process()
        self.remote.run_id, self.remote.run_status = "run-arrived", "RUNNING"
        self.process()
        self.assertIn("intent", self.record)
        self.assertEqual(self.record["repair_count"], 2)
        # Simulate the integration lead supplying independently verified delivery,
        # not the controller inferring it from a changed latestRunId.
        self.controller.acknowledge(self.record, "run-arrived")
        self.process()
        self.assertEqual(self.record["repair_count"], 3)
        self.assertNotIn("intent", self.record)
        self.assertEqual(len(self.posts()), 1)

    def test_pass_merges_only_named_head(self):
        self.assertTrue(self.process())
        merge = [c for c in self.remote.calls if c[1] == "pulls/7/merge"]
        self.assertEqual(merge[0][2]["sha"], HEAD)
        self.assertEqual(self.record["completed"]["merge_sha"], NEW)

    def test_base_branch_plan_reads_merges_and_verifies_only_its_branch(self):
        remote = self.remote
        original = remote.gh

        def on_batch2(path, method="GET", payload=None, binary=False):
            if "heads/main" in path or "branches/main/" in path:
                raise AssertionError("main touched by a batch2 plan: " + path)
            return original(path.replace("heads/batch2", "heads/main").replace("branches/batch2/", "branches/main/"),
                            method, payload, binary)
        remote.gh = on_batch2
        remote.pr["base"]["ref"] = "batch2"
        remote.context["base_ref"] = "batch2"
        self.controller = Controller(remote, {"tasks": [SPEC], "max_repairs": 3, "max_implementation_agents": 4,
                                              "base_branch": "batch2"}, self.temp.name)
        self.controller.tasks["one"] = self.record
        self.assertTrue(self.process())
        self.assertEqual(self.record["completed"]["merge_sha"], NEW)
        self.assertTrue(any(c[1] == "branches/main/protection" for c in remote.calls))

    def test_pr_on_main_is_refused_by_a_base_branch_plan(self):
        self.controller = Controller(self.remote, {"tasks": [SPEC], "max_repairs": 3, "max_implementation_agents": 4,
                                                   "base_branch": "batch2"}, self.temp.name)
        self.controller.tasks["one"] = self.record
        self.assertFalse(self.process())
        self.assertEqual(self.record["halted"], "Unexpected PR repository or target branch")
        self.assertFalse(any(c[1].endswith("/merge") for c in self.remote.calls))

    def test_invalid_base_branch_is_refused(self):
        for bad in ["", "-x", "a/b", "x" * 60, 7]:
            with self.assertRaises(ValueError):
                Controller(self.remote, {"tasks": [SPEC], "base_branch": bad}, self.temp.name)

    def test_admin_enforcement_off_halts_until_an_operator_adopts_it(self):
        self.remote.protection["enforce_admins"] = {"enabled": False}
        self.assertFalse(self.process())
        self.assertEqual(self.record["halted"], build_controller.PROTECTION_HALT)
        self.assertFalse(any(c[1].endswith("/merge") for c in self.remote.calls))
        self.controller.adopt_protection("Integration lead")
        self.assertNotIn("halted", self.record)
        entry = self.controller.state["adopted_protection"]
        self.assertEqual(entry["operator"], "Integration lead")
        self.assertIs(entry["enforce_admins"], False)
        self.assertEqual(entry["cleared_halts"], ["one"])
        self.assertEqual(self.controller.state["protection_adoptions"], [entry])
        backup = json.loads((Path(self.temp.name) / entry["backup"]).read_text())
        self.assertEqual(backup["tasks"]["one"]["halted"], build_controller.PROTECTION_HALT)
        self.assertEqual(self.record["recovered_halts"][-1]["operator"], "Integration lead")
        self.assertTrue(self.process())
        self.assertEqual(self.record["completed"]["merge_sha"], NEW)

    def test_adopted_protection_still_requires_checks_and_reviews(self):
        self.remote.protection["enforce_admins"] = {"enabled": False}
        self.controller.adopt_protection("Integration lead")
        for change in ({"required_pull_request_reviews": None},
                       {"required_status_checks": {"strict": False, "contexts": ["Setup checks", "Codex checkpoint"]}},
                       {"required_status_checks": {"strict": True, "contexts": ["Setup checks"]}}):
            with self.subTest(change=change):
                saved = copy.deepcopy(self.remote.protection)
                self.remote.protection.update(change)
                self.record.pop("halted", None)
                self.assertFalse(self.process())
                self.assertEqual(self.record["halted"], build_controller.PROTECTION_HALT)
                self.remote.protection = saved
        self.assertFalse(any(c[1].endswith("/merge") for c in self.remote.calls))

    def test_adoption_ends_once_admin_enforcement_is_seen_on_again(self):
        self.remote.protection["enforce_admins"] = {"enabled": False}
        self.controller.adopt_protection("Integration lead")
        self.remote.protection["enforce_admins"] = {"enabled": True}
        self.record.update(head=None)
        self.assertTrue(self.controller.admins_accepted(self.remote.protection))
        self.assertNotIn("adopted_protection", self.controller.state)
        self.assertIn("superseded", self.controller.state["protection_adoptions"][0])
        self.remote.protection["enforce_admins"] = {"enabled": False}
        self.assertFalse(self.process())
        self.assertEqual(self.record["halted"], build_controller.PROTECTION_HALT)
        self.assertFalse(any(c[1].endswith("/merge") for c in self.remote.calls))

    def approval(self, login, state="APPROVED", commit=HEAD, association="COLLABORATOR"):
        return {"user": {"login": login}, "state": state, "commit_id": commit, "author_association": association}

    def test_admin_bypass_merges_only_when_every_protected_rule_is_met(self):
        self.remote.protection.update(enforce_admins={"enabled": False},
            required_conversation_resolution={"enabled": True},
            required_pull_request_reviews={"required_approving_review_count": 1})
        self.controller.adopt_protection("Integration lead")
        self.remote.open_threads = 2
        self.assertFalse(self.process())
        self.assertIn("1 required approvals", self.record["waiting"])
        self.assertIn("2 unresolved review threads", self.record["waiting"])
        self.remote.reviews = [self.approval("a"), self.approval("b", "CHANGES_REQUESTED")]
        self.remote.open_threads = 0
        self.assertFalse(self.process())
        self.assertIn("a review requesting changes", self.record["waiting"])
        self.assertFalse(any(c[1].endswith("/merge") for c in self.remote.calls))
        self.remote.reviews.append(self.approval("b"))
        self.assertTrue(self.process())
        self.assertEqual(self.record["completed"]["merge_sha"], NEW)

    def test_admin_bypass_counts_only_write_access_approvals_of_the_head(self):
        self.remote.protection.update(enforce_admins={"enabled": False},
            required_pull_request_reviews={"required_approving_review_count": 1})
        self.controller.adopt_protection("Integration lead")
        for review in (self.approval("a", commit=BASE), self.approval("a", association="CONTRIBUTOR"),
                       self.approval("a", association="NONE")):
            with self.subTest(review=review):
                self.remote.reviews = [review]
                self.assertFalse(self.process())
                self.assertIn("required approvals", self.record["waiting"])
        self.assertFalse(any(c[1].endswith("/merge") for c in self.remote.calls))

    def test_admin_bypass_refuses_review_rules_it_does_not_evaluate(self):
        for flag in ("require_code_owner_reviews", "require_last_push_approval"):
            with self.subTest(flag=flag):
                self.setUp()
                self.remote.protection.update(enforce_admins={"enabled": False},
                    required_pull_request_reviews={flag: True})
                self.controller.adopt_protection("Integration lead")
                self.assertFalse(self.process())
                self.assertIn(flag.replace("_", " "), self.record["waiting"])
                self.assertFalse(any(c[1].endswith("/merge") for c in self.remote.calls))

    def test_admin_bypass_reads_every_page_of_reviews(self):
        self.remote.protection["enforce_admins"] = {"enabled": False}
        self.controller.adopt_protection("Integration lead")
        self.remote.reviews = [self.approval("u" + str(i)) for i in range(100)] + [self.approval("late", "CHANGES_REQUESTED")]
        self.assertFalse(self.process())
        self.assertIn("a review requesting changes", self.record["waiting"])
        self.assertFalse(any(c[1].endswith("/merge") for c in self.remote.calls))

    def test_enforced_admins_leave_review_rules_to_github(self):
        self.remote.protection["required_conversation_resolution"] = {"enabled": True}
        self.remote.open_threads = 3
        self.assertTrue(self.process())
        self.assertFalse(any(c[0] == "GRAPHQL" for c in self.remote.calls))

    def test_adoption_refuses_protection_without_checkpoints_and_needs_an_operator(self):
        self.record["halted"] = build_controller.PROTECTION_HALT
        self.remote.protection["required_pull_request_reviews"] = None
        with self.assertRaises(ValueError):
            self.controller.adopt_protection("Integration lead")
        self.remote.protection["required_pull_request_reviews"] = {}
        for operator in ("", "  ", None):
            with self.assertRaises(ValueError):
                self.controller.adopt_protection(operator)
        self.assertEqual(self.record["halted"], build_controller.PROTECTION_HALT)
        self.assertNotIn("adopted_protection", self.controller.state)

    def test_adoption_clears_only_protection_halts(self):
        self.record["halted"] = "Delivery outcome uncertain; no automatic replay"
        self.controller.adopt_protection("Integration lead")
        self.assertEqual(self.record["halted"], "Delivery outcome uncertain; no automatic replay")
        self.assertEqual(self.controller.state["adopted_protection"]["cleared_halts"], [])

    def test_adopt_protection_cli_requires_an_operator(self):
        plan_path = Path(self.temp.name) / "plan.json"
        plan_path.write_text(json.dumps({"tasks": [SPEC], "alert_email": "lead@example.com"}))
        argv = ["build_controller.py", "--plan", str(plan_path), "--state", str(Path(self.temp.name) / "state"),
                "--adopt-protection"]
        with patch.object(sys, "argv", argv), self.assertRaises(SystemExit):
            build_controller.main()
        with patch.object(sys, "argv", argv + ["--operator", "Integration lead"]), \
                patch.object(build_controller.Controller, "adopt_protection") as adopt:
            build_controller.main()
        adopt.assert_called_once_with("Integration lead")

    def test_github_rejection_never_records_completion(self):
        self.remote.fail_merge = True
        with self.assertRaises(RuntimeError):
            self.process()
        self.assertNotIn("completed", self.record)

    def test_main_change_before_merge_prevents_merge(self):
        self.remote.main = NEW
        self.assertFalse(self.process())
        self.assertFalse(any(c[1].endswith("/merge") for c in self.remote.calls))

    def test_missing_or_running_checks_block_merge(self):
        del self.remote.check_rows["Setup checks"]
        self.assertFalse(self.process())
        self.assertFalse(any(c[1].endswith("/merge") for c in self.remote.calls))
        self.remote.check_rows["Setup checks"] = check("Setup checks")
        self.remote.check_rows["Setup checks"]["status"] = "in_progress"
        self.assertFalse(self.process())

    def test_failing_product_ci_dispatches_repair_even_if_review_passes(self):
        self.remote.check_rows["Core tests"] = check("Core tests", "failure")
        self.process()
        self.assertEqual(len(self.posts()), 1)
        self.assertNotIn("completed", self.record)

    def test_base_refresh_is_not_a_code_repair(self):
        self.remote.behind = 1
        self.process()
        self.process()
        self.assertEqual(len([c for c in self.remote.calls if c[0] == "PUT"]), 1)
        self.assertEqual(self.record["repair_count"], 2)

    def test_conflicts_return_to_worker(self):
        self.remote.behind = 1
        self.remote.pr["mergeable"] = False
        self.process()
        self.assertEqual(len(self.posts()), 1)
        self.assertEqual(self.record["repair_count"], 2)
        self.assertEqual(self.record["sync_count"], 1)

    def test_git_conflict_after_three_code_repairs_can_still_integrate(self):
        self.record["repair_count"] = 3
        self.remote.behind = 1
        self.remote.pr["mergeable"] = False
        self.process()
        self.assertEqual(len(self.posts()), 1)
        self.assertEqual(self.record["repair_count"], 3)

    def test_git_sync_budget_is_also_bounded(self):
        self.record["sync_count"] = 3
        self.remote.behind = 1
        self.remote.pr["mergeable"] = False
        self.process()
        self.assertFalse(self.posts())
        self.assertTrue(self.record["halted"])

    def test_stale_review_holds_across_check_id_changes_until_current(self):
        self.remote.context["base"] = NEW
        self.process()
        self.remote.check_rows["Codex checkpoint"]["id"] = 99
        self.process()
        retries = [c for c in self.remote.calls if c[1].endswith("/rerun")]
        self.assertEqual(retries, [])
        self.assertNotIn("halted", self.record)
        self.assertIn("review_hold:one:" + HEAD, self.controller.alert_conditions())
        self.remote.context["base"] = BASE
        self.process()
        self.assertTrue(self.record["completed"])

    def test_legacy_review_halt_resumes_when_a_valid_review_exists(self):
        reason = "Review unavailable after retry: Review artifact unavailable"
        self.record["halted"] = reason
        self.process()
        self.assertEqual(self.record["recovered_halts"][0]["reason"], reason)
        self.assertTrue(self.record["completed"])

    def test_pause_file_prevents_all_remote_operations(self):
        (Path(self.temp.name) / "STOP").touch()
        self.controller.tick()
        self.assertFalse(self.remote.calls)

    def test_unmerged_dependency_does_not_launch(self):
        self.controller.plan["tasks"] = [SPEC, {"id": "two", "depends_on": ["one"]}]
        self.remote.run_status = "RUNNING"
        self.controller.tick()
        self.assertNotIn("two", self.controller.tasks)

    def test_ready_dependency_launches_from_current_main(self):
        self.record["completed"] = {"merge_sha": BASE}
        self.controller.plan["tasks"] = [SPEC, {"id": "two", "depends_on": ["one"]}]
        self.controller.tick()
        launches = [c for c in self.remote.calls if c[1] == "/agents"]
        self.assertEqual(launches[0][2]["repos"][0]["startingRef"], BASE)

    def test_held_task_waits_while_its_sibling_launches(self):
        self.record["completed"] = {"merge_sha": BASE}
        self.controller.plan["tasks"] = [SPEC, {"id": "two", "depends_on": ["one"]}, {"id": "three", "depends_on": ["one"]}]
        self.controller.plan["held_tasks"] = ["three"]
        self.controller.tick()
        self.assertIn("two", self.controller.tasks)
        self.assertNotIn("three", self.controller.tasks)

    def test_recovered_merge_refreshes_main_before_dependent_launch(self):
        for response_recorded in (False, True):
            with self.subTest(response_recorded=response_recorded):
                self.setUp()
                self.controller.plan["tasks"] = [SPEC, {"id": "two", "depends_on": ["one"]}]
                self.record["merge_intent"] = {"head": HEAD, "base": BASE}
                if response_recorded:
                    self.record["merge_intent"]["result_sha"] = NEW
                self.remote.pr.update(merged=True, merge_commit_sha=NEW, state="closed")
                original = self.remote.gh
                def gh(path, method="GET", payload=None, **kwargs):
                    if path == "pulls/7":
                        self.remote.main = NEW  # Merge becomes visible after tick read BASE.
                    return original(path, method, payload, **kwargs)
                self.remote.gh = gh
                self.controller.tick()
                self.assertIn("completed", self.record)
                self.assertNotIn("two", self.controller.tasks)
                self.controller.tick()
                launches = [c for c in self.remote.calls if c[1] == "/agents"]
                self.assertEqual(len(launches), 1)
                self.assertEqual(launches[0][2]["repos"][0]["startingRef"], NEW)

    def test_dry_run_does_not_send_or_persist(self):
        self.failed_review()
        self.controller.dry = True
        self.process()
        self.assertFalse(self.posts())
        self.assertFalse((Path(self.temp.name) / "controller.json").exists())

    def test_full_pool_defers_finished_workers_correction_even_when_observed_first(self):
        self.failed_review()
        for i in range(4):
            task = "active-" + str(i)
            self.controller.plan["tasks"].append({"id": task, "depends_on": []})
            self.controller.tasks[task] = {"agent_id": task, "submitted": True}
        original = self.remote.agent
        self.remote.agent = lambda r: original(r) if r["agent_id"] == "bc-one" else {"status": "RUNNING", "run_id": "active", "git": {}}
        self.controller.tick()
        self.assertFalse(self.posts())
        self.assertIn("slots occupied", self.record["waiting"])

    def test_finished_correction_with_unchanged_failed_head_backs_off(self):
        self.failed_review()
        self.process()
        self.remote.run_id = "run-new"
        self.process()
        self.assertEqual(len(self.posts()), 1)
        self.assertIn("backoff", self.record["waiting"])
        self.assertNotIn("halted", self.record)

    def restart(self):
        self.controller.save()
        self.controller = Controller(self.remote, self.controller.plan, self.temp.name)
        self.record = self.controller.tasks["one"]

    def advance(self, minutes):
        return patch("build_controller.now", return_value=(dt.datetime(2026, 11, 8,
            tzinfo=dt.timezone.utc) + dt.timedelta(minutes=minutes)).isoformat())

    def finish_correction(self, revision=None):
        self.remote.run_id = self.record["last_dispatched_run"]
        self.remote.run_status = "FINISHED"
        if revision:
            self.remote.pr["head"]["sha"] = revision
            self.remote.context["head"] = revision
            self.remote.report["reviewed_head"] = revision

    def test_three_repeated_problems_back_off_then_surface_stall_across_restarts(self):
        self.failed_review()
        for minutes, total in [(0, 1), (4, 1), (5, 2), (14, 2), (15, 3), (30, 3)]:
            with self.advance(minutes):
                self.process()
                self.assertEqual(len(self.posts()), total)
                self.finish_correction()
                self.restart()
        self.assertEqual(self.record["stalled"]["kind"], "no_progress")
        self.assertEqual(self.record["repair_count"], 5)
        self.assertEqual(len(set(c[2]["prompt"]["text"] for c in self.posts())), 2)
        self.assertEqual(len(set(self.record["delivered"])), 3)
        self.assertNotIn("completed", self.record)

    def test_unreachable_ci_server_reruns_once_then_holds_without_a_fix_pass(self):
        self.remote.check_rows["QA bootstrap tests"] = check("QA bootstrap tests", "failure")
        self.remote.infra = {"QA bootstrap tests": ("123", "Temporary failure resolving 'archive.ubuntu.com'")}
        reruns = lambda: [c for c in self.remote.calls if c[1] == "actions/runs/123/rerun-failed-jobs"]
        self.process()
        self.assertEqual(self.posts(), [])
        self.assertEqual(len(reruns()), 1)
        self.assertNotIn("stalled", self.record)
        self.restart()
        self.process()
        self.assertEqual(self.posts(), [])
        self.assertEqual(len(reruns()), 1)
        self.assertEqual(self.record["stalled"]["kind"], "infrastructure")
        self.assertIn("archive.ubuntu.com", self.record["stalled"]["reason"])
        self.assertTrue(any(k.startswith("stalled:one:infrastructure") for k in self.controller.alert_conditions()))
        self.remote.check_rows["QA bootstrap tests"]["conclusion"] = "success"
        self.remote.infra = {}
        self.process()
        self.assertNotIn("infra_hold", self.record)
        self.assertNotEqual(self.record.get("stalled", {}).get("kind"), "infrastructure")
        self.assertEqual(self.posts(), [])

    def test_a_code_failure_beside_an_outage_gets_a_fix_pass_for_the_code_failure_only(self):
        self.remote.check_rows["Core tests"] = check("Core tests", "failure")
        self.remote.check_rows["QA bootstrap tests"] = check("QA bootstrap tests", "failure")
        self.remote.infra = {"QA bootstrap tests": ("123", "Temporary failure resolving 'archive.ubuntu.com'")}
        self.process()
        self.assertEqual(len(self.posts()), 1)
        prompt = self.posts()[0][2]["prompt"]["text"]
        failures = json.loads(prompt.split("Failures: ", 1)[1].split(" These checks", 1)[0])
        self.assertEqual([f["name"] for f in failures], ["Core tests"])
        self.assertIn("not yours to fix and will rerun: QA bootstrap tests.", prompt)
        self.assertNotIn("stalled", self.record)
        self.assertNotIn("infra_hold", self.record)
        self.assertIn(problem_fingerprints({"failed_checks": ["Core tests"]})[0], self.record["repair_problems"])

    def test_code_failures_beside_no_infrastructure_still_get_a_fix_pass(self):
        self.remote.check_rows["Core tests"] = check("Core tests", "failure")
        self.process()
        self.assertEqual(len(self.posts()), 1)
        self.assertNotIn("infra_hold", self.record)

    def test_infrastructure_failures_read_each_failed_job_log(self):
        logs = {"actions/jobs/456/logs": b"x\n2026-11-11T13:50:43Z   Temporary failure resolving 'archive.ubuntu.com'\ny\n",
                "actions/jobs/789/logs": b"--- FAIL: TestStall\n    context deadline exceeded\n",
                "actions/jobs/790/logs": b"2026-11-11T13:51:30Z W: Failed to fetch http://x/InRelease"}
        remote = Remote()
        remote.gh = lambda path, method="GET", payload=None, binary=False: logs[path]
        url = "https://github.com/CharitonMedia/togavsu/actions/runs/{}/job/{}"
        found = remote.infrastructure_failures([{"name": "QA", "url": url.format(123, 456)},
            {"name": "Core", "url": url.format(124, 789)}, {"name": "Apt", "url": url.format(125, 790)},
            {"name": "Unlinked", "url": None}])
        self.assertEqual(sorted(found), ["Apt", "QA"])
        self.assertEqual(found["QA"], ("123", "2026-11-11T13:50:43Z   Temporary failure resolving 'archive.ubuntu.com'"))
        self.assertEqual(found["Apt"][0], "125")

    def test_fix_pass_limit_holds_after_three_then_resume_grants_three_more(self):
        self.controller.plan["max_corrections_per_assignment"] = 3
        self.failed_review()
        self.remote.cursor = self.unique_run_post
        for i in range(5):
            self.remote.report["findings"] = [{"file": "internal/a.go", "detail": "defect " + str(i)}]
            if i:
                self.finish_correction(format(i, "040x"))
            with self.advance(i * 30):
                self.process()
            self.restart()
        self.assertEqual(len(self.posts()), 3)
        self.assertEqual(self.record["stalled"]["kind"], "correction_ceiling")
        self.assertIn("3 fix passes", self.record["stalled"]["reason"])
        self.controller.resume("one", "Patrick")
        self.assertEqual(self.record["correction_base"], 3)
        self.remote.report["findings"] = [{"file": "internal/a.go", "detail": "defect 9"}]
        self.finish_correction(format(9, "040x"))
        with self.advance(300):
            self.process()
        self.assertEqual(len(self.posts()), 4)
        self.assertNotIn("stalled", self.record)

    def test_new_sha_and_run_ids_do_not_reset_identical_findings_budget(self):
        self.failed_review()
        for i in range(4):
            with self.advance(i * 30):
                self.remote.cursor = lambda *args, **kwargs: self.unique_run_post(*args, **kwargs)
                self.process()
                self.finish_correction(str(i + 1) * 40)
        self.assertEqual(len(self.posts()), 3)
        self.assertEqual(self.record["stalled"]["kind"], "no_progress")

    def unique_run_post(self, method, path, body=None):
        self.remote.calls.append((method, path, body))
        return {"run": {"id": "run-" + str(len(self.posts()))}}

    def test_new_findings_continue_after_repeated_problem_stall(self):
        self.failed_review()
        for i in range(4):
            with self.advance(i * 30):
                self.process()
                self.finish_correction()
        self.assertIn("stalled", self.record)
        self.remote.report["findings"] = [{"detail": "Different independently reviewed defect"}]
        self.finish_correction(NEW)
        with self.advance(91):
            self.process()
        self.assertEqual(len(self.posts()), 4)
        self.assertEqual(self.record["repair_window"]["attempts"], 1)
        self.assertNotIn("stalled", self.record)
        self.assertEqual(self.record["repair_count"], 6)

    def test_alternating_findings_do_not_reset_previously_consumed_budget(self):
        self.failed_review()
        for i, defect in enumerate(("A", "B", "A", "B", "A", "B", "A")):
            with self.advance(i * 30):
                self.remote.report["findings"] = [{"detail": defect}]
                self.process()
                self.finish_correction(format(i + 1, "040x"))
                self.restart()
        self.assertEqual(len(self.posts()), 6)
        self.assertEqual(self.record["repair_window"]["attempts"], 3)
        self.assertEqual(self.record["stalled"]["kind"], "no_progress")
        self.assertEqual(len(self.record["repair_problems"]), 2)

    def test_mixed_finding_sets_preserve_each_budget_and_backoff_across_restarts(self):
        self.failed_review()
        for minute, defects, total in ((0, ["A"], 1), (4, ["A", "B"], 1), (5, ["A", "B"], 2),
                (14, ["A", "C"], 2), (15, ["A", "C"], 3), (30, ["A", "D"], 3)):
            with self.advance(minute):
                self.remote.report["findings"] = [{"detail": defect} for defect in defects]
                self.process()
                self.assertEqual(len(self.posts()), total)
                self.finish_correction(format(minute + 1, "040x"))
                self.restart()
        for defect, attempts in (("A", 3), ("B", 1), ("C", 1), ("D", 0)):
            fingerprint = problem_fingerprints(review_problem([{"detail": defect}]))[0]
            self.assertEqual(self.record["repair_problems"][fingerprint]["attempts"], attempts)
        self.assertEqual(self.record["stalled"]["kind"], "no_progress")
        self.assertEqual(self.record["repair_count"], 5)

    def test_mixed_failed_check_sets_preserve_persistent_check_budget(self):
        for i, companion in enumerate((None, "QA harness tests", "API contract tests", "Supervisor tests")):
            with self.advance(i * 30):
                self.remote.check_rows = {name: check(name) for name in ("Setup checks", "Codex checkpoint")}
                self.remote.check_rows["Core tests"] = check("Core tests", "failure")
                if companion:
                    self.remote.check_rows[companion] = check(companion, "failure")
                self.process()
                self.finish_correction(format(i + 1, "040x"))
                self.restart()
        fingerprint = problem_fingerprints({"failed_checks": ["Core tests"]})[0]
        self.assertEqual(self.record["repair_problems"][fingerprint]["attempts"], 3)
        self.assertEqual(len(self.posts()), 3)
        self.assertEqual(self.record["stalled"]["kind"], "no_progress")

    def test_mixed_missing_check_sets_preserve_persistent_check_budget(self):
        names = ("A", "B", "C", "D")
        spec = dict(SPEC, required_checks=list(names))
        for i, missing in enumerate(({"A"}, {"A", "B"}, {"A", "C"}, {"A", "D"})):
            with self.advance(i * 30):
                self.remote.check_rows = {name: check(name) for name in ("Setup checks", "Codex checkpoint") + names
                    if name not in missing}
                self.record["check_wait"] = {"head": HEAD, "since": "2026-11-07T22:00:00+00:00"}
                self.controller.process(spec, self.record, self.remote.agent(self.record), BASE)
                self.finish_correction()
                self.restart()
        fingerprint = problem_fingerprints({"missing_checks": ["A"]})[0]
        self.assertEqual(self.record["repair_problems"][fingerprint]["attempts"], 3)
        self.assertEqual(len(self.posts()), 3)
        self.assertEqual(self.record["stalled"]["kind"], "no_progress")

    def test_mixed_set_waits_for_latest_individual_backoff_deadline(self):
        self.failed_review()
        for minute, defects, total in ((0, ["A"], 1), (5, ["A"], 2), (20, ["B"], 3),
                (21, ["A", "B"], 3), (25, ["A", "B"], 4)):
            with self.advance(minute):
                self.remote.report["findings"] = [{"detail": defect} for defect in defects]
                self.process()
                self.assertEqual(len(self.posts()), total)
                if minute == 21:
                    self.assertIn("00:25:00", self.record["waiting"])
                self.finish_correction(format(minute + 1, "040x"))
                self.restart()

    def test_mixed_ambiguous_dispatch_increments_each_distinct_problem_once(self):
        self.failed_review()
        self.remote.report["findings"] = [{"detail": "A"}, {"detail": "A"}, {"detail": "B"}]
        self.remote.fail_post = True
        with self.advance(0):
            with self.assertRaises(TimeoutError):
                self.process()
            self.assertEqual(len(self.record["intent"]["problems"]), 2)
            self.restart()
            self.process()
            self.assertTrue(all(w["attempts"] == 0 for w in self.record["repair_problems"].values()))
            self.remote.run_id, self.remote.run_status = "arrived", "RUNNING"
            self.process()
            self.assertIn("intent", self.record)
            self.assertTrue(all(w["attempts"] == 0 for w in self.record["repair_problems"].values()))
            self.controller.acknowledge(self.record, "arrived")  # Independently verified delivery.
            self.restart()
            self.process()
        self.assertTrue(all(w["attempts"] == 1 for w in self.record["repair_problems"].values()))
        self.assertEqual(self.record["repair_count"], 3)
        self.assertEqual(len(self.posts()), 1)

    def test_review_metadata_and_order_changes_do_not_reset_budget(self):
        self.failed_review()
        findings = [{"file": "one.go", "detail": "Same defect", "priority": "P1"},
                    {"file": "two.go", "detail": "Another defect", "priority": "P2"}]
        for i in range(4):
            with self.advance(i * 30):
                self.remote.report["findings"] = copy.deepcopy(findings[::1 if i % 2 else -1])
                for finding in self.remote.report["findings"]:
                    finding["priority"] = "P0" if i % 2 else "P2"
                self.remote.report["summary"] = "Summary " + str(i)
                self.remote.pr["body"] = self.remote.context["body"] = "Evidence " + str(i)
                self.remote.check_rows["Codex checkpoint"]["id"] = i + 1
                self.process()
                self.finish_correction(format(i + 1, "040x"))
                self.restart()
        self.assertEqual(len(self.posts()), 3)
        self.assertEqual(len(self.record["repair_problems"]), 2)
        self.assertIn("stalled", self.record)

    def test_line_locations_do_not_reset_same_defect_budget(self):
        self.failed_review()
        for i in range(4):
            with self.advance(i * 30):
                file = "internal/api.go:" + str(20 + i)
                self.remote.report["findings"] = [{"file": file,
                    "detail": "Missing authorization in " + file + " (line " + str(20 + i) + ")"}]
                self.process()
                self.finish_correction(format(i + 1, "040x"))
                self.restart()
        self.assertEqual(len(self.posts()), 3)
        self.assertEqual(len(self.record["repair_problems"]), 1)
        self.assertIn("stalled", self.record)

    def test_location_normalization_preserves_defect_numbers_and_file_identity(self):
        first = [{"file": "api.go:12:3", "detail": "Wrong HTTP 401 (lines 12-14)"}]
        moved = [{"file": "api.go#L40-L42", "detail": "Wrong HTTP 401 (line 40)"}]
        self.assertEqual(review_problem(first), review_problem(moved))
        moved[0]["detail"] = "Wrong HTTP 403 (line 40)"
        self.assertNotEqual(review_problem(first), review_problem(moved))
        moved[0] = {"file": "other.go:12", "detail": first[0]["detail"]}
        self.assertNotEqual(review_problem(first), review_problem(moved))

    def test_inline_paths_and_full_line_column_ranges_normalize(self):
        first = [{"file": "internal/api.go", "detail": "At internal/api.go:20, missing HTTP 401 check"}]
        moved = [{"file": "internal/api.go:21:5-23:8", "detail": "At internal/api.go:21:5-23:8, missing HTTP 401 check"}]
        self.assertEqual(review_problem(first), review_problem(moved))
        moved[0] = {"file": "internal/api.go#L45-L46", "detail": "At internal/api.go#L45-L46, missing HTTP 401 check"}
        self.assertEqual(review_problem(first), review_problem(moved))
        moved[0]["detail"] = "At internal/api.go:22, missing HTTP 403 check"
        self.assertNotEqual(review_problem(first), review_problem(moved))

    def test_many_distinct_submissions_are_not_lifetime_limited(self):
        self.failed_review()
        self.record["repair_count"] = 38
        for i in range(8):
            self.remote.report["findings"] = [{"detail": "Defect " + str(i)}]
            self.finish_correction(format(i + 1, "040x")) if i else None
            with self.advance(i):
                self.process()
                self.restart()
        self.assertEqual(len(self.posts()), 8)
        self.assertEqual(self.record["repair_count"], 46)
        self.assertNotIn("halted", self.record)

    def test_consecutive_fixed_key_repeats_stay_bounded_despite_new_run_ids(self):
        for case in ("interrupted", "missing-pr", "draft"):
            with self.subTest(case=case):
                self.setUp()
                if case == "interrupted":
                    self.remote.run_status = "ERROR"
                elif case == "missing-pr":
                    self.record.pop("pr")
                else:
                    self.remote.pr["draft"] = True
                self.remote.cursor = self.unique_run_post
                for i in range(5):
                    with self.advance(i * 30):
                        self.process()
                        self.remote.run_id = self.record["last_dispatched_run"]
                self.assertEqual(len(self.posts()), 3)
                self.assertEqual(self.record["stalled"]["kind"], "no_progress")

    def test_fixed_key_budget_resets_after_progress(self):
        for case in ("interrupted", "draft"):
            with self.subTest(case=case):
                self.setUp()
                self.remote.cursor = self.unique_run_post
                if case == "interrupted":
                    self.remote.run_status = "ERROR"
                else:
                    self.remote.pr["draft"] = True
                for i in range(2):
                    with self.advance(i * 30):
                        self.process()
                    self.remote.run_id = self.record["last_dispatched_run"]
                self.assertEqual(self.record["repair_window"]["attempts"], 2)
                if case == "interrupted":
                    # A finished run with its PR is a different state; the next interruption starts a new streak.
                    self.hold_review()
                    self.remote.run_status = "FINISHED"
                    with self.advance(60):
                        self.process()
                    self.hold_review(False)
                    self.remote.run_id, self.remote.run_status = "later-run", "ERROR"
                else:
                    self.remote.pr["head"]["sha"] = NEW  # New head, still draft.
                for i in range(3):
                    self.restart()  # Fresh tick capacity; direct process() calls never release slots.
                    with self.advance(90 + i * 30):
                        self.process()
                    self.remote.run_id = self.record["last_dispatched_run"]
                    if i == 0:
                        self.assertEqual(self.record["repair_window"]["attempts"], 1)
                    self.assertNotIn("stalled", self.record)
                self.assertEqual(len(self.posts()), 5)
                self.restart()
                with self.advance(200):
                    self.process()
                self.assertEqual(len(self.posts()), 5)
                self.assertEqual(self.record["stalled"]["kind"], "no_progress")

    def test_reworded_findings_surface_attention_then_hold_at_correction_ceiling(self):
        for soft, hard in ((3, 5), (None, None)):
            with self.subTest(soft=soft, hard=hard):
                self.setUp()
                if soft:
                    self.controller.plan.update(correction_attention_threshold=soft, max_corrections_per_assignment=hard)
                soft, hard = soft or 10, hard or 30
                self.failed_review()
                self.remote.cursor = self.unique_run_post
                for i in range(hard + 2):
                    # The same unresolved defect, reworded on each new head.
                    self.remote.report["findings"] = [{"file": "internal/trust/ledger.go",
                        "detail": "Ledger reversal still drops the memo (wording " + str(i) + ")"}]
                    if i:
                        self.finish_correction(format(i, "040x"))
                    with self.advance(i):
                        self.controller.tick()
                    self.restart()
                    volume = self.record.get("correction_volume", 0)
                    self.assertEqual(volume, min(i + 1, hard))
                    self.assertEqual(len(self.posts()), min(i + 1, hard))
                    status = json.loads((Path(self.temp.name) / "status.json").read_text())
                    self.assertEqual(status["tasks"]["one"]["correction_volume"], volume)
                    if volume < soft:
                        self.assertEqual(status["health"], "observing")
                        self.assertNotIn("stalled", self.record)
                    elif i < hard:
                        self.assertEqual(status["health"], "needs_attention")
                        self.assertEqual(self.record["stalled"]["kind"], "high_correction_volume")
                        self.assertNotIn("halted", self.record)
                    else:
                        self.assertEqual(status["health"], "needs_attention")
                        self.assertEqual(self.record["stalled"]["kind"], "correction_ceiling")
                        self.assertNotIn("halted", self.record)
                self.assertNotEqual(self.record.get("halted"), LEGACY_REPAIR_HALT)
                # The hold stops corrections only; a passing exact-revision review still merges.
                self.remote.report.update(verdict="pass", findings=[])
                self.remote.check_rows["Codex checkpoint"]["conclusion"] = "success"
                self.finish_correction(NEW)
                with self.advance(hard + 5):
                    self.controller.tick()
                self.assertIn("completed", self.record)
                self.assertEqual(len(self.posts()), hard)

    def test_repeated_ci_failure_is_bounded_across_heads(self):
        self.remote.check_rows["Core tests"] = check("Core tests", "failure")
        self.remote.cursor = self.unique_run_post
        for i in range(4):
            with self.advance(i * 30):
                self.process()
                self.finish_correction(format(i + 1, "040x"))
        self.assertEqual(len(self.posts()), 3)
        self.assertIn("stalled", self.record)

    def test_only_obsolete_lifetime_cap_is_recovered_and_history_survives(self):
        self.failed_review()
        self.record.update(halted=LEGACY_REPAIR_HALT, repair_count=38, delivered=["old-delivery"])
        self.process()
        self.assertNotIn("halted", self.record)
        self.assertEqual(self.record["recovered_halts"][0]["reason"], LEGACY_REPAIR_HALT)
        self.assertEqual(self.record["repair_count"], 39)
        self.assertIn("old-delivery", self.record["delivered"])
        self.restart()
        self.process()
        self.assertEqual(len(self.record["recovered_halts"]), 1)
        self.assertEqual(len(self.posts()), 1)

    def test_other_safety_halts_never_clear_for_new_revisions_or_runs(self):
        for reason in ("Worker changed protected control-plane file; requires independent control-plane review",
                "Branch protection changed or no longer enforces required checkpoints", "Assignment PR closed without merge",
                "Correction finished without changing the failing revision; no-progress stop"):
            with self.subTest(reason=reason):
                self.setUp()
                self.record["halted"] = reason
                self.remote.pr["head"]["sha"] = NEW
                self.remote.run_id = "different-run"
                self.process()
                self.assertEqual(self.record["halted"], reason)
                self.assertFalse(self.remote.calls)

    def test_legacy_delivered_correction_gets_bounded_recovery_only_after_observation(self):
        self.failed_review()
        self.record.update(delivered=["review:" + HEAD], last_dispatched_run="legacy-run")
        with self.advance(0):
            self.process()
            self.assertFalse(self.posts())
            self.remote.run_id = "legacy-run"
            self.process()
            self.assertFalse(self.posts())
        with self.advance(5):
            self.process()
        self.assertEqual(len(self.posts()), 1)
        self.assertEqual(self.record["repair_window"]["attempts"], 2)

    def test_ambiguous_recovery_keeps_budget_and_intent_across_restart(self):
        self.failed_review()
        with self.advance(0):
            self.process()
            self.finish_correction()
        self.remote.fail_post = True
        with self.advance(5):
            with self.assertRaises(TimeoutError):
                self.process()
            self.restart()
            self.process()
            self.assertEqual(len(self.posts()), 2)
            self.assertEqual(self.record["repair_window"]["attempts"], 1)
            self.assertIn("intent", self.record)
            self.remote.run_id, self.remote.run_status = "recovered-run", "RUNNING"
            self.process()
            self.assertIn("intent", self.record)
            self.assertEqual(self.record["repair_window"]["attempts"], 1)
            self.controller.acknowledge(self.record, "recovered-run")  # Independently verified delivery.
            self.process()
            self.assertEqual(self.record["repair_window"]["attempts"], 2)
            self.assertNotIn("intent", self.record)
            self.assertNotIn("halted", self.record)
            self.assertEqual(len(self.posts()), 2)
            self.restart()
            fingerprint = self.record["repair_window"]["fingerprint"]
            self.assertEqual(self.record["repair_problems"][fingerprint]["attempts"], 2)

    def test_crash_after_intent_before_post_never_blindly_replays(self):
        self.failed_review()
        original = self.controller.save
        def crash():
            original()
            if self.record.get("intent"):
                raise RuntimeError("simulated crash before POST")
        self.controller.save = crash
        with self.assertRaises(RuntimeError):
            self.process()
        self.controller.save = original
        self.restart()
        self.process()
        self.assertFalse(self.posts())
        self.assertIn("intent", self.record)
        self.assertEqual(self.record["repair_window"]["attempts"], 0)

    def test_reconciling_intent_does_not_clear_unrelated_safety_halt(self):
        self.record["intent"] = {"key": "old", "repair": True, "previous_run": "prior", "time": "2026-11-08T00:00:00+00:00"}
        self.record["halted"] = "Ownership mismatch"
        self.process()
        self.assertEqual(self.record["halted"], "Ownership mismatch")
        self.assertFalse(self.posts())

    def test_unrelated_halt_survives_predecessor_then_new_run_reconciliation(self):
        self.record["intent"] = {"key": "old", "repair": True, "previous_run": "run-old",
            "time": "2026-11-08T00:00:00+00:00"}
        self.record["halted"] = "Ownership mismatch"
        self.process()
        self.assertEqual(self.record["halted"], "Ownership mismatch")
        self.assertIn("intent", self.record)
        self.restart()
        self.remote.run_id, self.remote.run_status = "run-arrived", "RUNNING"
        self.process()
        self.assertIn("intent", self.record)
        self.controller.acknowledge(self.record, "run-arrived")  # Independently verified delivery.
        self.process()
        self.assertNotIn("intent", self.record)
        self.assertEqual(self.record["halted"], "Ownership mismatch")
        self.assertFalse(self.remote.calls)
        self.assertNotIn("completed", self.record)

    def test_three_run_identity_reserves_capacity_and_blocks_green_merge_after_restart(self):
        for legacy in (False, True):
            with self.subTest(legacy=legacy):
                self.setUp()
                self.record.update(last_dispatched_run="R3", last_dispatch_at="2026-11-08T00:00:00+00:00")
                if not legacy:
                    self.record["last_dispatch_source_run"] = "R2"
                for i in range(3):
                    task = "active-" + str(i)
                    self.controller.plan["tasks"].append({"id": task, "depends_on": []})
                    self.controller.tasks[task] = {"agent_id": task, "submitted": True}
                self.controller.plan["tasks"].append({"id": "five", "depends_on": []})
                original = self.remote.agent
                self.remote.agent = lambda r: original(r) if r["agent_id"] == "bc-one" else {
                    "status": "RUNNING", "run_id": "active", "git": {}}
                for minute, run_id in ((0, "R1"), (1, None), (2, ""), (16, "R2"), (17, "R4")):
                    self.remote.run_id = run_id
                    self.restart()
                    with self.advance(minute):
                        self.controller.tick()
                    self.assertEqual(self.controller.occupied, 4)
                    self.assertNotIn("five", self.controller.tasks)
                    self.assertNotIn("completed", self.record)
                    self.assertEqual(self.record["last_dispatched_run"], "R3")
                    self.assertFalse(any(c[1].startswith("pulls/") or c[1] == "/agents" for c in self.remote.calls))
                    self.assertFalse(self.posts())
                self.assertEqual(self.record["stalled"]["kind"], "run_observation")
                self.remote.run_id, self.remote.run_status = "R3", "RUNNING"
                self.restart()
                with self.advance(18):
                    self.controller.tick()
                self.assertNotIn("stalled", self.record)
                self.assertEqual(self.controller.occupied, 4)
                # Even after seeing R3 active, an older terminal snapshot cannot
                # prove R3 ended or release its slot on a later restart.
                self.remote.run_id, self.remote.run_status = "R1", "FINISHED"
                self.restart()
                with self.advance(19):
                    self.controller.tick()
                self.assertEqual(self.controller.occupied, 4)
                self.assertNotIn("five", self.controller.tasks)
                self.assertNotIn("completed", self.record)
                self.assertFalse(any(c[1].startswith("pulls/") for c in self.remote.calls))
                self.remote.run_id = "R3"
                self.restart()
                with self.advance(20):
                    self.controller.tick()
                self.assertIn("completed", self.record)
                self.assertFalse(self.posts())

    def observe_at(self, minute, run_id, status):
        self.remote.calls.clear()
        self.remote.run_id, self.remote.run_status = run_id, status
        self.restart()
        with self.advance(minute):
            self.controller.tick()

    def pr_reads(self):
        return [c for c in self.remote.calls if c[1].startswith("pulls/")]

    def hold_review(self, held=True):
        original = FakeRemote.review.__get__(self.remote)
        def pending(check):
            raise ReviewPending("Workflow attempt is still queued or running")
        self.remote.review = pending if held else original

    def test_newer_run_after_observed_acknowledgement_merges_green_pr_and_releases_slot(self):
        self.record.update(last_dispatched_run="R3", last_dispatch_source_run="R2",
            last_dispatch_at="2026-11-08T00:00:00+00:00")
        self.hold_review()
        self.observe_at(1, "R3", "RUNNING")
        self.assertTrue(self.record["last_dispatched_run_observed"])
        self.assertEqual(self.controller.occupied, 1)
        self.observe_at(2, "R3", "FINISHED")
        self.assertEqual(self.controller.occupied, 0)
        self.assertEqual(self.record["waiting"], "Codex workflow attempt queued or running")
        self.hold_review(False)
        self.observe_at(20, "Z", "FINISHED")
        self.assertIn("completed", self.record)
        self.assertEqual(self.controller.occupied, 0)
        self.assertNotIn("stalled", self.record)
        self.assertFalse(self.posts())

    def test_an_unobserved_lane_with_two_live_cursor_runs_holds_two_slots(self):
        def two_live(record):
            raise build_controller.ObservationError("Cursor answered a withdrawn tag as its retry went out", 2)
        self.remote.agent = two_live
        self.restart()
        self.remote.agent = two_live
        self.controller.tick()
        self.assertEqual(self.controller.occupied, 2)

    def test_continuation_after_observed_run_is_an_active_worker_not_an_unobserved_dispatch(self):
        self.record.update(last_dispatched_run="R3", last_dispatch_source_run="R2",
            last_dispatch_at="2026-11-08T00:00:00+00:00")
        self.observe_at(1, "R3", "RUNNING")
        self.hold_review()
        self.observe_at(2, "R3", "FINISHED")
        self.assertEqual(self.controller.occupied, 0)
        self.hold_review(False)
        for minute in (16, 20):
            self.observe_at(minute, "Z", "RUNNING")
            self.assertEqual(self.controller.occupied, 1)
            self.assertEqual(self.record["waiting"], "Cursor run active; awaiting completion")
            self.assertEqual(self.record["active_watch"]["run_id"], "Z")
            self.assertNotIn("stalled", self.record)
            self.assertNotIn("dispatch_visibility_since", self.record)
            self.assertFalse(self.pr_reads())
        self.assertFalse(self.posts())

    def test_stale_or_unidentified_runs_stay_reserved_around_acknowledged_run_observation(self):
        self.record.update(last_dispatched_run="R3", last_dispatch_source_run="R2",
            last_dispatch_at="2026-11-08T00:00:00+00:00")
        for minute, run_id in ((1, "R2"), (2, "R9")):
            self.observe_at(minute, run_id, "FINISHED")
            self.assertEqual(self.controller.occupied, 1)
            self.assertNotIn("last_dispatched_run_observed", self.record)
            self.assertFalse(self.pr_reads())
        self.assertEqual(self.record["last_dispatch_stale_runs"], ["R2", "R9"])
        self.observe_at(3, "R3", "RUNNING")
        # Seeing R3 does not turn its predecessor or a run reported before it into a newer run.
        for minute, run_id, status in ((4, "R2", "FINISHED"), (5, "R9", "FINISHED"), (6, None, "RUNNING"), (7, "", "RUNNING")):
            self.observe_at(minute, run_id, status)
            self.assertEqual(self.controller.occupied, 1)
            self.assertNotIn("completed", self.record)
            self.assertFalse(self.pr_reads())
            self.assertEqual(self.record["waiting"], "Await observation of acknowledged Cursor run; no duplicate prompt")
        self.observe_at(8, "Z", "FINISHED")
        self.assertIn("completed", self.record)
        self.assertFalse(self.posts())

    def test_new_acknowledgement_after_observed_run_reserves_until_its_own_run_is_seen(self):
        self.record.update(last_dispatched_run="R3", last_dispatch_source_run="R2",
            last_dispatch_at="2026-11-08T00:00:00+00:00")
        self.hold_review()
        self.observe_at(1, "R3", "FINISHED")
        self.assertTrue(self.record["last_dispatched_run_observed"])
        self.assertNotIn("completed", self.record)
        self.hold_review(False)
        self.record["intent"] = {"key": "conflict:" + HEAD + ":" + BASE, "repair": False,
            "previous_run": "R3", "time": "2026-11-08T00:02:00+00:00"}
        self.controller.acknowledge(self.record, "R5")
        self.assertNotIn("last_dispatched_run_observed", self.record)
        self.assertNotIn("last_dispatch_stale_runs", self.record)
        for minute, run_id in ((3, "R3"), (4, "Z")):
            self.observe_at(minute, run_id, "FINISHED")
            self.assertEqual(self.controller.occupied, 1)
            self.assertNotIn("completed", self.record)
            self.assertFalse(self.pr_reads())
        self.observe_at(5, "R5", "FINISHED")
        self.assertTrue(self.record["last_dispatched_run_observed"])
        self.assertIn("completed", self.record)
        self.assertFalse(self.posts())

    def test_acknowledged_run_superseded_between_ticks_is_verified_directly_and_merges(self):
        for legacy in (False, True):
            with self.subTest(legacy=legacy):
                self.setUp()
                if legacy:
                    # Base-format record already stuck: no predecessor, dispatch time or observed flag.
                    self.record.update(last_dispatched_run="R3", dispatch_visibility_since="2026-11-07T00:00:00+00:00",
                        stalled={"kind": "run_observation", "reason": "Acknowledged Cursor run not observed within 15 minutes"})
                else:
                    self.record.update(last_dispatched_run="R3", last_dispatch_source_run="R2",
                        last_dispatch_at="2026-11-08T00:00:00+00:00")
                self.remote.runs["R3"] = {"status": "FINISHED", "git": {}}
                self.observe_at(30, "Z", "FINISHED")
                self.assertIn(("GET", "/agents/bc-one/runs/R3", None), self.remote.calls)
                self.assertTrue(self.record["last_dispatched_run_observed"])
                self.assertIn("completed", self.record)
                self.assertNotIn("stalled", self.record)
                self.assertNotIn("dispatch_visibility_since", self.record)
                self.assertEqual(self.controller.occupied, 0)
                self.assertFalse(self.posts())

    def test_latest_run_reported_while_acknowledged_run_was_unverifiable_needs_creation_order(self):
        for z_created, merges in (("2026-11-08T00:03:00+00:00", True), ("2026-11-07T23:00:00+00:00", False), (None, False)):
            with self.subTest(z_created=z_created):
                self.setUp()
                self.record.update(last_dispatched_run="R3", last_dispatch_source_run="R2",
                    last_dispatch_at="2026-11-08T00:00:00+00:00")
                self.observe_at(1, "Z", "FINISHED")  # R3 not yet served by ID.
                self.assertEqual(self.record["last_dispatch_stale_runs"], ["Z"])
                self.remote.runs["R3"] = {"status": "FINISHED", "git": {}, "created_at": "2026-11-08T00:01:00+00:00"}
                original = self.remote.agent
                self.remote.agent = lambda r: dict(original(r), created_at=z_created)
                self.observe_at(2, "Z", "FINISHED")
                self.assertTrue(self.record["last_dispatched_run_observed"])
                self.assertEqual("completed" in self.record, merges)
                self.assertEqual(self.controller.occupied, 0 if merges else 1)

    def test_unverifiable_acknowledged_run_stays_fail_closed_without_failing_other_tasks(self):
        failures = {"404": None, "mismatch": ObservationError("Cursor run response does not match the requested agent and run"),
                    "timeout": TimeoutError("unreachable")}
        for name, error in failures.items():
            with self.subTest(failure=name):
                self.setUp()
                self.record.update(last_dispatched_run="R3", last_dispatch_source_run="R2",
                    last_dispatch_at="2026-11-08T00:00:00+00:00")
                if error is not None:
                    def failing(record, run_id, error=error):
                        raise error
                    self.remote.run = failing
                self.controller.plan["tasks"].append({"id": "two", "depends_on": []})
                self.controller.tasks["two"] = {"agent_id": "two", "submitted": True}
                original = self.remote.agent
                self.remote.agent = lambda r: original(r) if r["agent_id"] == "bc-one" else {
                    "status": "RUNNING", "run_id": "two-run", "git": {}}
                for minute in (1, 16):
                    self.observe_at(minute, "Z", "FINISHED")
                    self.assertEqual(self.controller.occupied, 2)
                    self.assertNotIn("completed", self.record)
                    self.assertNotIn("last_dispatched_run_observed", self.record)
                    self.assertFalse(self.pr_reads())
                    self.assertIn("last_error", self.record)
                    self.assertEqual(self.controller.state["health"], "needs_attention")
                    self.assertEqual(self.controller.tasks["two"]["waiting"], "Cursor run active; awaiting completion")
                self.assertEqual(self.record["stalled"]["kind"], "run_observation")
                if name == "404":
                    self.assertIn("HTTP 404", self.record["last_error"])
                self.assertFalse(self.posts())

    def reconcile_controller(self, run):
        remote, reads = Remote(), []
        def cursor(method, path, body=None):
            reads.append((method, path))
            if isinstance(run, Exception):
                raise run
            return run
        remote.cursor = cursor
        controller = Controller(remote, self.controller.plan, self.temp.name)
        return controller, reads

    def test_operator_reconciliation_acknowledges_only_a_verified_later_run(self):
        intent = {"key": "review:" + HEAD, "repair": True, "previous_run": "R2", "time": "2026-11-08T00:00:00+00:00"}
        self.record.update(intent=intent, halted="Delivery outcome uncertain; no automatic replay")
        self.controller.save()
        good = {"id": "R3", "agentId": "bc-one", "status": "RUNNING", "createdAt": "2026-11-08T00:01:00Z"}
        missing = urllib.error.HTTPError("https://api.cursor.com/v1/agents/bc-one/runs/R3", 404, "missing run", {}, None)
        refusals = [("R3", dict(good, agentId="bc-other"), ObservationError), ("R3", dict(good, id="R9"), ObservationError),
                    ("R3", dict(good, status="UNKNOWN"), ObservationError), ("R3", missing, urllib.error.HTTPError),
                    ("R3", dict(good, createdAt="2026-11-07T23:59:00Z"), ValueError), ("R2", good, ValueError)]
        for run_id, run, expected in refusals:
            with self.subTest(run_id=run_id, run=run):
                controller, reads = self.reconcile_controller(run)
                before = copy.deepcopy(controller.tasks["one"])
                with self.assertRaises(expected):
                    controller.reconcile_intent("one", run_id, "integration-lead")
                self.assertEqual(controller.tasks["one"], before)
                self.assertTrue(all(method == "GET" for method, _ in reads))
                self.assertEqual(reads, [] if run_id == "R2" else [("GET", "/agents/bc-one/runs/" + run_id)])
        for created in ("2026-11-08T00:01:00Z", None):
            with self.subTest(created=created):
                self.setUp()
                self.record.update(intent=intent, halted="Delivery outcome uncertain; no automatic replay")
                self.controller.save()
                controller, reads = self.reconcile_controller(dict(good, createdAt=created))
                with self.advance(5):
                    controller.reconcile_intent("one", "R3", "integration-lead")
                record = controller.tasks["one"]
                self.assertNotIn("intent", record)
                self.assertNotIn("halted", record)
                self.assertEqual(record["last_dispatched_run"], "R3")
                self.assertTrue(record["last_dispatched_run_observed"])
                self.assertEqual(record["delivered"], ["review:" + HEAD])
                self.assertEqual(record["reconciled"][-1]["operator"], "integration-lead")
                self.assertIn("creation time unavailable" if created is None else "after intent", record["reconciled"][-1]["evidence"])
                self.assertIn("Operator integration-lead reconciled", controller.state["events"][-1]["message"])
                self.assertEqual(reads, [("GET", "/agents/bc-one/runs/R3")])
                with self.assertRaises(ValueError):  # Nothing left to reconcile.
                    controller.reconcile_intent("one", "R3", "integration-lead")
                # The reconciled run then releases normally and a green PR merges without a new prompt.
                self.controller, controller.remote = controller, self.remote
                self.restart()
                self.observe_at(10, "R3", "FINISHED")
                self.assertIn("completed", self.record)
                self.assertFalse(self.posts())

    def test_reconcile_cli_requires_operator_and_never_ticks(self):
        intent = {"key": "review:" + HEAD, "repair": True, "previous_run": "R2", "time": "2026-11-08T00:00:00+00:00"}
        self.record["intent"] = intent
        self.controller.save()
        plan = Path(self.temp.name) / "plan.json"
        plan.write_text(json.dumps(dict(self.controller.plan, worker_backend="cursor-cloud",
            alert_email="lead@example.com")))  # A Cloud Agents record.
        base = ["build_controller.py", "--plan", str(plan), "--state", self.temp.name, "--reconcile-intent", "one", "R3"]
        with patch("sys.argv", base), patch("sys.stderr", io.StringIO()), self.assertRaises(SystemExit):
            build_controller.main()
        self.remote.runs["R3"] = {"status": "RUNNING", "git": {}, "created_at": "2026-11-08T00:02:00+00:00"}
        with patch("sys.argv", base + ["--operator", "integration-lead"]), patch("build_controller.Remote", return_value=self.remote):
            build_controller.main()
        state = json.loads((Path(self.temp.name) / "controller.json").read_text())
        self.assertEqual(state["tasks"]["one"]["last_dispatched_run"], "R3")
        self.assertNotIn("intent", state["tasks"]["one"])
        self.assertEqual(state["tick"], 0)
        self.assertFalse(self.posts())
        self.assertFalse(self.pr_reads())

    def test_uncertain_intent_never_binds_an_arbitrary_third_run(self):
        self.failed_review()
        self.remote.run_id = "R2"
        self.remote.fail_post = True
        with self.advance(0):
            with self.assertRaises(TimeoutError):
                self.process()
        self.remote.fail_post = False
        self.remote.report.update(verdict="pass", findings=[])
        self.remote.check_rows["Codex checkpoint"]["conclusion"] = "success"
        for i in range(3):
            task = "active-" + str(i)
            self.controller.plan["tasks"].append({"id": task, "depends_on": []})
            self.controller.tasks[task] = {"agent_id": task, "submitted": True}
        self.controller.plan["tasks"].append({"id": "five", "depends_on": []})
        original = self.remote.agent
        self.remote.agent = lambda r: original(r) if r["agent_id"] == "bc-one" else {
            "status": "RUNNING", "run_id": "active", "git": {}}
        self.remote.calls.clear()
        for minute, run_id in enumerate(("R1", None, "", "R2", "R3"), start=1):
            self.remote.run_id = run_id
            self.restart()
            with self.advance(minute):
                self.controller.tick()
            self.assertEqual(self.controller.occupied, 4)
            self.assertNotIn("five", self.controller.tasks)
            self.assertNotIn("completed", self.record)
            self.assertNotIn("last_dispatched_run", self.record)
            self.assertEqual(self.record["intent"]["previous_run"], "R2")
            self.assertEqual(self.record["repair_window"]["attempts"], 0)
            self.assertEqual(self.record["repair_count"], 2)
            self.assertEqual(self.controller.state["health"], "needs_attention")
            self.assertIn("verify delivery", self.record["waiting"])
            self.assertFalse(any(c[1].startswith("pulls/") or c[1] == "/agents" for c in self.remote.calls))
            self.assertFalse(self.posts())

    def test_invalid_acknowledgement_id_keeps_intent_and_budget_across_restart(self):
        for run_id in (None, "", 123):
            with self.subTest(run_id=run_id):
                self.setUp()
                self.failed_review()
                self.remote.cursor = lambda *args: {"run": {"id": run_id}}
                with self.assertRaisesRegex(ValueError, "valid run ID"):
                    self.process()
                self.assertIn("intent", self.record)
                self.assertEqual(self.record["repair_window"]["attempts"], 0)
                self.assertEqual(self.record["repair_count"], 2)
                self.remote.run_id = "unrelated"
                self.restart()
                self.controller.tick()
                self.assertEqual(self.controller.occupied, 1)
                self.assertIn("intent", self.record)
                self.assertNotIn("completed", self.record)

    def test_invalid_persisted_acknowledgement_is_not_a_missing_reservation(self):
        for run_id in (None, "", 123):
            with self.subTest(run_id=run_id):
                self.setUp()
                self.record["last_dispatched_run"] = run_id
                self.remote.run_id = run_id
                self.restart()
                self.controller.tick()
                self.assertEqual(self.controller.occupied, 1)
                self.assertNotIn("completed", self.record)
                self.assertFalse(any(c[1].startswith("pulls/") for c in self.remote.calls))

    def test_unobserved_acknowledged_run_reserves_capacity_across_restart(self):
        self.failed_review()
        for i in range(3):
            task = "active-" + str(i)
            self.controller.plan["tasks"].append({"id": task, "depends_on": []})
            self.controller.tasks[task] = {"agent_id": task, "submitted": True}
        self.controller.plan["tasks"].append({"id": "five", "depends_on": []})
        original = self.remote.agent
        self.remote.agent = lambda r: original(r) if r["agent_id"] == "bc-one" else {
            "status": "RUNNING", "run_id": "active", "git": {}}
        with self.advance(0):
            self.controller.tick()
        self.assertEqual(len(self.posts()), 1)
        self.assertEqual(self.controller.occupied, 4)
        self.restart()
        with self.advance(1):
            self.controller.tick()
        self.assertEqual(self.controller.occupied, 4)
        self.assertNotIn("five", self.controller.tasks)
        self.assertFalse(any(c[1] == "/agents" for c in self.remote.calls))
        self.assertEqual(len(self.posts()), 1)

    def test_unobserved_acknowledged_run_blocks_green_merge_and_pr_actions(self):
        self.failed_review()
        with self.advance(0):
            self.process()
        self.remote.report.update(verdict="pass", findings=[])
        self.remote.check_rows["Codex checkpoint"]["conclusion"] = "success"
        self.restart()
        self.remote.calls.clear()
        with self.advance(1):
            self.controller.tick()
        self.assertNotIn("completed", self.record)
        self.assertEqual(self.controller.occupied, 1)
        self.assertFalse(any(c[1].startswith("pulls/") for c in self.remote.calls))

    def test_unobserved_run_deadline_precedes_pending_checks_and_clears_on_active(self):
        self.failed_review()
        with self.advance(0):
            self.process()
        self.remote.check_rows["Codex checkpoint"]["status"] = "in_progress"
        self.restart()
        with self.advance(16):
            self.controller.tick()
        self.assertEqual(self.record["stalled"]["kind"], "run_observation")
        self.assertEqual(self.controller.state["health"], "needs_attention")
        self.remote.run_id = self.record["last_dispatched_run"]
        self.remote.run_status = "RUNNING"
        self.restart()
        with self.advance(17):
            self.controller.tick()
        self.assertNotIn("stalled", self.record)
        self.assertEqual(self.controller.state["health"], "observing")
        self.assertEqual(self.controller.occupied, 1)
        self.assertEqual(len(self.posts()), 1)

    def test_missing_snapshot_run_id_reserves_acknowledged_worker(self):
        self.failed_review()
        with self.advance(0):
            self.process()
        self.remote.run_id = None
        self.restart()
        with self.advance(16):
            self.controller.tick()
        self.assertEqual(self.controller.occupied, 1)
        self.assertIn("Terminal Cursor observation lacks a run identity", self.record["last_error"])
        self.assertEqual(self.controller.state["health"], "needs_attention")
        self.assertEqual(len(self.posts()), 1)

    def test_base_format_acknowledgement_reserves_slot_and_blocks_pr_across_restarts(self):
        self.record.update(last_dispatched_run="legacy-run", delivered=["review:" + HEAD], repair_count=38,
            halted=LEGACY_REPAIR_HALT)
        for i in range(3):
            task = "active-" + str(i)
            self.controller.plan["tasks"].append({"id": task, "depends_on": []})
            self.controller.tasks[task] = {"agent_id": task, "submitted": True}
        self.controller.plan["tasks"].append({"id": "five", "depends_on": []})
        original = self.remote.agent
        self.remote.agent = lambda r: original(r) if r["agent_id"] == "bc-one" else {
            "status": "RUNNING", "run_id": "active", "git": {}}
        self.restart()  # Load exactly the old persisted shape, with no source or dispatch time.
        for minute in (0, 1, 16):
            with self.advance(minute):
                self.controller.tick()
                self.assertEqual(self.controller.occupied, 4)
                self.assertNotIn("five", self.controller.tasks)
                self.assertNotIn("completed", self.record)
                self.assertFalse(any(c[1].startswith("pulls/") or c[1] == "/agents" for c in self.remote.calls))
                self.assertFalse(self.posts())
                self.assertNotIn("last_dispatch_at", self.record)
                self.assertEqual(self.record["dispatch_visibility_since"], "2026-11-08T00:00:00+00:00")
                self.restart()
        self.assertEqual(self.record["stalled"]["kind"], "run_observation")
        self.assertEqual(self.controller.state["health"], "needs_attention")
        self.remote.run_id, self.remote.run_status = "legacy-run", "RUNNING"
        with self.advance(17):
            self.controller.tick()
        self.assertNotIn("stalled", self.record)
        self.assertNotIn("dispatch_visibility_since", self.record)
        self.assertEqual(self.controller.occupied, 4)
        self.assertNotIn("five", self.controller.tasks)

    def test_base_format_run_must_match_before_green_merge(self):
        self.record["last_dispatched_run"] = "legacy-run"
        self.restart()
        with self.advance(0):
            self.controller.tick()
        self.assertNotIn("completed", self.record)
        self.assertEqual(self.controller.occupied, 1)
        self.restart()
        self.remote.run_id = "legacy-run"
        with self.advance(1):
            self.controller.tick()
        self.assertIn("completed", self.record)
        self.assertFalse(self.posts())
        self.assertNotIn("dispatch_visibility_since", self.record)

    def test_acknowledged_run_not_yet_visible_never_replays_and_flags_stall(self):
        self.failed_review()
        with self.advance(0):
            self.process()
        with self.advance(16):
            self.process()
        self.assertEqual(len(self.posts()), 1)
        self.assertEqual(self.record["stalled"]["kind"], "run_observation")
        self.finish_correction()
        with self.advance(17):
            self.process()
        self.assertEqual(len(self.posts()), 2)
        self.assertNotIn("stalled", self.record)

    def test_active_timeout_survives_restart_and_heartbeat_without_duplicate_runs(self):
        self.remote.run_status = "RUNNING"
        with self.advance(0):
            self.controller.tick()
        self.restart()
        self.remote.agent = lambda r: {"status": "ACTIVE", "run_id": "run-old", "updated_at": "now", "git": {}}
        with self.advance(31):
            self.controller.tick()
        self.assertEqual(self.record["stalled"]["kind"], "active_run")
        self.assertEqual(self.controller.state["health"], "needs_attention")
        self.assertFalse(self.posts())
        self.assertNotIn("last_productive_progress", self.controller.state)
        self.assertIn("last_successful_tick", self.controller.state)
        status = json.loads((Path(self.temp.name) / "status.json").read_text())
        self.assertEqual(status["health"], "needs_attention")
        self.assertIn("STALLED", [c for c in self.remote.calls if c[0] == "PATCH"][-1][2]["body"])

    def test_new_active_run_or_finished_run_clears_only_active_stall(self):
        self.remote.run_status = "RUNNING"
        with self.advance(0):
            self.process()
        with self.advance(91):
            self.process()
            self.remote.run_id = "new-active"
            self.process()
        self.assertNotIn("stalled", self.record)
        with self.advance(182):
            self.process()
            self.assertIn("stalled", self.record)
            self.remote.run_status = "FINISHED"
            self.failed_review()
            self.process()
        self.assertNotIn("stalled", self.record)
        self.assertEqual(len(self.posts()), 1)

    def test_initial_active_run_keeps_deadline_through_unknown_id_and_restart(self):
        self.remote.run_status = "RUNNING"
        for minute, run_id in ((0, "run-A"), (31, None), (32, "run-A"), (33, None)):
            with self.advance(minute):
                self.remote.run_id = run_id
                self.controller.tick()
                self.assertEqual(self.record["active_watch"]["since"], "2026-11-08T00:00:00+00:00")
                self.assertEqual(self.record["active_watch"]["run_id"], "run-A")
                self.assertEqual(self.record["active_watch"]["observed_run_id"], run_id)
                self.assertEqual(self.controller.occupied, 1)
                if minute:
                    self.assertEqual(self.record["stalled"]["kind"], "active_run")
                    self.assertEqual(self.controller.state["health"], "needs_attention")
                self.restart()
        self.assertFalse(self.posts())
        self.remote.run_id = "run-B"
        with self.advance(34):
            self.controller.tick()
        self.assertEqual(self.record["active_watch"]["since"], "2026-11-08T00:34:00+00:00")
        self.assertNotIn("stalled", self.record)
        self.assertEqual(self.controller.occupied, 1)

    def test_unknown_initial_run_binds_known_id_without_resetting_expired_watch(self):
        self.remote.run_status, self.remote.run_id = "RUNNING", None
        with self.advance(0):
            self.controller.tick()
        self.restart()
        with self.advance(31):
            self.controller.tick()
        self.assertIsNone(self.record["active_watch"]["run_id"])
        self.assertIsNone(self.record["active_watch"]["observed_run_id"])
        self.assertEqual(self.record["stalled"]["kind"], "active_run")
        self.restart()
        self.remote.run_id = "run-A"
        with self.advance(32):
            self.controller.tick()
        self.assertEqual(self.record["active_watch"]["run_id"], "run-A")
        self.assertEqual(self.record["active_watch"]["since"], "2026-11-08T00:00:00+00:00")
        self.assertEqual(self.record["stalled"]["kind"], "active_run")
        self.assertEqual(self.record["stalled"]["run_id"], "run-A")
        self.assertEqual(self.controller.state["health"], "needs_attention")
        self.assertFalse(self.posts())

    def test_active_identity_changes_never_replace_unrelated_warning(self):
        self.remote.run_status = "RUNNING"
        warning = {"kind": "no_progress", "reason": "Existing repeated defect requires inspection", "fingerprint": "existing"}
        self.record["stalled"] = dict(warning)
        for minute, run_id in ((0, None), (31, "run-A"), (32, None), (33, "run-A"), (34, "run-B")):
            with self.advance(minute):
                self.remote.run_id = run_id
                self.controller.tick()
                self.assertEqual(self.record["stalled"], warning)
                self.assertEqual(self.controller.state["health"], "needs_attention")
                self.restart()
        self.assertFalse(self.posts())

    def test_all_halted_tick_is_visible_and_not_product_progress(self):
        self.record["halted"] = "Ownership mismatch"
        self.controller.tick()
        self.assertEqual(self.controller.state["health"], "needs_attention")
        self.assertIn("Needs supervision", self.controller.state["last_result"])
        self.assertNotIn("last_productive_progress", self.controller.state)

    def test_observation_failure_publishes_control_error_without_capacity_leak(self):
        self.remote.agent = lambda r: (_ for _ in ()).throw(TimeoutError("unreachable"))
        for _ in range(2):
            self.controller.tick()
            self.assertEqual(self.controller.occupied, 1)
        self.assertEqual(self.controller.state["health"], "needs_attention")
        self.assertNotIn("last_successful_tick", self.controller.state)
        self.assertFalse(self.posts())
        status = json.loads((Path(self.temp.name) / "status.json").read_text())
        self.assertIn("last_error", status["tasks"]["one"])

    def occupy_other_slots(self):
        for i in range(3):
            task = "active-" + str(i)
            self.controller.plan["tasks"].append({"id": task, "depends_on": []})
            self.controller.tasks[task] = {"agent_id": task, "submitted": True}
        self.controller.plan["tasks"].append({"id": "five", "depends_on": []})

    def test_invalid_statuses_reserve_capacity_across_origins_holds_and_restarts(self):
        invalid = [None, [], {}, {"run_id": "R3"}] + [
            {"status": status, "run_id": "R3"} for status in (None, "", "UNKNOWN", "IDLE", "ARCHIVED", "STOPPED", 0, True, [], {})]
        for origin in ("submitted", "adopted", "launch"):
            for hold in (("plain",) if origin == "adopted" else ("plain", "acknowledged", "intent", "halted")):
                for invalid_snapshot in invalid:
                    with self.subTest(origin=origin, hold=hold, snapshot=invalid_snapshot):
                        self.setUp()
                        if origin == "adopted":
                            self.controller.tasks.clear()
                            (Path(self.temp.name) / "agents.json").write_text(json.dumps({"one": {
                                "agent_id": "bc-one", "submitted": True, "starting_sha": BASE}}))
                        elif origin == "launch":
                            self.record["submitted"] = False
                        if hold in {"acknowledged", "intent"}:
                            self.record.update(last_dispatched_run="R3", last_dispatch_source_run="R2")
                        if hold == "intent":
                            self.record["intent"] = {"key": "pending", "repair": True, "previous_run": "R3", "time": "2026-11-08T00:00:00+00:00"}
                        if hold == "halted":
                            self.record["halted"] = "Ownership mismatch"
                        expected_intent = copy.deepcopy(self.record.get("intent"))
                        self.occupy_other_slots()
                        self.remote.agent = lambda r: copy.deepcopy(invalid_snapshot) if r["agent_id"] == "bc-one" else {
                            "status": "RUNNING", "run_id": "active", "git": {}}
                        for minute in (0, 1):
                            with self.advance(minute):
                                self.controller.tick()
                            self.record = self.controller.tasks["one"]
                            self.assertEqual(self.controller.occupied, 4)
                            self.assertNotIn("five", self.controller.tasks)
                            self.assertNotIn("completed", self.record)
                            self.assertIn("Cursor observation invalid", self.record["last_error"])
                            self.assertEqual(self.record.get("intent"), expected_intent)
                            if hold == "halted":
                                self.assertEqual(self.record["halted"], "Ownership mismatch")
                            if origin == "launch":
                                self.assertTrue(self.record["launch_uncertain"])
                                self.assertFalse(self.record["submitted"])
                            self.assertEqual(self.controller.state["health"], "needs_attention")
                            self.assertNotIn("last_successful_tick", self.controller.state)
                            self.assertFalse(any(c[1].startswith("pulls/") or c[1] == "/agents" for c in self.remote.calls))
                            self.assertFalse(self.posts())
                            self.restart()
                        self.remote.agent = lambda r: {"status": "RUNNING", "run_id": "R3", "git": {}}
                        with self.advance(2):
                            self.controller.tick()
                        self.assertEqual(self.controller.occupied, 4)
                        self.assertTrue(self.record["submitted"])
                        self.assertNotIn("launch_uncertain", self.record)
                        self.assertNotIn("last_error", self.record)
                        self.assertEqual(self.record.get("intent"), expected_intent)
                        if hold == "halted":
                            self.assertEqual(self.record["halted"], "Ownership mismatch")
                        self.assertFalse(any(c[1].startswith("pulls/") or c[1] == "/agents" for c in self.remote.calls))
                        self.assertFalse(self.posts())

    def test_terminal_without_valid_identity_reserves_slot_until_valid_recovery(self):
        for status in ("FINISHED", "ERROR", "CANCELLED", "EXPIRED"):
            for run_id in (None, "", " ", 7, [], {}):
                with self.subTest(status=status, run_id=run_id):
                    self.setUp()
                    self.occupy_other_slots()
                    self.remote.agent = lambda r: {"status": status, "run_id": run_id, "git": {}} if r["agent_id"] == "bc-one" else {
                        "status": "RUNNING", "run_id": "active", "git": {}}
                    for minute in (0, 1):
                        self.restart()
                        with self.advance(minute):
                            self.controller.tick()
                        self.assertEqual(self.controller.occupied, 4)
                        self.assertNotIn("five", self.controller.tasks)
                        self.assertNotIn("completed", self.record)
                        self.assertIn("Cursor observation invalid", self.record["last_error"])
                        self.assertFalse(any(c[1].startswith("pulls/") or c[1] == "/agents" for c in self.remote.calls))
                        self.assertFalse(self.posts())
                    self.remote.agent = lambda r: {"status": status, "run_id": "R3", "git": {}} if r["agent_id"] == "bc-one" else {
                        "status": "RUNNING", "run_id": "active", "git": {}}
                    with self.advance(2):
                        self.controller.tick()
                    self.assertNotIn("last_error", self.record)
                    if status == "FINISHED":
                        self.assertIn("completed", self.record)
                        self.assertFalse(self.posts())
                    else:
                        self.assertEqual(len(self.posts()), 1)
                        self.assertEqual(self.controller.occupied, 4)
                        self.assertNotIn("five", self.controller.tasks)

    def test_direct_processing_rejects_invalid_observation_before_state_changes(self):
        self.record["halted"] = LEGACY_REPAIR_HALT
        original = copy.deepcopy(self.record)
        for snapshot in ({"status": None}, {"status": "FUTURE", "run_id": "R3"}, {"status": "FINISHED"}):
            with self.assertRaises(ObservationError):
                self.controller.process(SPEC, self.record, snapshot, BASE)
            self.assertEqual(self.record, original)
            self.assertFalse(self.remote.calls)

    def test_worker_observation_errors_never_free_capacity_or_overwrite_holds(self):
        errors = [urllib.error.HTTPError("https://api.cursor.com/v1/agents/bc-one/runs/R3", 404, "missing run", {}, None),
                  urllib.error.HTTPError("https://api.cursor.com/v1/agents/bc-one", 403, "forbidden", {}, None),
                  urllib.error.HTTPError("https://api.cursor.com/v1/agents/bc-one", 503, "unavailable", {}, None),
                  TimeoutError("unreachable"), AgentNotFound("Cursor agent endpoint returned HTTP 404")]
        for error in errors:
            for pending in ("acknowledged", "intent", "initial"):
                with self.subTest(error=type(error).__name__, pending=pending):
                    self.setUp()
                    self.record["halted"] = "Ownership mismatch"
                    if pending != "initial":
                        self.record.update(last_dispatched_run="R3", last_dispatch_source_run="R2")
                    if pending == "intent":
                        self.record["intent"] = {"key": "pending", "repair": True, "previous_run": "R3", "time": "2026-11-08T00:00:00+00:00"}
                    before = copy.deepcopy(self.record)
                    self.occupy_other_slots()
                    def unavailable(record):
                        if record["agent_id"] == "bc-one":
                            raise error
                        return {"status": "RUNNING", "run_id": "active", "git": {}}
                    self.remote.agent = unavailable
                    for minute in (0, 1):
                        self.restart()
                        with self.advance(minute):
                            self.controller.tick()
                        self.assertEqual(self.controller.occupied, 4)
                        self.assertNotIn("five", self.controller.tasks)
                        self.assertNotIn("completed", self.record)
                        self.assertEqual(self.record["halted"], "Ownership mismatch")
                        self.assertEqual(self.record.get("intent"), before.get("intent"))
                        self.assertEqual(self.record.get("last_dispatched_run"), before.get("last_dispatched_run"))
                        self.assertIn("last_error", self.record)
                        self.assertEqual(self.controller.state["health"], "needs_attention")
                        self.assertNotIn("last_successful_tick", self.controller.state)
                        self.assertFalse(any(c[1].startswith("pulls/") or c[1] == "/agents" for c in self.remote.calls))
                        self.assertFalse(self.posts())

    def test_run_404_during_launch_reconciliation_keeps_slot_until_observed(self):
        self.record["submitted"] = False
        self.occupy_other_slots()
        def unavailable(record):
            if record["agent_id"] == "bc-one":
                raise urllib.error.HTTPError("https://api.cursor.com/v1/agents/bc-one/runs/R3", 404, "missing run", {}, None)
            return {"status": "RUNNING", "run_id": "active", "git": {}}
        self.remote.agent = unavailable
        for minute in (0, 1):
            self.restart()
            with self.advance(minute):
                self.controller.tick()
            self.assertTrue(self.record["launch_uncertain"])
            self.assertFalse(self.record["submitted"])
            self.assertNotIn("halted", self.record)
            self.assertEqual(self.controller.occupied, 4)
            self.assertNotIn("five", self.controller.tasks)
        self.remote.agent = lambda record: {"status": "RUNNING", "run_id": "R3", "git": {}}
        self.restart()
        with self.advance(2):
            self.controller.tick()
        self.assertTrue(self.record["submitted"])
        self.assertNotIn("launch_uncertain", self.record)
        self.assertNotIn("last_error", self.record)
        self.assertEqual(self.controller.occupied, 4)
        self.assertFalse(any(c[1] == "/agents" for c in self.remote.calls))
        self.assertFalse(self.posts())

    def test_failed_create_or_conflict_inspection_keeps_slot_and_durable_id(self):
        for outcome in ("timeout", "conflict"):
            with self.subTest(outcome=outcome):
                self.setUp()
                self.record["submitted"] = False
                self.record["starting_sha"] = BASE
                self.occupy_other_slots()
                def absent(record):
                    if record["agent_id"] == "bc-one":
                        raise AgentNotFound("Cursor agent endpoint returned HTTP 404")
                    return {"status": "RUNNING", "run_id": "active", "git": {}}
                self.remote.agent = absent
                def uncertain(method, path, payload=None):
                    self.remote.calls.append((method, path, payload))
                    if outcome == "timeout":
                        raise TimeoutError("creation response lost")
                    raise urllib.error.HTTPError("https://api.cursor.com/v1" + path,
                        409 if method == "POST" else 404, "unavailable", {}, None)
                self.remote.cursor = uncertain
                with self.advance(0):
                    self.controller.tick()
                self.assertEqual(self.controller.occupied, 4)
                self.assertNotIn("five", self.controller.tasks)
                self.assertIn("last_error", self.record)
                launches = [c for c in self.remote.calls if c[0] == "POST" and c[1] == "/agents"]
                self.assertEqual(len(launches), 1)
                self.assertEqual(launches[0][2]["agentId"], "bc-one")
                self.remote.agent = lambda record: {"status": "RUNNING", "run_id": "active", "git": {}}
                self.restart()
                with self.advance(1):
                    self.controller.tick()
                self.assertEqual(self.controller.occupied, 4)
                self.assertNotIn("five", self.controller.tasks)
                self.assertTrue(self.record["submitted"])
                self.assertEqual(self.record["agent_id"], "bc-one")
                self.assertEqual(len([c for c in self.remote.calls if c[0] == "POST" and c[1] == "/agents"]), 1)

    def test_agent_endpoint_absence_cannot_discard_pending_dispatch(self):
        for pending in ("acknowledged", "intent", "halted"):
            with self.subTest(pending=pending):
                self.setUp()
                self.record["submitted"] = False
                if pending == "acknowledged":
                    self.record["last_dispatched_run"] = "R3"
                elif pending == "intent":
                    self.record["intent"] = {"key": "pending", "repair": True, "previous_run": "R2", "time": "2026-11-08T00:00:00+00:00"}
                else:
                    self.record["halted"] = "Ownership mismatch"
                self.occupy_other_slots()
                def unavailable(record):
                    if record["agent_id"] == "bc-one":
                        raise AgentNotFound("Cursor agent endpoint returned HTTP 404")
                    return {"status": "RUNNING", "run_id": "active", "git": {}}
                self.remote.agent = unavailable
                for minute in (0, 1):
                    self.restart()
                    with self.advance(minute):
                        self.controller.tick()
                    self.assertEqual(self.controller.occupied, 4)
                    self.assertNotIn("five", self.controller.tasks)
                    self.assertTrue(self.record["launch_uncertain"])
                    if pending == "halted":
                        self.assertEqual(self.record["halted"], "Ownership mismatch")
                    self.assertFalse(any(c[1] == "/agents" for c in self.remote.calls))
                    self.assertFalse(self.posts())

    def test_transient_run_404_blocks_green_merge_until_exact_run_is_visible(self):
        self.record.update(last_dispatched_run="R3", last_dispatch_source_run="R2")
        original = self.remote.agent
        def unavailable(record):
            raise urllib.error.HTTPError("https://api.cursor.com/v1/agents/bc-one/runs/R3", 404, "missing run", {}, None)
        self.remote.agent = unavailable
        for minute in (0, 1):
            self.restart()
            with self.advance(minute):
                self.controller.tick()
            self.assertEqual(self.controller.occupied, 1)
            self.assertNotIn("halted", self.record)
            self.assertNotIn("completed", self.record)
            self.assertFalse(any(c[1].startswith("pulls/") for c in self.remote.calls))
        self.remote.agent = original
        self.remote.run_id = "R1"
        self.restart()
        with self.advance(2):
            self.controller.tick()
        self.assertEqual(self.controller.occupied, 1)
        self.assertNotIn("completed", self.record)
        self.assertFalse(any(c[1].startswith("pulls/") for c in self.remote.calls))
        self.remote.run_id = "R3"
        self.restart()
        with self.advance(3):
            self.controller.tick()
        self.assertIn("completed", self.record)
        self.assertFalse(self.posts())

    def test_global_control_error_is_saved_even_before_worker_observation(self):
        original = self.remote.gh
        def fail_main(path, *args, **kwargs):
            if path == "git/ref/heads/main":
                raise TimeoutError("GitHub unavailable")
            return original(path, *args, **kwargs)
        self.remote.gh = fail_main
        with self.assertRaises(TimeoutError):
            self.controller.tick()
        status = json.loads((Path(self.temp.name) / "status.json").read_text())
        self.assertEqual(status["health"], "needs_attention")
        self.assertIn("GitHub unavailable", status["tick_error"])
        self.assertNotIn("last_successful_tick", self.controller.state)

    def test_post_and_patch_publication_failure_is_local_unhealthy_and_recovers(self):
        for comment_id in (None, 99):
            with self.subTest(comment_id=comment_id):
                self.setUp()
                self.remote.run_status = "RUNNING"
                previous_success = "2026-11-07T23:00:00+00:00"
                self.controller.state["last_successful_tick"] = previous_success
                if comment_id:
                    self.controller.state["status_comment"] = comment_id
                target = "issues/comments/99" if comment_id else "issues/1/comments"
                method = "PATCH" if comment_id else "POST"
                original = self.remote.gh
                def fail_publication(path, requested_method="GET", payload=None, **kwargs):
                    if path == target and requested_method == method:
                        self.remote.calls.append((requested_method, path, payload))
                        raise RuntimeError("publication unavailable")
                    return original(path, requested_method, payload, **kwargs)
                self.remote.gh = fail_publication
                for minute in (0, 1):
                    with self.advance(minute):
                        with self.assertRaisesRegex(RuntimeError, "publication unavailable"):
                            self.controller.tick()
                        summary = json.loads((Path(self.temp.name) / "status.json").read_text())
                        self.assertEqual(summary["health"], "needs_attention")
                        self.assertEqual(summary["publication_error"], "RuntimeError: publication unavailable")
                        self.assertEqual(summary["updated"], "2026-11-08T00:0" + str(minute) + ":00+00:00")
                        self.assertEqual(self.controller.state["last_successful_tick"], previous_success)
                        self.assertEqual(len([c for c in self.remote.calls if c[0] == method and c[1] == target]), minute + 1)
                        self.restart()
                self.remote.gh = original
                with self.advance(2):
                    self.controller.tick()
                summary = json.loads((Path(self.temp.name) / "status.json").read_text())
                self.assertEqual(summary["health"], "observing")
                self.assertIsNone(summary["publication_error"])
                self.assertNotIn("publication_error", self.controller.state)
                self.assertEqual(self.controller.state["last_successful_tick"], "2026-11-08T00:02:00+00:00")
                self.assertEqual(len([c for c in self.remote.calls if c[0] == method and c[1] == target]), 3)

    def test_publication_recovery_preserves_current_task_observation_error(self):
        self.remote.agent = lambda r: (_ for _ in ()).throw(TimeoutError("Cursor unavailable"))
        original = self.remote.gh
        def fail_publication(path, method="GET", payload=None, **kwargs):
            if method == "POST" and path == "issues/1/comments":
                self.remote.calls.append((method, path, payload))
                raise RuntimeError("publication unavailable")
            return original(path, method, payload, **kwargs)
        self.remote.gh = fail_publication
        with self.assertRaisesRegex(RuntimeError, "publication unavailable"):
            self.controller.tick()
        summary = json.loads((Path(self.temp.name) / "status.json").read_text())
        self.assertIn("last_error", summary["tasks"]["one"])
        self.assertIn("publication unavailable", summary["publication_error"])
        self.assertNotIn("last_successful_tick", self.controller.state)
        self.remote.gh = original
        self.restart()
        self.controller.tick()
        summary = json.loads((Path(self.temp.name) / "status.json").read_text())
        self.assertEqual(summary["health"], "needs_attention")
        self.assertIn("last_error", summary["tasks"]["one"])
        self.assertIsNone(summary["publication_error"])
        self.assertNotIn("last_successful_tick", self.controller.state)

    def test_publication_error_does_not_mask_global_observation_exception(self):
        original = self.remote.gh
        def fail_both(path, method="GET", payload=None, **kwargs):
            if path == "git/ref/heads/main":
                raise TimeoutError("main unavailable")
            if method == "POST" and path == "issues/1/comments":
                self.remote.calls.append((method, path, payload))
                raise RuntimeError("publication unavailable")
            return original(path, method, payload, **kwargs)
        self.remote.gh = fail_both
        with self.assertRaisesRegex(TimeoutError, "main unavailable"):
            self.controller.tick()
        summary = json.loads((Path(self.temp.name) / "status.json").read_text())
        self.assertEqual(summary["tick_error"], "TimeoutError: main unavailable")
        self.assertEqual(summary["publication_error"], "RuntimeError: publication unavailable")
        self.assertEqual(summary["health"], "needs_attention")
        self.assertNotIn("last_successful_tick", self.controller.state)
        self.assertEqual(len([c for c in self.remote.calls if c[0] == "POST"]), 1)

    def test_merge_publishes_progress_on_same_tick_before_early_return(self):
        self.record["last_error"] = "Previous observation failed"
        self.controller.tick()
        status = json.loads((Path(self.temp.name) / "status.json").read_text())
        self.assertEqual(status["last_productive_progress"]["merge_sha"], NEW)
        self.assertEqual(status["last_productive_progress"]["task"], "one")
        self.assertIn("completed", status["tasks"]["one"])
        self.assertNotIn("last_error", status["tasks"]["one"])
        self.assertIn("last_successful_tick", self.controller.state)

    def test_dry_run_legacy_migration_and_recovery_do_not_write_or_send(self):
        self.failed_review()
        self.record["halted"] = LEGACY_REPAIR_HALT
        self.controller.dry = True
        self.controller.tick()
        self.assertFalse(any(c[0] != "GET" for c in self.remote.calls))
        self.assertFalse((Path(self.temp.name) / "controller.json").exists())
        self.assertFalse((Path(self.temp.name) / "status.json").exists())

    def evidence_fixture(self):
        spec = dict(SPEC, acceptance_ids=["AC-001", "AC-002"], phase_acceptance={"setup": ["AC-001"]})
        evidence = {"task_id": "one", "status": "pass", "tested_revision": HEAD,
                    "tests": [{"command": "go test ./...", "exit_code": 0}],
                    "passed_acceptance_ids": ["AC-001"], "pending_acceptance_ids": ["AC-002"],
                    "phase_cases": [{"id": "setup", "acceptance_ids": ["AC-001"], "status": "pass", "command": "test first run", "exit_code": 0}]}
        return spec, evidence

    def test_complete_phase_evidence_is_accepted(self):
        spec, evidence = self.evidence_fixture()
        self.controller.validate_evidence(spec, evidence, HEAD)

    def test_incomplete_phase_evidence_is_rejected(self):
        spec, evidence = self.evidence_fixture()
        for key in ["tested_revision", "passed_acceptance_ids", "pending_acceptance_ids", "phase_cases"]:
            broken = copy.deepcopy(evidence)
            del broken[key]
            with self.assertRaises(ValueError):
                self.controller.validate_evidence(spec, broken, HEAD)

    def test_code_changes_after_tested_revision_are_rejected(self):
        spec, evidence = self.evidence_fixture()
        evidence["tested_revision"] = BASE
        self.remote.gh = lambda *a, **k: {"status": "ahead", "behind_by": 0, "files": [{"filename": "internal/changed.go"}]}
        with self.assertRaises(ValueError):
            self.controller.validate_evidence(spec, evidence, HEAD)

    def test_report_only_commit_after_tested_code_is_allowed(self):
        spec, evidence = self.evidence_fixture()
        evidence["tested_revision"] = BASE
        self.remote.gh = lambda *a, **k: {"status": "ahead", "behind_by": 0, "files": [{"filename": "docs/build/reports/one.json"}]}
        self.controller.validate_evidence(spec, evidence, HEAD)

    def test_full_release_cannot_keep_pending_acceptance(self):
        spec, evidence = self.evidence_fixture()
        spec["full_acceptance"] = True
        with self.assertRaises(ValueError):
            self.controller.validate_evidence(spec, evidence, HEAD)

    def test_unrelated_pr_cannot_complete_assignment(self):
        self.remote.pr["head"]["ref"] = "cursor/unrelated"
        self.process()
        self.assertTrue(self.record["halted"])
        self.assertNotIn("completed", self.record)

    def test_pr_cannot_be_reused_by_another_task(self):
        self.controller.tasks["other"] = {"pr": 7}
        self.process()
        self.assertTrue(self.record["halted"])

    def test_review_for_another_assignment_is_rejected(self):
        self.remote.context["task_id"] = "other"
        self.process()
        self.assertNotIn("completed", self.record)

    def test_null_report_and_null_member_are_rejected(self):
        spec, evidence = self.evidence_fixture()
        with self.assertRaises(ValueError):
            self.controller.validate_evidence(spec, None, HEAD)
        evidence["phase_cases"] = [None]
        with self.assertRaises(ValueError):
            self.controller.validate_evidence(spec, evidence, HEAD)

    def test_unconfirmed_legacy_launch_404_reuses_its_id(self):
        self.controller.tasks.clear()
        (Path(self.temp.name) / "agents.json").write_text(json.dumps({"one": {"agent_id": "bc-existing", "starting_sha": BASE, "submitted": False}}))
        def absent(record):
            raise AgentNotFound("Cursor agent endpoint returned HTTP 404")
        self.remote.agent = absent
        self.controller.tick()
        launches = [c for c in self.remote.calls if c[1] == "/agents"]
        self.assertEqual(launches[0][2]["agentId"], "bc-existing")
        self.assertTrue(self.controller.tasks["one"]["submitted"])

    def test_halted_refused_launch_holds_no_worker_slot_on_later_ticks(self):
        self.controller.tasks.clear()
        self.controller.tasks["one"] = {"agent_id": "bc-existing", "starting_sha": BASE, "launch_refused": True,
                                        "launch_refusals": 3, "halted": "Launch refused, nothing was sent: too long"}
        def absent(record):
            raise AgentNotFound("Cursor agent endpoint returned HTTP 404")
        self.remote.agent = absent
        self.controller.tick()
        self.controller.tick()
        record = self.controller.tasks["one"]
        self.assertEqual(self.controller.occupied, 0)  # Known unsent: nothing is running to hold a slot for.
        self.assertNotIn("launch_uncertain", record)
        self.assertNotIn("last_error", record)
        self.assertEqual([c for c in self.remote.calls if c[1] == "/agents"], [])  # Still halted: no relaunch.
        record.pop("halted")  # The operator shortens the assignment and clears the halt.
        self.controller.tick()
        self.assertEqual([c for c in self.remote.calls if c[1] == "/agents"][0][2]["agentId"],
                         "bc-existing")
        self.assertNotIn("launch_refused", self.controller.tasks["one"])

    def test_malformed_verdict_alerts_and_keeps_checking(self):
        self.remote.report["verdict"] = []
        self.process()
        self.process()
        self.assertFalse(any(c[1].endswith("/rerun") for c in self.remote.calls))
        self.assertNotIn("halted", self.record)
        self.assertIn("review_hold:one:" + HEAD, self.controller.alert_conditions())

    def test_queued_rerun_does_not_consume_another_retry_or_halt(self):
        def pending(check):
            raise ReviewPending()
        self.remote.review = pending
        self.process()
        self.assertNotIn("halted", self.record)
        self.assertNotIn("infra_retried", self.record)

    def test_unchanged_head_with_edited_body_waits_for_matching_review(self):
        self.remote.pr["body"] = "New evidence"
        self.process()
        self.assertNotIn("completed", self.record)
        self.assertIn("fresh matching", self.record["waiting"])
        self.assertNotIn("infra_retried", self.record)

    def test_body_edit_during_final_refresh_prevents_merge(self):
        original, gets = self.remote.gh, []
        def gh(path, **kwargs):
            value = original(path, **kwargs)
            if path == "pulls/7":
                gets.append(path)
                if len(gets) == 2:
                    value["body"] = "Changed after initial validation"
            return value
        self.remote.gh = gh
        self.process()
        self.assertNotIn("completed", self.record)
        self.assertIn("fresh matching", self.record["waiting"])

    def test_title_edit_during_final_refresh_prevents_merge(self):
        original, gets = self.remote.gh, []
        def gh(path, **kwargs):
            value = original(path, **kwargs)
            if path == "pulls/7":
                gets.append(path)
                if len(gets) == 2:
                    value["title"] = "Changed after initial validation"
            return value
        self.remote.gh = gh
        self.process()
        self.assertNotIn("completed", self.record)
        self.assertIn("fresh matching", self.record["waiting"])

    def test_task_label_edit_during_final_refresh_prevents_merge(self):
        original, gets = self.remote.gh, []
        def gh(path, **kwargs):
            value = original(path, **kwargs)
            if path == "pulls/7":
                gets.append(path)
                if len(gets) == 2:
                    value["labels"] = [{"name": "togavsu-task:other"}]
            return value
        self.remote.gh = gh
        self.process()
        self.assertNotIn("completed", self.record)
        self.assertIn("identity changed", self.record["waiting"])

    def test_product_check_change_during_final_refresh_blocks_merge(self):
        spec = dict(SPEC, required_checks=["Core tests"])
        self.remote.check_rows["Core tests"] = check("Core tests")
        original, reads = self.remote.checks, []
        def checks(head):
            value = original(head)
            reads.append(head)
            if len(reads) == 2:
                value["Core tests"]["conclusion"] = "failure"
            return value
        self.remote.checks = checks
        self.controller.process(spec, self.record, self.remote.agent(self.record), BASE)
        self.assertNotIn("completed", self.record)
        self.assertFalse(any(c[1].endswith("/merge") for c in self.remote.calls))
        self.assertIn("Core tests", self.remote.protection["required_status_checks"]["contexts"])

    def test_product_checks_are_server_enforced_before_merge(self):
        spec = dict(SPEC, required_checks=["Core tests"])
        self.remote.check_rows["Core tests"] = check("Core tests")
        self.controller.process(spec, self.record, self.remote.agent(self.record), BASE)
        self.assertTrue(self.record["completed"])
        bindings = self.remote.protection["required_status_checks"]["checks"]
        self.assertIn({"context": "Core tests", "app_id": APP_ID}, bindings)

    def test_retarget_during_final_refresh_never_merges_or_completes(self):
        original, gets = self.remote.gh, []
        def gh(path, **kwargs):
            value = original(path, **kwargs)
            if path == "pulls/7":
                gets.append(path)
                if len(gets) == 2:
                    value["base"]["ref"] = "another-branch"
            return value
        self.remote.gh = gh
        self.process()
        self.assertNotIn("completed", self.record)
        self.assertFalse(any(c[1].endswith("/merge") for c in self.remote.calls))
        self.assertIn("retargeted", self.record["halted"])

    def test_retarget_during_merge_never_unlocks_dependencies(self):
        original=self.remote.gh
        def gh(path,method="GET",payload=None,**kwargs):
            if path=="pulls/7/merge":
                self.remote.pr["base"]["ref"]="other"
                self.remote.pr.update(merged=True,merge_commit_sha=NEW,state="closed")
                return {"merged":True,"sha":NEW}
            return original(path,method,payload,**kwargs)
        self.remote.gh=gh
        self.process()
        self.assertNotIn("completed",self.record)
        self.assertIn("outside main",self.record["halted"])

    def test_codex_lane_conflict_halts_instead_of_asking_for_a_merge(self):
        self.remote.behind = 1
        self.remote.pr["mergeable"] = False
        self.controller.lane_worker = lambda record: "codex"
        self.process()
        self.assertEqual(self.posts(), [])
        self.assertIn("cannot publish a merge", self.record["halted"])

    def test_pr_head_other_than_the_credited_head_waits(self):
        snapshot = dict(self.remote.agent(self.record), validated_head="f" * 40)
        self.assertFalse(self.controller.process(SPEC, self.record, snapshot, BASE))
        self.assertIn("not the head credited", self.record["waiting"])
        self.assertFalse(any(c[1].endswith("/merge") for c in self.remote.calls))

    def test_tag_lane_catch_up_merges_do_not_spend_the_conflict_tries(self):
        self.remote.behind = 1
        self.controller.tag_lane = lambda record: True
        self.record["sync_count"] = 3
        self.process()
        self.assertNotIn("halted", self.record)
        self.assertEqual(len(self.posts()), 1)
        self.assertEqual(self.record["sync_count"], 3)

    def test_tag_lane_behind_main_asks_cursor_to_merge_instead_of_updating_the_branch(self):
        self.remote.behind = 1
        self.controller.tag_lane = lambda record: True
        self.process()
        self.assertFalse(any(c[1].endswith("/update-branch") for c in self.remote.calls))
        self.assertEqual(len(self.posts()), 1)
        self.assertIn("Merge origin/main into your existing PR branch", self.posts()[0][2]["prompt"]["text"])
        self.process()
        self.assertEqual(len(self.posts()), 1)  # Asked once per head and target.

    def test_accepted_branch_update_without_progress_stops_after_deadline(self):
        self.remote.behind=1
        self.process()
        self.record["update_requested_at"]=(dt.datetime.now(dt.timezone.utc)-dt.timedelta(minutes=16)).isoformat()
        self.process()
        self.assertIn("did not advance",self.record["halted"])
        self.assertEqual(len([c for c in self.remote.calls if c[1].endswith("/update-branch")]),1)

    def test_merge_response_without_main_membership_does_not_complete(self):
        self.record["merge_intent"]={"head":HEAD,"base":BASE,"result_sha":NEW}
        self.remote.pr.update(merged=True,merge_commit_sha=NEW,state="closed")
        self.process()
        self.assertNotIn("completed",self.record)
        self.assertIn("dependencies remain blocked",self.record["waiting"])

    def test_accepted_merge_with_stale_pr_view_is_not_resubmitted(self):
        self.record["merge_intent"]={"head":HEAD,"base":BASE,"result_sha":NEW}
        self.process()
        self.process()
        self.assertNotIn("completed",self.record)
        self.assertFalse(any(c[1].endswith("/merge") or c[1].endswith("/update-branch") for c in self.remote.calls))

    def test_external_merge_is_not_accepted_without_controller_intent(self):
        self.remote.pr["merged"] = True
        self.remote.pr["merge_commit_sha"] = NEW
        self.process()
        self.assertNotIn("completed", self.record)
        self.assertTrue(self.record["halted"])

    def test_interrupted_run_is_repaired_instead_of_merging_old_green_head(self):
        self.remote.run_status = "ERROR"
        self.process()
        self.assertEqual(len(self.posts()), 1)
        self.assertNotIn("completed", self.record)

    def test_worker_cannot_replace_review_gate(self):
        self.remote.changed_files = lambda n: [{"filename": ".github/workflows/codex-checkpoint.yml"}]
        self.process()
        self.assertTrue(self.record["halted"])
        self.assertNotIn("completed", self.record)

    def test_worker_cannot_change_build_or_setup_instructions(self):
        for name in ("AGENTS.md", "docs/build/AGENTS.md"):
            with self.subTest(name=name):
                self.setUp()
                self.remote.changed_files = lambda n, name=name: [{"filename": name}]
                self.process()
                self.assertTrue(self.record["halted"])
                self.assertNotIn("completed", self.record)
                self.assertFalse(any(c[1].endswith("/merge") for c in self.remote.calls))

    def test_worker_cannot_change_module_scope_files(self):
        for name in ("togavsu-initial-modules-prd.md", "docs/modules/CORE-CHANGES.md", "docs/modules/quickbooks/SPEC.md"):
            with self.subTest(name):
                self.setUp()
                self.remote.changed_files = lambda n, name=name: [{"filename": name}]
                self.process()
                self.assertTrue(self.record["halted"])
                self.assertNotIn("completed", self.record)

    def test_truncated_inventory_cannot_hide_protected_file(self):
        remote = Remote()
        all_files = [{"filename": "safe/" + str(i)} for i in range(3000)]
        all_files.append({"filename": ".github/workflows/codex-checkpoint.yml"})
        def gh(path, **kwargs):
            if path == "pulls/7":
                return {"changed_files": len(all_files), "head": {"sha": HEAD}}
            page = int(path.rsplit("=", 1)[1])
            return all_files[:3000][(page-1)*100:page*100]
        remote.gh = gh
        self.remote.changed_files = remote.changed_files
        self.process()
        self.assertIn("3000-file cap", self.record["halted"])
        self.assertNotIn("completed", self.record)
        self.assertFalse(any(c[1].endswith("/merge") for c in self.remote.calls))

    def test_file_inventory_requires_complete_unique_stable_count(self):
        for count, rows, fresh_head in [(2, [{"filename": "safe"}], HEAD),
                (2, [{"filename": "safe"}]*2, HEAD),
                (1, [{"filename": "safe"}], NEW)]:
            with self.subTest(count=count, rows=rows, fresh_head=fresh_head):
                remote, reads = Remote(), []
                def gh(path, **kwargs):
                    if path == "pulls/7":
                        reads.append(path)
                        return {"changed_files": count, "head": {"sha": HEAD if len(reads)==1 else fresh_head}}
                    return rows
                remote.gh = gh
                with self.assertRaises(ValueError):
                    remote.changed_files(7)

    def test_complete_file_inventory_is_accepted(self):
        remote = Remote()
        remote.gh = lambda path: ({"changed_files": 1, "head": {"sha": HEAD}}
            if path == "pulls/7" else [{"filename": "safe"}])
        self.assertEqual(remote.changed_files(7), [{"filename": "safe"}])

    def test_renaming_control_script_also_blocks_merge(self):
        self.remote.changed_files = lambda n: [{"filename": "other.py", "previous_filename": "scripts/build_controller.py"}]
        self.process()
        self.assertTrue(self.record["halted"])

    def test_cursor_files_block_merge(self):
        for filename in (".cursor/rules/togavsu.mdc", ".cursor/other.mdc"):
            for field in ("filename", "previous_filename"):
                with self.subTest(filename=filename, field=field):
                    self.setUp()
                    self.remote.changed_files = lambda n: [{"filename": "other.mdc", field: filename}]
                    self.process()
                    self.assertIn("protected control-plane file", self.record["halted"])
                    self.assertNotIn("completed", self.record)
                    self.assertFalse(any(c[1].endswith("/merge") for c in self.remote.calls))

    def test_missing_required_ci_is_sent_back_after_grace(self):
        spec = dict(SPEC, required_checks=["Core tests"])
        self.record["check_wait"] = {"head": HEAD, "since": (dt.datetime.now(dt.timezone.utc) - dt.timedelta(minutes=16)).isoformat()}
        self.controller.process(spec, self.record, self.remote.agent(self.record), BASE)
        self.assertEqual(len(self.posts()), 1)

    def test_running_ci_is_never_halted_for_time(self):
        self.remote.check_rows["Codex checkpoint"]["status"] = "in_progress"
        self.record["check_wait"] = {"head": HEAD, "since": (dt.datetime.now(dt.timezone.utc) - dt.timedelta(hours=6)).isoformat()}
        self.process()
        self.assertNotIn("halted", self.record)
        self.assertIn("Checks pending", self.record["waiting"])

    def test_required_ci_that_never_reports_halts(self):
        spec = dict(SPEC, required_checks=["Core tests"])
        self.remote.check_rows["Codex checkpoint"]["status"] = "in_progress"
        self.record["check_wait"] = {"head": HEAD, "since": (dt.datetime.now(dt.timezone.utc) - dt.timedelta(minutes=91)).isoformat()}
        self.controller.process(spec, self.record, self.remote.agent(self.record), BASE)
        self.assertIn("missing for 90 minutes", self.record["halted"])

    def test_missing_phase_report_is_a_bounded_correction(self):
        spec = dict(SPEC, report_path="docs/build/reports/one.json")
        self.controller.process(spec, self.record, self.remote.agent(self.record), BASE)
        self.assertEqual(len(self.posts()), 1)
        self.assertNotIn("completed", self.record)


    def test_cancelled_event_alerts_after_deadline_and_still_accepts_replacement(self):
        def review(check):
            raise ReviewSuperseded("Cancelled checkpoint; await the replacement review event")
        original_review = self.remote.review
        self.remote.review = review
        self.remote.check_rows["Codex checkpoint"]["conclusion"] = "cancelled"
        self.process()
        self.assertIn("replacement", self.record["waiting"])
        self.assertNotIn("infra_retried", self.record)
        self.assertFalse(any(c[1].endswith("/rerun") for c in self.remote.calls))
        self.record["evidence_wait"]["since"] = (dt.datetime.now(dt.timezone.utc) - dt.timedelta(minutes=91)).isoformat()
        self.process()
        self.assertNotIn("halted", self.record)
        self.assertIn("90 minutes", self.record["review_hold"]["reason"])
        self.assertFalse(self.posts())
        self.remote.review = original_review
        self.remote.check_rows["Codex checkpoint"]["conclusion"] = "success"
        self.process()
        self.assertTrue(self.record["completed"])

    def test_each_title_edit_restarts_the_review_wait(self):
        self.controller.wait_for_review(self.record, dict(self.remote.pr, title="First"), "Title changed")
        self.record["evidence_wait"]["since"] = (dt.datetime.now(dt.timezone.utc) - dt.timedelta(minutes=80)).isoformat()
        self.controller.wait_for_review(self.record, dict(self.remote.pr, title="Second"), "Title changed")
        self.assertNotIn("halted", self.record)
        self.assertLess((dt.datetime.now(dt.timezone.utc)
                         - dt.datetime.fromisoformat(self.record["evidence_wait"]["since"])).total_seconds(), 60)


class FakeMailer:
    def __init__(self):
        self.sent, self.fail = [], False

    def send(self, to, subject, body):
        if self.fail:
            raise OSError("mail server unreachable")
        self.sent.append((to, subject, body))


THREADS_405 = "gh: All comments must be resolved. (HTTP 405)\n"


class StallAlertTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.remote = FakeRemote()
        self.mailer = FakeMailer()
        self.plan = {"tasks": [SPEC], "max_repairs": 1, "max_implementation_agents": 4, "alert_email": "lead@example.com",
                     "active_run_timeout_seconds": 18900}
        self.controller = Controller(self.remote, self.plan, self.temp.name, mailer=self.mailer)
        self.record = {"agent_id": "bc-one", "expected_branch": "cursor/one", "submitted": True, "pr": 7, "repair_count": 0}
        self.controller.tasks["one"] = self.record

    def at(self, minutes):
        return patch("build_controller.now", return_value=(dt.datetime(2026, 11, 8,
            tzinfo=dt.timezone.utc) + dt.timedelta(minutes=minutes)).isoformat())

    def tick(self, minutes):
        with self.at(minutes):
            self.controller.tick()

    def merges(self):
        return [c for c in self.remote.calls if c[1] == "pulls/7/merge"]

    def posts(self):
        return [c for c in self.remote.calls if c[0] == "POST" and c[1].endswith("/runs")]

    def stage_comments(self):
        return [c for c in self.remote.calls if c[0] == "POST" and c[1] == "issues/1/comments"
                and c[2]["body"].startswith("Stage report: ")]

    def test_merged_stage_task_reports_once_by_issue_and_email(self):
        self.plan["tasks"] = [dict(SPEC, stage_report=True)]
        self.record["completed"] = {"pr": 7, "merge_sha": BASE, "head": HEAD, "report": "pr"}
        self.remote.pr["body"] = "Intro\n\n## Stage report\nmodule-core merged; AC-002 passed.\n\n## Proposed CI change\nnone"
        self.controller.stage_reports()
        self.controller.stage_reports()
        self.assertEqual(len(self.mailer.sent), 1)
        to, subject, body = self.mailer.sent[0]
        self.assertEqual(to, "lead@example.com")
        self.assertIn("one", subject)
        self.assertIn("module-core merged; AC-002 passed.", body)
        self.assertNotIn("Proposed CI change", body)
        self.assertEqual(len(self.stage_comments()), 1)

    def test_task_without_stage_report_or_unmerged_sends_nothing(self):
        self.record["completed"] = {"pr": 7, "merge_sha": BASE, "head": HEAD, "report": "pr"}
        self.controller.stage_reports()
        self.plan["tasks"] = [dict(SPEC, stage_report=True)]
        self.record.pop("completed")
        self.controller.stage_reports()
        self.assertFalse(self.mailer.sent)
        self.assertFalse(self.stage_comments())

    def test_failed_stage_email_is_retried_without_reposting(self):
        self.plan["tasks"] = [dict(SPEC, stage_report=True)]
        self.record["completed"] = {"pr": 7, "merge_sha": BASE, "head": HEAD, "report": "pr"}
        self.mailer.fail = True
        self.controller.stage_reports()
        self.assertIn("stage_report_failure", self.record)
        self.controller.stage_reports()
        self.mailer.fail = False
        self.record["stage_report_failure"]["time"] = (dt.datetime.now(dt.timezone.utc) - dt.timedelta(hours=1)).isoformat()
        self.controller.stage_reports()
        self.assertEqual(len(self.mailer.sent), 1)
        self.assertIn("no Stage report section", self.mailer.sent[0][2])
        self.assertEqual(len(self.stage_comments()), 1)
        self.assertNotIn("stage_report_failure", self.record)

    def test_dry_run_sends_no_stage_report(self):
        self.controller.dry = True
        self.plan["tasks"] = [dict(SPEC, stage_report=True)]
        self.record["completed"] = {"pr": 7, "merge_sha": BASE, "head": HEAD, "report": "pr"}
        self.controller.stage_reports()
        self.assertFalse(self.mailer.sent)
        self.assertFalse(self.stage_comments())

    def test_merge_refused_on_two_cycles_is_held_and_emailed_once(self):
        self.remote.fail_merge = THREADS_405
        self.remote.pr["mergeable_state"] = "blocked"
        self.tick(0)
        self.assertEqual(len(self.merges()), 1)
        self.assertNotIn("last_error", self.record)
        self.assertNotIn("stalled", self.record)
        self.assertFalse(self.mailer.sent)
        self.tick(3)
        self.assertEqual(len(self.merges()), 2)
        self.assertEqual(self.record["stalled"]["kind"], "merge_blocked")
        self.assertEqual(len(self.mailer.sent), 1)
        to, subject, body = self.mailer.sent[0]
        self.assertEqual(to, "lead@example.com")
        self.assertIn("one", subject)
        self.assertIn("All comments must be resolved", body)
        self.assertIn("https://github.com/CharitonMedia/togavsu/pull/7", body)
        for minutes in (6, 9, 60):
            self.tick(minutes)
        self.assertEqual(len(self.merges()), 2)  # Held: no further merge attempts.
        self.assertEqual(len(self.mailer.sent), 1)  # One email per condition.
        self.assertNotIn("completed", self.record)

    def test_held_merge_retries_once_github_reports_a_new_state_and_merges(self):
        self.remote.fail_merge = THREADS_405
        self.remote.pr["mergeable_state"] = "blocked"
        self.tick(0)
        self.tick(3)
        self.remote.fail_merge = False
        self.remote.pr["mergeable_state"] = "clean"
        self.tick(6)
        self.assertEqual(len(self.merges()), 3)
        self.assertEqual(self.record["completed"]["merge_sha"], NEW)
        self.assertNotIn("merge_blocked", self.record)
        self.assertNotIn("stalled", self.record)

    def test_held_merge_retries_once_per_pull_request_change(self):
        self.remote.fail_merge = THREADS_405
        self.remote.pr["mergeable_state"] = "blocked"
        self.remote.pr["updated_at"] = "2026-11-08T00:00:00Z"
        self.tick(0)
        self.tick(3)
        self.remote.pr["mergeable_state"] = "clean"  # GitHub shows clean but still refuses the merge.
        for minutes in (6, 9, 12, 15):
            self.tick(minutes)
        self.assertEqual(len(self.merges()), 3)  # Exactly one retry for the changed state.
        self.assertTrue(self.record["merge_blocked"]["held"])
        self.assertEqual(len(self.mailer.sent), 2)  # Held again after the retry: a second email.
        self.remote.pr["updated_at"] = "2026-11-08T00:20:00Z"
        for minutes in (18, 21, 24):
            self.tick(minutes)
        self.assertEqual(len(self.merges()), 4)
        self.assertEqual(len(self.mailer.sent), 3)

    def test_new_head_clears_held_merge(self):
        self.remote.fail_merge = THREADS_405
        self.tick(0)
        self.tick(3)
        self.assertTrue(self.record["merge_blocked"]["held"])
        self.remote.fail_merge = False
        self.remote.pr["head"]["sha"] = NEW
        self.remote.context["head"] = NEW
        self.remote.report["reviewed_head"] = NEW
        for row in self.remote.check_rows.values():
            row["head_sha"] = NEW
        with self.at(6):
            self.controller.process(SPEC, self.record, self.remote.agent(self.record), BASE)
        self.assertNotIn("merge_blocked", self.record)
        self.assertNotEqual(self.record.get("stalled", {}).get("kind"), "merge_blocked")

    def test_unrecognised_merge_error_still_raises(self):
        self.remote.fail_merge = True
        with self.assertRaises(RuntimeError):
            self.controller.process(SPEC, self.record, self.remote.agent(self.record), BASE)
        self.assertNotIn("merge_blocked", self.record)

    def test_same_failure_twice_stops_after_one_correction_and_emails(self):
        self.remote.run_status = "ERROR"
        self.tick(0)
        self.assertEqual(len(self.posts()), 1)
        self.remote.run_id = self.record["last_dispatched_run"]
        self.remote.run_status = "ERROR"
        for minutes in (30, 33, 36):
            self.tick(minutes)
        self.assertEqual(len(self.posts()), 1)
        self.assertEqual(self.record["stalled"]["kind"], "no_progress")
        self.assertEqual(len(self.mailer.sent), 1)
        self.assertIn("No more agent runs for this problem", self.mailer.sent[0][2])

    def test_resume_gives_a_stalled_problem_one_more_attempt(self):
        self.remote.run_status = "ERROR"
        self.tick(0)
        self.remote.run_id = self.record["last_dispatched_run"]
        self.tick(30)
        self.assertEqual(self.record["stalled"]["kind"], "no_progress")
        with self.at(40):
            self.controller.resume("one", "Integration lead")
        self.assertNotIn("stalled", self.record)
        self.assertEqual(self.controller.state["operator_resumes"][0]["operator"], "Integration lead")
        self.tick(45)
        self.assertEqual(len(self.posts()), 2)
        with self.assertRaises(ValueError):
            self.controller.resume("one", "Integration lead")  # Not stalled any more.

    def test_resume_resets_every_exhausted_finding_of_a_multi_finding_stall(self):
        self.remote.report.update(verdict="fail", findings=[{"detail": "defect A"}, {"detail": "defect B"}])
        self.remote.check_rows["Codex checkpoint"]["conclusion"] = "failure"
        with self.at(0):
            self.controller.process(SPEC, self.record, self.remote.agent(self.record), BASE)
        self.assertEqual(len(self.posts()), 1)
        self.remote.run_id = self.record["last_dispatched_run"]
        with self.at(30):
            self.controller.process(SPEC, self.record, self.remote.agent(self.record), BASE)
        self.assertEqual(self.record["stalled"]["kind"], "no_progress")
        with self.at(40):
            self.controller.resume("one", "Integration lead")
        with self.at(45):
            self.controller.process(SPEC, self.record, self.remote.agent(self.record), BASE)
        self.assertEqual(len(self.posts()), 2)
        self.assertNotIn("stalled", self.record)

    def test_test_alert_honours_dry_run(self):
        plan_path = Path(self.temp.name) / "plan.json"
        plan_path.write_text(json.dumps(self.plan))
        argv = ["build_controller.py", "--plan", str(plan_path), "--state", str(Path(self.temp.name) / "state"),
                "--dry-run", "--test-alert"]
        with patch.object(sys, "argv", argv), patch("build_controller.Mailer.send") as send:
            build_controller.main()
        send.assert_not_called()

    def test_operator_note_leads_every_later_fix_pass_until_cleared(self):
        with self.at(0):
            self.controller.note("one", "Integration lead", "Fix the ledger seal")
        self.assertEqual(self.record["operator_notes"][0]["operator"], "Integration lead")
        self.remote.run_status = "ERROR"
        self.tick(5)
        text = self.posts()[0][2]["prompt"]["text"]
        self.assertTrue(text.startswith("Integration lead instructions"))
        self.assertIn("- Fix the ledger seal", text)
        with self.at(10):
            self.controller.clear_notes("one", "Integration lead")
        self.assertNotIn("operator_notes", self.record)
        with self.assertRaises(ValueError):
            self.controller.clear_notes("one", "Integration lead")

    def test_operator_note_needs_operator_text_and_an_open_task(self):
        for operator, text in (("", "x"), ("Integration lead", " "), ("Integration lead", "x" * 4001)):
            with self.assertRaises(ValueError):
                self.controller.note("one", operator, text)
        self.record["completed"] = True
        with self.assertRaises(ValueError):
            self.controller.note("one", "Integration lead", "x")
        self.assertNotIn("operator_notes", self.record)

    def test_operator_note_changes_no_budget_or_halt(self):
        self.record["halted"] = "Delivery outcome uncertain; no automatic replay"
        self.controller.note("one", "Integration lead", "Fix the ledger seal")
        self.assertIn("halted", self.record)
        self.assertNotIn("stalled", self.record)
        self.assertEqual(self.record.get("correction_volume", 0), 0)

    def test_operator_note_cli_requires_an_operator(self):
        plan_path = Path(self.temp.name) / "plan.json"
        plan_path.write_text(json.dumps(self.plan))
        argv = ["build_controller.py", "--plan", str(plan_path), "--state", str(Path(self.temp.name) / "state"),
                "--note", "one", "x"]
        with patch.object(sys, "argv", argv), self.assertRaises(SystemExit):
            build_controller.main()

    def test_operator_note_cli_passes_task_operator_and_text_in_order(self):
        plan_path = Path(self.temp.name) / "plan.json"
        plan_path.write_text(json.dumps(self.plan))
        argv = ["build_controller.py", "--plan", str(plan_path), "--state", str(Path(self.temp.name) / "state"),
                "--note", "one", "Fix the ledger exposure", "--operator", "Integration lead"]
        with patch.object(sys, "argv", argv), patch.object(build_controller.Controller, "note") as note:
            build_controller.main()
        note.assert_called_once_with("one", "Integration lead", "Fix the ledger exposure", public=False)

    def test_resume_never_clears_a_halt(self):
        self.record["halted"] = "Delivery outcome uncertain; no automatic replay"
        with self.assertRaises(ValueError):
            self.controller.resume("one", "Integration lead")
        self.assertIn("halted", self.record)

    def test_halt_is_emailed_once_and_again_only_after_it_clears(self):
        self.record["halted"] = "PR is already assigned to another task"
        self.tick(0)
        self.tick(3)
        self.assertEqual(len(self.mailer.sent), 1)
        self.assertIn("PR is already assigned to another task", self.mailer.sent[0][2])
        self.record.pop("halted")
        self.remote.run_status = "RUNNING"
        self.tick(6)
        self.record["halted"] = "PR is already assigned to another task"
        self.tick(9)
        self.assertEqual(len(self.mailer.sent), 2)

    def test_repeating_control_error_alerts_after_three_ticks(self):
        self.remote.checks = lambda head: (_ for _ in ()).throw(RuntimeError("gh: Server Error (HTTP 502)"))
        self.tick(0)
        self.tick(3)
        self.assertFalse(self.mailer.sent)
        self.tick(6)
        self.assertEqual(len(self.mailer.sent), 1)
        self.assertIn("Same control error on 3 ticks", self.mailer.sent[0][2])

    def test_no_progress_for_an_hour_alerts_but_active_runs_do_not(self):
        self.remote.run_status = "RUNNING"
        for minutes in (0, 30, 61, 90):
            self.tick(minutes)
        self.assertFalse(self.mailer.sent)
        def pending(check):
            raise ReviewPending("queued")
        self.remote.review = pending  # Waits on the review workflow, with no deadline of its own.
        self.remote.run_status = "FINISHED"
        self.tick(100)
        self.tick(130)
        self.assertFalse(self.mailer.sent)
        self.tick(161)
        self.assertEqual(len(self.mailer.sent), 1)
        self.assertIn("No progress for 61 minutes", self.mailer.sent[0][2])

    def test_check_still_running_emails_after_an_hour_and_never_halts(self):
        self.remote.check_rows["Codex checkpoint"]["status"] = "in_progress"
        self.remote.run_status = "FINISHED"
        for minutes in (0, 30):
            self.tick(minutes)
        self.assertFalse(self.mailer.sent)
        self.tick(61)
        self.assertEqual(len(self.mailer.sent), 1)
        self.assertIn("No progress for 61 minutes", self.mailer.sent[0][2])
        self.tick(400)
        self.assertNotIn("halted", self.record)
        self.assertIn("Checks pending", self.record["waiting"])

    def test_failed_alert_email_never_breaks_the_tick_and_retries_later(self):
        self.mailer.fail = True
        self.record["halted"] = "PR is already assigned to another task"
        self.tick(0)
        self.assertIn("mail server unreachable", self.controller.state["alert_failure"]["error"])
        self.assertEqual(self.controller.state["health"], "needs_attention")
        self.mailer.fail = False
        self.tick(5)
        self.assertFalse(self.mailer.sent)  # Waits before trying the mail server again.
        self.tick(16)
        self.assertEqual(len(self.mailer.sent), 1)
        self.assertNotIn("alert_failure", self.controller.state)

    def test_no_alert_email_configured_sends_nothing(self):
        self.plan.pop("alert_email")
        self.record["halted"] = "PR is already assigned to another task"
        with patch.dict(os.environ, {"TOGAVSU_ALERT_EMAIL": ""}):
            self.tick(0)
        self.assertFalse(self.mailer.sent)
        self.assertNotIn("alerts_sent", self.controller.state)

    def test_alert_uses_environment_when_plan_address_is_empty_or_missing(self):
        self.record["halted"] = "PR is already assigned to another task"
        for plan_address in ("", None):
            with self.subTest(plan_address=plan_address):
                if plan_address is None:
                    self.plan.pop("alert_email", None)
                else:
                    self.plan["alert_email"] = plan_address
                self.controller.state.pop("alerts_sent", None)
                self.mailer.sent.clear()
                with patch.dict(os.environ, {"TOGAVSU_ALERT_EMAIL": "build@example.com"}):
                    self.tick(0)
                self.assertEqual(len(self.mailer.sent), 1)
                self.assertEqual(self.mailer.sent[0][0], "build@example.com")

    def test_plan_alert_address_takes_precedence_over_environment(self):
        self.record["halted"] = "PR is already assigned to another task"
        with patch.dict(os.environ, {"TOGAVSU_ALERT_EMAIL": "build@example.com"}):
            self.tick(0)
        self.assertEqual(len(self.mailer.sent), 1)
        self.assertEqual(self.mailer.sent[0][0], "lead@example.com")

    def test_stage_report_uses_environment_when_plan_address_is_empty(self):
        self.plan["alert_email"] = ""
        self.plan["tasks"] = [dict(SPEC, stage_report=True)]
        self.record["completed"] = {"pr": 7, "merge_sha": BASE, "head": HEAD, "report": "pr"}
        self.remote.pr["body"] = "## Stage report\nThe stage is complete."
        with patch.dict(os.environ, {"TOGAVSU_ALERT_EMAIL": "build@example.com"}):
            self.controller.stage_reports()
        self.assertEqual(len(self.mailer.sent), 1)
        self.assertEqual(self.mailer.sent[0][0], "build@example.com")
        self.assertIn("stage_report_sent", self.record)

    def test_dry_run_sends_no_alert(self):
        self.record["halted"] = "PR is already assigned to another task"
        self.controller.dry = True
        self.tick(0)
        self.assertFalse(self.mailer.sent)

    def test_pinned_plans_alert_from_environment_and_stop_on_second_repeat(self):
        for name in ("controller-plan.json", "batch2-plan.json"):
            with self.subTest(plan=name):
                plan = json.loads((Path(__file__).resolve().parents[1] / "docs/build" / name).read_text())
                self.assertEqual(plan["alert_email"], "")
                with patch.dict(os.environ, {"TOGAVSU_ALERT_EMAIL": "build@example.com"}):
                    self.assertEqual(build_controller.alert_email(plan), "build@example.com")
                self.assertEqual(plan["max_repairs"], 1)
                self.assertGreaterEqual(plan["active_run_timeout_seconds"], 300 * 60)


class ControllerEnvironmentTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.plan = self.root / "plan.json"
        self.state = self.root / "state"
        self.remote = FakeRemote()
        self.mailer = FakeMailer()

    def run_controller(self, plan_address="", env_address="", dry=False):
        self.plan.write_text(json.dumps({"tasks": [SPEC], "max_repairs": 1,
            "max_implementation_agents": 4, "alert_email": plan_address}))
        args = ["build_controller.py", "--plan", str(self.plan), "--state", str(self.state)]
        if dry:
            args.append("--dry-run")
        original_gh = self.remote.gh
        # The existing dispatch tests model an approved assignment; no real repository access.
        registry = {"version": 1, "contracts": {},
                    "task_digests": {"one": build_controller.hashlib.sha256(
                        json.dumps(SPEC, sort_keys=True, separators=(",", ":"), ensure_ascii=False).encode()).hexdigest()},
                    "task_contracts": {"one": {"criteria": ["AC-001"]}}}
        def approved_gh(path, *args, **kwargs):
            if path == "contents/docs/build/acceptance-locks.json?ref=main":
                return {"content": base64.b64encode(json.dumps(registry).encode()).decode()}
            return original_gh(path, *args, **kwargs)
        with patch.object(sys, "argv", args), patch.dict(os.environ, {"TOGAVSU_ALERT_EMAIL": env_address}), \
                patch.object(self.remote, "gh", side_effect=approved_gh), \
                patch("build_controller.select_remote", return_value=self.remote) as select, \
                patch("build_controller.Mailer", return_value=self.mailer), \
                patch("sys.stdout", new_callable=io.StringIO) as output:
            build_controller.main()
        select.assert_called_once()
        return output.getvalue()

    def test_real_run_without_alert_address_stops_before_any_state_change(self):
        for existing in (False, True):
            with self.subTest(existing_state=existing):
                self.state = self.root / ("existing-state" if existing else "fresh-state")
                if existing:
                    self.state.mkdir()
                    (self.state / "controller.json").write_text('{"tasks": {}, "events": [], "tick": 17}')
                    (self.state / "controller.lock").write_text("existing lock")
                before = {p.name: p.read_bytes() for p in self.state.iterdir()} if existing else None
                self.plan.write_text(json.dumps({"tasks": [SPEC], "alert_email": ""}))
                args = ["build_controller.py", "--plan", str(self.plan), "--state", str(self.state)]
                with patch.object(sys, "argv", args), patch.dict(os.environ, {"TOGAVSU_ALERT_EMAIL": ""}), \
                        patch("build_controller.select_remote") as select, \
                        patch("build_controller.Controller") as controller, \
                        self.assertRaisesRegex(SystemExit, "alert_email.*TOGAVSU_ALERT_EMAIL"):
                    build_controller.main()
                select.assert_not_called()
                controller.assert_not_called()
                if existing:
                    self.assertEqual({p.name: p.read_bytes() for p in self.state.iterdir()}, before)
                else:
                    self.assertFalse(self.state.exists())

    def test_real_run_with_plan_alert_address_alone_dispatches(self):
        self.run_controller(plan_address="lead@example.com")
        self.assertEqual(len([c for c in self.remote.calls if c[:2] == ("POST", "/agents")]), 1)
        self.assertEqual(json.loads((self.state / "controller.json").read_text())["tick"], 1)

    def test_real_run_with_env_alert_address_alone_dispatches(self):
        self.run_controller(env_address="build@example.com")
        self.assertEqual(len([c for c in self.remote.calls if c[:2] == ("POST", "/agents")]), 1)
        self.assertEqual(json.loads((self.state / "controller.json").read_text())["tick"], 1)

    def test_dry_run_without_alert_address_works(self):
        output = self.run_controller(dry=True)
        self.assertIn("WOULD launch one", output)
        self.assertFalse([c for c in self.remote.calls if c[0] in {"POST", "PATCH", "PUT", "DELETE"}])
        self.assertFalse((self.state / "controller.json").exists())
        self.assertFalse(self.mailer.sent)

    def test_entrypoint_reads_selected_env_file_and_preserves_process_values(self):
        entrypoint = Path(__file__).resolve().parents[1] / "deploy/controller/run_controller.py"
        run_entrypoint = runpy.run_path
        home = Path("/controller-home")
        contents = 'CURSOR_API_KEY="file-key"\nexport TOGAVSU_ALERT_EMAIL="file@example.com"\nUNRELATED=unused\n'
        cases = (
            ({}, home / ".env", "file-key", "file@example.com"),
            ({"TOGAVSU_CONTROLLER_ENV": "/controller-config"}, Path("/controller-config"), "file-key", "file@example.com"),
            ({"CURSOR_API_KEY": "process-key"}, home / ".env", "process-key", "file@example.com"),
            ({"TOGAVSU_ALERT_EMAIL": "process@example.com"}, home / ".env", "file-key", "process@example.com"),
        )
        for environment, env_path, key, address in cases:
            with self.subTest(environment=environment), patch.dict(os.environ, environment, clear=True), \
                    patch.object(sys, "argv", [str(entrypoint)]), patch("pathlib.Path.home", return_value=home), \
                    patch("pathlib.Path.exists", lambda path: path == env_path), \
                    patch("pathlib.Path.read_text", return_value=contents) as read_env, \
                    patch("runpy.run_path") as launch:
                run_entrypoint(str(entrypoint), run_name="__main__")
                self.assertEqual(os.environ["CURSOR_API_KEY"], key)
                self.assertEqual(os.environ["TOGAVSU_ALERT_EMAIL"], address)
                self.assertNotIn("UNRELATED", os.environ)
                read_env.assert_called_once_with()
                launch.assert_called_once_with(str(entrypoint.with_name("build_controller.py")), run_name="__main__")

    def test_test_alert_uses_environment_and_refuses_a_missing_address(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            plan = root / "plan.json"
            plan.write_text(json.dumps({"tasks": [], "alert_email": ""}))
            args = ["build_controller.py", "--plan", str(plan), "--state", str(root / "state"), "--test-alert"]
            mailer = FakeMailer()
            with patch.object(sys, "argv", args), patch.dict(os.environ, {"TOGAVSU_ALERT_EMAIL": "build@example.com"}), \
                    patch("build_controller.select_remote", return_value=FakeRemote()), \
                    patch("build_controller.Mailer", return_value=mailer):
                build_controller.main()
                self.assertEqual(len(mailer.sent), 1)
                self.assertEqual(mailer.sent[0][0], "build@example.com")
                mailer.sent.clear()
                with patch.object(sys, "argv", args + ["--dry-run"]), patch("sys.stdout", new_callable=io.StringIO) as output:
                    build_controller.main()
                    self.assertIn("WOULD email a test alert to build@example.com", output.getvalue())
                self.assertFalse(mailer.sent)
                for flags in ([], ["--dry-run"]):
                    with self.subTest(flags=flags), patch.object(sys, "argv", args + flags), \
                            patch.dict(os.environ, {"TOGAVSU_ALERT_EMAIL": ""}), \
                            self.assertRaisesRegex(SystemExit, "alert_email.*TOGAVSU_ALERT_EMAIL"):
                        build_controller.main()
                self.assertFalse(mailer.sent)


class ReviewDataTests(unittest.TestCase):
    def test_agent_lifecycle_without_run_never_proves_completion(self):
        for status in (None, "IDLE", "ARCHIVED", "FINISHED", "ERROR", "CANCELLED", "EXPIRED", [], {}):
            for latest in ({}, {"latestRunId": None}, {"latestRunId": ""}):
                with self.subTest(status=status, latest=latest):
                    remote = Remote()
                    reads = []
                    def cursor(method, path):
                        reads.append(path)
                        return {"id": "bc-one", "status": status, **latest}
                    remote.cursor = cursor
                    with self.assertRaises(ObservationError):
                        remote.agent({"agent_id": "bc-one"})
                    self.assertEqual(reads, ["/agents/bc-one"])
        remote.cursor = lambda *args: {"id": "bc-one", "status": "ACTIVE"}
        snapshot = remote.agent({"agent_id": "bc-one"})
        self.assertEqual(snapshot["status"], "ACTIVE")
        self.assertIsNone(snapshot["run_id"])

    def test_malformed_agent_identity_or_latest_run_is_not_an_observation(self):
        agents = [None, [], {}, {"id": "bc-other", "status": "ACTIVE"}] + [
            {"id": "bc-one", "status": "ACTIVE", "latestRunId": value} for value in (True, 7, [], {}, " ")]
        for agent in agents:
            with self.subTest(agent=agent):
                remote = Remote()
                remote.cursor = lambda *args: agent
                with self.assertRaises(ObservationError):
                    remote.agent({"agent_id": "bc-one"})

    def test_run_identity_and_status_are_validated_without_agent_fallback(self):
        valid = {"id": "R3", "agentId": "bc-one", "status": "FINISHED"}
        invalid = [None, [], {}, {"agentId": "bc-one", "status": "FINISHED"},
                   {"id": "R3", "status": "FINISHED"}, {"id": "R3", "agentId": "bc-one"},
                   dict(valid, id="R1"), dict(valid, agentId="bc-other")] + [
                   dict(valid, status=status) for status in (None, "", "UNKNOWN", "ACTIVE", "IDLE", "STOPPED", 0, True, [], {})]
        for run in invalid:
            with self.subTest(run=run):
                remote = Remote()
                remote.cursor = lambda method, path: run if "/runs/" in path else {
                    "id": "bc-one", "latestRunId": "R3", "status": "ACTIVE"}
                with self.assertRaises(ObservationError):
                    remote.agent({"agent_id": "bc-one"})
        for status in ("CREATING", "RUNNING", "WAITING_FOR_BACKGROUND_WORK", "FINISHED", "ERROR", "CANCELLED", "EXPIRED"):
            with self.subTest(valid_status=status):
                remote.cursor = lambda method, path: dict(valid, status=status) if "/runs/" in path else {
                    "id": "bc-one", "latestRunId": "R3", "status": "IDLE"}
                snapshot = remote.agent({"agent_id": "bc-one"})
                self.assertEqual(snapshot["status"], status)
                self.assertEqual(snapshot["run_id"], "R3")

    def test_only_agent_endpoint_404_establishes_agent_absence(self):
        for endpoint, code in (("agent", 404), ("run", 404), ("agent", 403), ("run", 503)):
            with self.subTest(endpoint=endpoint, code=code):
                remote = Remote()
                calls = []
                def cursor(method, path, body=None):
                    calls.append(path)
                    if endpoint == "agent" or path.endswith("/runs/R3"):
                        raise urllib.error.HTTPError("https://api.cursor.com/v1" + path, code, "unavailable", {}, None)
                    return {"id": "bc-one", "latestRunId": "R3", "status": "RUNNING"}
                remote.cursor = cursor
                expected = AgentNotFound if endpoint == "agent" and code == 404 else urllib.error.HTTPError
                with self.assertRaises(expected):
                    remote.agent({"agent_id": "bc-one"})
                self.assertEqual(calls, ["/agents/bc-one"] + (["/agents/bc-one/runs/R3"] if endpoint == "run" else []))

    def test_state_durability_orders_file_sync_replace_then_directory_sync(self):
        events = []
        sync, replace = os.fsync, os.replace
        def fsync(fd):
            events.append("directory-sync" if stat.S_ISDIR(os.fstat(fd).st_mode) else "file-sync")
            sync(fd)
        def rename(a,b):
            events.append("replace")
            replace(a,b)
        with tempfile.TemporaryDirectory() as folder:
            target = Path(folder) / "state.json"
            with patch("build_controller.os.fsync",side_effect=fsync), patch("build_controller.os.replace",side_effect=rename):
                atomic(target,{"agent_id":"durable"})
            self.assertEqual(json.loads(target.read_text())["agent_id"],"durable")
        self.assertEqual(events,["file-sync","replace","directory-sync"])
    def test_non_string_verdict_types_are_rejected(self):
        r = FakeRemote()
        for value in [[], {}]:
            report = dict(r.report, verdict=value)
            with self.assertRaises(ValueError):
                validate_review(report, r.context, r.pr, BASE)

    def test_cancelled_review_does_not_fetch_artifacts_or_replay_the_old_event(self):
        remote, fetched = Remote(), []
        def gh(path, **kwargs):
            fetched.append(path)
            if path == "actions/jobs/456":
                return {"id": 456, "run_id": 123,
                    "check_run_url": "https://api.github.com/repos/CharitonMedia/togavsu/check-runs/1",
                    "head_sha": HEAD, "name": "Codex checkpoint", "status": "completed", "conclusion": "cancelled"}
            if path == "actions/runs/123":
                return {"path": ".github/workflows/codex-checkpoint.yml", "event": "pull_request",
                    "head_sha": HEAD, "status": "completed", "conclusion": "cancelled", "run_attempt": 1}
            raise AssertionError("Cancelled event must not be replayed or read for artifacts: " + path)
        remote.gh = gh
        with self.assertRaises(ReviewSuperseded):
            remote.review(check("Codex checkpoint", conclusion="cancelled"))
        self.assertFalse(any("artifacts" in path or "rerun" in path for path in fetched))

    def review_on(self, runner, conclusion="success", validated=False, artifacts_available=True, runner_id=None):
        r = FakeRemote()
        if conclusion == "failure":
            r.report.update(verdict="fail", findings=[{"detail": "concrete defect"}])
        if validated:
            r.context["validated_verdict"] = r.report["verdict"]
        output = io.BytesIO()
        with zipfile.ZipFile(output, "w") as archive:
            archive.writestr("review-result.json", json.dumps(r.report))
            archive.writestr("review-context.json", json.dumps(r.context))
        remote, fetched = Remote(), []
        def gh(path, **kwargs):
            fetched.append(path)
            if path == "actions/jobs/456":
                return {"id":456,"run_id":123,"check_run_url":"https://api.github.com/repos/CharitonMedia/togavsu/check-runs/1","head_sha":HEAD,"name":"Codex checkpoint","status":"completed","conclusion":conclusion,"runner_name":runner,"runner_id":runner_id if runner_id is not None else build_controller.CODEX_RUNNERS.get(runner, 999)}
            if path == "actions/runs/123":
                return {"path": ".github/workflows/codex-checkpoint.yml", "head_sha": HEAD, "event": "pull_request", "status": "completed", "conclusion":conclusion, "run_attempt": 2}
            if path.endswith("/artifacts?per_page=100"):
                attempts = [1, 2] if artifacts_available else []
                return {"artifacts": [{"name": "codex-review-" + HEAD + "-attempt-" + str(n), "id": n, "expired": False} for n in attempts]}
            if path == "actions/artifacts/2/zip":
                return output.getvalue()
            raise AssertionError(path)
        remote.gh = gh
        return remote.review(check("Codex checkpoint", conclusion=conclusion)), fetched

    def test_registered_render1_runner_requires_exact_id(self):
        self.review_on("render-1-codex-6")
        with self.assertRaises(ValueError):
            self.review_on("render-1-codex-6", runner_id=21)

    def test_failed_review_requires_the_validators_context_record(self):
        with self.assertRaises(build_controller.ReviewUnvalidated):
            self.review_on("render-1-codex", conclusion="failure")
        (report, context), _ = self.review_on("render-1-codex", conclusion="failure", validated=True)
        self.assertEqual((report["verdict"], context["validated_verdict"]), ("fail", "fail"))

    def test_failed_check_without_any_artifact_needs_inspection(self):
        with self.assertRaises(build_controller.ReviewUnvalidated):
            self.review_on("render-1-codex", conclusion="failure", artifacts_available=False)

    def test_failed_report_left_by_live_pr_check_is_never_read(self):
        read = zipfile.ZipFile.read
        files_read = []

        def record_read(archive, member):
            files_read.append(member.filename)
            return read(archive, member)

        with patch.object(zipfile.ZipFile, "read", record_read):
            with self.assertRaises(build_controller.ReviewUnvalidated):
                self.review_on("render-1-codex", conclusion="failure")
        self.assertEqual(files_read, ["review-context.json"])

    def test_retry_selects_attempt_two_artifact_over_existing_attempt_one(self):
        (report, context), fetched = self.review_on("render-1-codex")
        self.assertEqual(report["verdict"], "pass")
        self.assertIn("actions/artifacts/2/zip", fetched)

    def test_review_that_ran_off_the_guarded_runner_is_rejected(self):
        for runner in ("GitHub Actions 7", None):
            with self.assertRaises(ValueError):
                self.review_on(runner)

    def test_forged_check_copying_real_url_cannot_hide_newer_genuine_failure(self):
        remote = Remote()
        genuine_pass = check("Codex checkpoint","success",1)
        genuine_pass["details_url"]="https://github.com/CharitonMedia/togavsu/actions/runs/101/job/201"
        genuine_fail = check("Codex checkpoint","failure",2)
        genuine_fail["details_url"]="https://github.com/CharitonMedia/togavsu/actions/runs/102/job/202"
        forged = dict(genuine_pass,id=3)
        def gh(path, **kwargs):
            if path.startswith("commits/"):
                return {"check_runs":[genuine_pass,genuine_fail,forged]}
            if path.startswith("actions/jobs/"):
                job=int(path.rsplit("/",1)[1]); ident=job-200
                return {"id":job,"run_id":job-100,"check_run_url":"https://api.github.com/repos/CharitonMedia/togavsu/check-runs/"+str(ident),"head_sha":HEAD,"name":"Codex checkpoint","status":"completed","conclusion":"failure" if ident==2 else "success"}
            if path.startswith("actions/runs/"):
                return {"path":".github/workflows/codex-checkpoint.yml","event":"pull_request","head_sha":HEAD}
            raise AssertionError(path)
        remote.gh=gh
        selected=remote.checks(HEAD)["Codex checkpoint"]
        self.assertEqual(selected["id"],2)
        self.assertEqual(selected["conclusion"],"failure")
        with self.assertRaises(ValueError):
            remote.review(forged)

    def test_forged_product_check_cannot_override_native_job_outcome(self):
        remote = Remote()
        real = check("Core tests", "failure", 1)
        forged = dict(real,id=2,conclusion="success")
        def gh(path, **kwargs):
            if path.startswith("commits/"):
                return {"check_runs":[real,forged]}
            if path == "actions/jobs/456":
                return {"id":456,"run_id":123,"check_run_url":"https://api.github.com/repos/CharitonMedia/togavsu/check-runs/1","head_sha":HEAD,"name":"Core tests","status":"completed","conclusion":"failure"}
            if path == "actions/runs/123":
                return {"path":".github/workflows/product-ci.yml","event":"pull_request","head_sha":HEAD,"status":"completed","conclusion":"failure"}
            raise AssertionError(path)
        remote.gh=gh
        selected=remote.checks(HEAD)["Core tests"]
        self.assertEqual(selected["id"],1)
        self.assertEqual(selected["conclusion"],"failure")

    def test_only_authentic_successful_product_routing_can_satisfy_a_skipped_job(self):
        route = dict(base=BASE, head=HEAD, pr=7, review_only=False,
                     focused=True, api=False, backup=False, certify=False)
        for name, workflow, result, plan, identical, expected in (
            ("Supervisor tests", "product-ci", "success", route, True, True),
            ("Core tests", "product-ci", "success", route, True, False),
            ("Supervisor tests", "product-ci", "success", dict(route, head=NEW), True, False),
            ("Supervisor tests", "product-ci", "success", route, False, False),
            ("Supervisor tests", "product-ci", "success", dict(route, focused=False), True, False),
            ("Supervisor tests", "product-ci", "success", dict(route, certify=True), True, False),
            ("Supervisor tests", "product-ci", "failure", route, True, False),
            ("Core tests", "product-ci", "cancelled", route, True, False),
            ("Full acceptance", "product-ci", "success", route, True, False),
            ("Codex checkpoint", "codex-checkpoint", "success", route, True, False),
        ):
            with self.subTest(name=name, result=result, plan=plan, identical=identical):
                remote = Remote()
                candidate = check(name, "skipped")
                job = {"id": 456, "run_id": 123, "run_attempt": 1, "check_run_url":
                       "https://api.github.com/repos/CharitonMedia/togavsu/check-runs/1",
                       "head_sha": HEAD, "name": name, "status": "completed", "conclusion": "skipped"}
                run = {"path": ".github/workflows/" + workflow + ".yml", "event": "pull_request",
                       "head_sha": HEAD, "head_branch": "feature", "run_attempt": 1,
                       "status": "completed", "conclusion": result}
                scope_job = dict(job, id=789, name="Product test routing", conclusion="success")
                repo = {"full_name": build_controller.REPO}
                pr = {"state": "open", "base": {"sha": BASE, "repo": repo},
                      "head": {"sha": HEAD, "ref": "feature", "repo": repo}}
                replies = {
                    "actions/jobs/456": job,
                    "actions/runs/123": run,
                    "actions/runs/123/attempts/1/jobs?per_page=100": {"total_count": 1, "jobs": [scope_job]},
                    "actions/jobs/789/logs": ("2026-12-21T12:00:00Z TOGAVSU_PRODUCT_PLAN=" + json.dumps(plan) + "\n").encode(),
                    "pulls/7": pr,
                    "contents/.github/workflows/product-ci.yml?ref=" + BASE: {"type": "file", "sha": "1" * 40},
                    "contents/.github/workflows/product-ci.yml?ref=" + HEAD: {"type": "file", "sha": ("1" if identical else "2") * 40},
                }
                remote.gh = lambda path, **kwargs: replies[path]
                native = remote.native_check(candidate)
                self.assertEqual(native["conclusion"], "skipped")
                self.assertEqual(build_controller.check_satisfied(native), expected)
                self.assertEqual(not remote.test_failures({name: native}), expected)

    def test_release_check_requires_its_own_workflow_and_native_outcome(self):
        for name in ("Release checks", "release-checks"):
            with self.subTest(name=name):
                remote = Remote()
                native = check(name)
                job = {"id": 456, "run_id": 123,
                       "check_run_url": "https://api.github.com/repos/CharitonMedia/togavsu/check-runs/1",
                       "head_sha": HEAD, "name": name, "status": "completed", "conclusion": "failure"}
                run = {"path": ".github/workflows/release-checks.yml", "head_sha": HEAD,
                       "status": "completed", "conclusion": "failure"}
                remote.gh = lambda path: job if path == "actions/jobs/456" else run
                self.assertEqual(remote.native_check(native)["conclusion"], "failure")
                job["conclusion"] = run["conclusion"] = "success"
                self.assertEqual(remote.native_check(native)["conclusion"], "success")
                run["path"] = ".github/workflows/product-ci.yml"
                self.assertIsNone(remote.native_check(native))

    def test_null_review_or_context_is_rejected(self):
        r = FakeRemote()
        for report, context in [(None,r.context),(r.report,None)]:
            with self.assertRaises(ValueError):
                validate_review(report, context, r.pr, BASE)
    def test_stale_or_other_pr_report_rejected(self):
        r = FakeRemote()
        validate_review(r.report, r.context, r.pr, BASE)
        for context in [dict(r.context, head=NEW), dict(r.context, base=NEW), dict(r.context, pr=8)]:
            with self.assertRaises(ValueError):
                validate_review(r.report, context, r.pr, BASE)

    def test_review_for_another_target_branch_is_superseded(self):
        r = FakeRemote()
        validate_review(r.report, dict(r.context, base_ref="main"), r.pr, BASE)
        retargeted = dict(r.pr, base=dict(r.pr.get("base", {}), ref="release"))
        with self.assertRaises(ReviewSuperseded):
            validate_review(r.report, dict(r.context, base_ref="main"), retargeted, BASE)
        with self.assertRaises(ReviewSuperseded):
            validate_review(r.report, dict(r.context, base_ref="integration/x"), r.pr, BASE)

    def test_failed_or_foreign_check_cannot_spoof_actions_success(self):
        trusted = check("Codex checkpoint", "failure", 10)
        forged = check("Codex checkpoint", "success", 99)
        forged["app"]["id"] = 777
        self.assertEqual(latest_checks([trusted, forged])["Codex checkpoint"]["conclusion"], "failure")

    def test_duplicate_artifact_documents_rejected(self):
        output = io.BytesIO()
        with zipfile.ZipFile(output, "w") as z:
            z.writestr("a/review-result.json", "{}")
            z.writestr("b/review-result.json", "{}")
            z.writestr("review-context.json", "{}")
        with self.assertRaises(ValueError):
            extract_review(output.getvalue())

    def test_same_named_job_from_another_workflow_cannot_impersonate_codex(self):
        remote = Remote()
        remote.gh = lambda *a, **k: {"path": ".github/workflows/product-ci.yml", "event": "pull_request", "head_sha": HEAD}
        with self.assertRaises(ValueError):
            remote.review(check("Codex checkpoint"))


LANE_AGENT = "bc-12345678-1234-4234-8234-123456789abc"


class FakeLaneRemote(build_controller.ActionsRemote):
    """ActionsRemote with GitHub replaced by memory and the push target replaced by a local bare repo."""

    def __init__(self, state_dir, repo_dir, bare, dry=False, **backend):
        super().__init__(state_dir, repo_dir, dry, **backend)
        self.push_url = str(bare)
        self.bare = bare
        self.calls, self.runs, self.artifacts, self.pulls = [], [], {}, []
        self.dispatch_error = None

    def gh(self, path, method="GET", payload=None, binary=False):
        self.calls.append((method, path, payload))
        if path.startswith("git/ref/heads/"):
            branch = urllib.parse.unquote(path[len("git/ref/heads/"):])
            proc = subprocess.run(["git", "-C", str(self.bare), "rev-parse", "--verify", "-q", "refs/heads/" + branch],
                                  capture_output=True, text=True)
            if proc.returncode:
                raise RuntimeError("gh: Not Found (HTTP 404)")
            return {"object": {"sha": proc.stdout.strip()}}
        if path.endswith("/dispatches"):
            if self.dispatch_error:
                raise RuntimeError(self.dispatch_error)
            return {}
        if "/runs?event=workflow_dispatch" in path:
            return {"workflow_runs": self.runs}
        if path.startswith("actions/runs/") and path.endswith("/artifacts?per_page=100"):
            return {"artifacts": [{"id": 5, "name": name, "expired": False, "size_in_bytes": len(blob)}
                                  for name, blob in self.artifacts.items()]}
        if path.startswith("actions/runs/"):
            return next(r for r in self.runs if str(r["id"]) == path.split("/")[2])
        if path == "actions/artifacts/5/zip":
            return next(iter(self.artifacts.values()))
        if path.startswith("pulls?state=all"):
            return list(self.pulls)
        if path == "pulls" and method == "POST":
            pr = {"number": 31, "html_url": "https://github.com/CharitonMedia/togavsu/pull/31", "body": payload["body"], "state": "open"}
            self.pulls.append(pr)
            return pr
        if path == "pulls/31":
            if method == "PATCH":
                self.pulls[0]["body"] = payload["body"]
            return self.pulls[0]
        raise AssertionError("unexpected gh call " + method + " " + path)


class LaneBackendTests(unittest.TestCase):
    def git(self, cwd, *args):
        return subprocess.run(["git", "-C", str(cwd)] + list(args), check=True, capture_output=True, text=True).stdout.strip()

    def setUp(self):
        env = patch.dict(os.environ)
        env.start()
        self.addCleanup(env.stop)
        os.environ.pop("CURSOR_API_KEY", None)
        # No background gc or maintenance, which can still be writing .git when the directory is removed.
        os.environ.update({"GIT_CONFIG_COUNT": "2", "GIT_CONFIG_KEY_0": "gc.auto", "GIT_CONFIG_VALUE_0": "0",
                           "GIT_CONFIG_KEY_1": "maintenance.auto", "GIT_CONFIG_VALUE_1": "false"})
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        root = Path(self.temp.name)
        self.bare, self.control, self.worker = root / "origin.git", root / "control", root / "worker"
        subprocess.run(["git", "init", "-q", "--bare", str(self.bare)], check=True)
        subprocess.run(["git", "init", "-q", str(self.control)], check=True)
        for repo in (self.control,):
            self.git(repo, "config", "user.email", "t@example.com")
            self.git(repo, "config", "user.name", "t")
        (self.control / "README").write_text("base\n")
        self.git(self.control, "add", "README")
        self.git(self.control, "commit", "-q", "-m", "base")
        self.base = self.git(self.control, "rev-parse", "HEAD")
        self.git(self.control, "push", "-q", str(self.bare), "HEAD:refs/heads/main")
        self.state = self.control / ".build-state"
        self.state.mkdir()
        self.remote = FakeLaneRemote(self.state, self.control, self.bare)
        self.record = {"agent_id": LANE_AGENT}

    def launch(self, prompt="Implement Togavsu assignment one."):
        return self.remote.cursor("POST", "/agents", {"agentId": LANE_AGENT, "name": "Togavsu one",
            "prompt": {"text": prompt}, "repos": [{"url": "https://github.com/CharitonMedia/togavsu", "startingRef": self.base}]})

    def lane_commit(self, base, text, files=None):
        if not self.worker.exists():
            subprocess.run(["git", "clone", "-q", str(self.bare), str(self.worker)], check=True)
            self.git(self.worker, "config", "user.email", "t@example.com")
            self.git(self.worker, "config", "user.name", "t")
        self.git(self.worker, "fetch", "-q", "origin")
        self.git(self.worker, "checkout", "-q", "-B", "lane", base)
        for name, content in (files or {"work.txt": text}).items():
            path = self.worker / name
            path.parent.mkdir(parents=True, exist_ok=True)
            if content is None:
                path.symlink_to(".github")
            else:
                path.write_text(content)
            self.git(self.worker, "add", name)
        self.git(self.worker, "commit", "-q", "-m", text)
        head = self.git(self.worker, "rev-parse", "HEAD")
        bundle = Path(self.temp.name) / "lane.bundle"
        self.git(self.worker, "bundle", "create", str(bundle), "refs/heads/lane", "^" + base)
        return head, bundle.read_bytes()

    def finish(self, lane_run, base, head, bundle, conclusion="success", **result):
        run_id = lane_run
        data = {"agent_id": LANE_AGENT, "run_id": run_id, "task": "one", "branch": "claude/togavsu-one-12345678",
                "base": base, "head": head, "pr_title": "One", "pr_body": "Evidence for " + head}
        data.update(result)
        out = io.BytesIO()
        with zipfile.ZipFile(out, "w") as archive:
            archive.writestr("lane-result.json", json.dumps(data))
            if bundle is not None:
                archive.writestr("lane.bundle", bundle)
        self.remote.artifacts = {"lane-" + run_id: out.getvalue()}
        self.remote.runs = [{"id": 900 + len(self.remote.runs), "path": ".github/workflows/lane-agent.yml",
            "event": "workflow_dispatch", "head_branch": "main", "display_title": "Lane " + run_id,
            "status": "completed", "conclusion": conclusion, "updated_at": "2026-11-09T23:00:00Z"}]

    def test_launch_persists_run_before_dispatch_and_conflict_is_not_resent(self):
        result = self.launch()
        run_id = result["run"]["id"]
        registry = json.loads((self.state / "lane-agents.json").read_text())
        self.assertEqual(registry[LANE_AGENT]["runs"][0]["id"], run_id)
        self.assertEqual(registry[LANE_AGENT]["runs"][0]["state"], "dispatched")
        dispatch = [c for c in self.remote.calls if c[1].endswith("/dispatches")]
        self.assertEqual(len(dispatch), 1)
        inputs = dispatch[0][2]["inputs"]
        self.assertEqual(inputs["base"], self.base)
        self.assertEqual(zlib.decompress(base64.b64decode(inputs["prompt_z"])).decode(), "Implement Togavsu assignment one.")
        with self.assertRaises(urllib.error.HTTPError) as error:
            self.launch()
        self.assertEqual(error.exception.code, 409)
        self.assertEqual(len([c for c in self.remote.calls if c[1].endswith("/dispatches")]), 1)

    def test_unknown_agent_is_agent_not_found(self):
        with self.assertRaises(AgentNotFound):
            self.remote.agent(self.record)

    def test_unseen_and_running_runs_stay_active(self):
        run_id = self.launch()["run"]["id"]
        snapshot = self.remote.agent(self.record)
        self.assertEqual((snapshot["status"], snapshot["run_id"]), ("CREATING", run_id))
        self.remote.runs = [{"id": 900, "path": ".github/workflows/lane-agent.yml", "event": "workflow_dispatch",
            "head_branch": "main", "display_title": "Lane " + run_id, "status": "in_progress"}]
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")
        self.remote.runs[0]["path"] = ".github/workflows/other.yml"
        with self.assertRaises(ObservationError):
            self.remote.agent(self.record)

    def test_finished_run_is_pushed_without_force_and_opens_one_pr(self):
        run_id = self.launch()["run"]["id"]
        head, bundle = self.lane_commit(self.base, "first")
        self.finish(run_id, self.base, head, bundle)
        snapshot = self.remote.agent(self.record)
        build_controller.validate_snapshot(snapshot)
        self.assertEqual(snapshot["status"], "FINISHED")
        self.assertEqual(self.git(self.bare, "rev-parse", "refs/heads/claude/togavsu-one-12345678"), head)
        self.assertEqual(snapshot["git"]["branches"][0]["prUrl"], "https://github.com/CharitonMedia/togavsu/pull/31")
        self.assertEqual(len(self.remote.pulls), 1)
        self.remote.agent(self.record)  # Re-observation never republishes.
        self.assertEqual(len([c for c in self.remote.calls if c[:2] == ("POST", "pulls")]), 1)
        self.assertEqual(self.git(self.control, "for-each-ref", "refs/lane-import/"), "")
        self.assertEqual(list(self.state.glob(".lane-*")), [])

    def test_base_branch_lane_opens_its_pr_against_that_branch(self):
        self.remote.base = "batch2"
        run_id = self.launch()["run"]["id"]
        head, bundle = self.lane_commit(self.base, "first")
        self.finish(run_id, self.base, head, bundle)
        self.assertEqual(self.remote.agent(self.record)["status"], "FINISHED")
        created = [c for c in self.remote.calls if c[:2] == ("POST", "pulls")]
        self.assertEqual(created[0][2]["base"], "batch2")
        dispatch = [c for c in self.remote.calls if c[1].endswith("/dispatches")]
        self.assertEqual(dispatch[0][2]["ref"], "main")

    def test_followup_starts_from_branch_head_with_current_assignment(self):
        run_id = self.launch("Original assignment text")["run"]["id"]
        head, bundle = self.lane_commit(self.base, "first")
        self.finish(run_id, self.base, head, bundle)
        self.remote.agent(self.record)
        instruction = "Current release tooling assignment. Fix finding A."
        second = self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs",
                                   {"prompt": {"text": instruction}})["run"]["id"]
        inputs = [c for c in self.remote.calls if c[1].endswith("/dispatches")][-1][2]["inputs"]
        self.assertEqual(inputs["base"], head)
        prompt = zlib.decompress(base64.b64decode(inputs["prompt_z"])).decode()
        self.assertEqual(prompt, instruction)
        newer, bundle = self.lane_commit(head, "second")
        self.finish(second, head, newer, bundle, pr_body="Updated evidence")
        self.assertEqual(self.remote.agent(self.record)["status"], "FINISHED")
        self.assertEqual(self.git(self.bare, "rev-parse", "refs/heads/claude/togavsu-one-12345678"), newer)
        self.assertEqual(self.remote.pulls[0]["body"], "Updated evidence")

    def test_moved_branch_or_mismatched_result_is_rejected_without_push(self):
        run_id = self.launch()["run"]["id"]
        head, bundle = self.lane_commit(self.base, "first")
        other, _ = self.lane_commit(self.base, "someone else")
        self.git(self.worker, "push", "-q", "origin", other + ":refs/heads/claude/togavsu-one-12345678")
        self.finish(run_id, self.base, head, bundle)
        snapshot = self.remote.agent(self.record)
        self.assertEqual(snapshot["status"], "ERROR")
        self.assertEqual(self.git(self.bare, "rev-parse", "refs/heads/claude/togavsu-one-12345678"), other)
        registry = json.loads((self.state / "lane-agents.json").read_text())
        self.assertIn("fast-forward", registry[LANE_AGENT]["runs"][0]["rejected"]["reason"])

    def test_result_for_another_run_is_rejected(self):
        run_id = self.launch()["run"]["id"]
        head, bundle = self.lane_commit(self.base, "first")
        self.finish(run_id, self.base, head, bundle, run_id="run-00000000-0000-4000-8000-000000000000")
        self.assertEqual(self.remote.agent(self.record)["status"], "ERROR")
        self.assertIsNone(self.remote.branch_head("claude/togavsu-one-12345678"))

    def test_failed_run_still_publishes_partial_work_but_reports_error(self):
        run_id = self.launch()["run"]["id"]
        head, bundle = self.lane_commit(self.base, "partial")
        self.finish(run_id, self.base, head, bundle, conclusion="failure")
        self.assertEqual(self.remote.agent(self.record)["status"], "ERROR")
        self.assertEqual(self.remote.branch_head("claude/togavsu-one-12345678"), head)

    def test_dry_run_never_publishes(self):
        run_id = self.launch()["run"]["id"]
        head, bundle = self.lane_commit(self.base, "first")
        self.finish(run_id, self.base, head, bundle)
        dry = FakeLaneRemote(self.state, self.control, self.bare, dry=True)
        dry.runs, dry.artifacts = self.remote.runs, self.remote.artifacts
        self.assertEqual(dry.agent(self.record)["status"], "RUNNING")
        self.assertIsNone(dry.branch_head("claude/togavsu-one-12345678"))

    def test_oversized_prompt_is_refused_before_dispatch(self):
        with self.assertRaises(build_controller.DispatchRefused) as refused:
            self.launch(os.urandom(60_000).hex())
        self.assertTrue(refused.exception.halt)  # Known unsent: the operator shortens it, nothing to reconcile.
        self.assertIn("shorten", str(refused.exception))
        self.assertFalse([c for c in self.remote.calls if c[1].endswith("/dispatches")])
        lane = json.loads((self.state / "lane-agents.json").read_text())[LANE_AGENT]
        self.assertEqual(lane["runs"], [])  # Saved with no run, so --rehome can retire it.

    def test_base_missing_from_control_checkout_is_fetched_before_verify(self):
        # Main advanced by an API squash merge that the control checkout never fetched.
        subprocess.run(["git", "clone", "-q", str(self.bare), str(self.worker)], check=True)
        self.git(self.worker, "config", "user.email", "t@example.com")
        self.git(self.worker, "config", "user.name", "t")
        self.git(self.worker, "checkout", "-q", "-B", "main", "origin/main")
        (self.worker / "merged.txt").write_text("merged\n")
        self.git(self.worker, "add", "merged.txt")
        self.git(self.worker, "commit", "-q", "-m", "squash merge")
        self.git(self.worker, "push", "-q", "origin", "HEAD:refs/heads/main")
        self.base = self.git(self.worker, "rev-parse", "HEAD")
        self.assertNotEqual(subprocess.run(["git", "-C", str(self.control), "cat-file", "-e", self.base]).returncode, 0)
        run_id = self.launch()["run"]["id"]
        head, bundle = self.lane_commit(self.base, "first")
        self.finish(run_id, self.base, head, bundle)
        self.assertEqual(self.remote.agent(self.record)["status"], "FINISHED")
        self.assertEqual(self.git(self.bare, "rev-parse", "refs/heads/claude/togavsu-one-12345678"), head)

    def test_agents_launched_on_cursor_keep_using_cursor(self):
        legacy = {"agent_id": "bc-c1cb681b-2606-42d3-b619-5750b5561c4a"}
        seen = []
        def cursor(remote, method, path, body=None):
            seen.append((method, path))
            if path == "/agents/" + legacy["agent_id"]:
                return {"id": legacy["agent_id"], "status": "ACTIVE", "latestRunId": "run-cursor"}
            return {"id": "run-cursor", "agentId": legacy["agent_id"], "status": "RUNNING", "git": {}}
        os.environ["CURSOR_API_KEY"] = "test-only"
        with patch.object(Remote, "cursor", cursor):
            snapshot = self.remote.agent(legacy)
            self.remote.cursor("POST", "/agents/" + legacy["agent_id"] + "/runs", {"prompt": {"text": "fix"}})
        self.assertEqual(snapshot["status"], "RUNNING")
        self.assertEqual([m for m, _ in seen], ["GET", "GET", "POST"])
        self.assertFalse([c for c in self.remote.calls if c[1].endswith("/dispatches")])
        os.environ.pop("CURSOR_API_KEY")
        with self.assertRaises(AgentNotFound):
            self.remote.agent(legacy)

    def test_cursor_backend_launches_new_agents_on_cursor_and_finishes_existing_lanes(self):
        self.launch()  # A lane launched before the switch back to Cursor.
        cursor_agent = "bc-c1cb681b-2606-42d3-b619-5750b5561c4a"
        seen = []
        def cursor(remote, method, path, body=None):
            seen.append((method, path))
            if method == "POST":
                return {"agent": {"id": body["agentId"]}, "run": {"id": "run-cursor"}}
            if path == "/agents/" + cursor_agent:
                return {"id": cursor_agent, "status": "ACTIVE", "latestRunId": "run-cursor"}
            return {"id": "run-cursor", "agentId": cursor_agent, "status": "RUNNING", "git": {}}
        self.remote.new_on_cursor = True  # No CURSOR_API_KEY: only new_on_cursor can route these to Cursor.
        self.assertNotIn("CURSOR_API_KEY", os.environ)
        dispatches = len([c for c in self.remote.calls if c[1].endswith("/dispatches")])
        with patch.object(Remote, "cursor", cursor):
            self.remote.cursor("POST", "/agents", {"agentId": cursor_agent, "name": "Togavsu two",
                "prompt": {"text": "Implement Togavsu assignment two."},
                "repos": [{"url": "https://github.com/CharitonMedia/togavsu", "startingRef": self.base}]})
            self.assertEqual(self.remote.agent({"agent_id": cursor_agent})["status"], "RUNNING")
            self.assertEqual(self.remote.agent(self.record)["status"], "CREATING")  # Still the lane workflow.
        self.assertEqual(seen, [("POST", "/agents"), ("GET", "/agents/" + cursor_agent),
                                ("GET", "/agents/" + cursor_agent + "/runs/run-cursor")])
        self.assertNotIn(cursor_agent, self.remote.load())
        self.assertEqual(len([c for c in self.remote.calls if c[1].endswith("/dispatches")]), dispatches)

    def test_plan_backend_selects_the_remote(self):
        select = build_controller.select_remote
        actions = select({"worker_backend": "claude-actions"}, self.state)
        self.assertIsInstance(actions, build_controller.ActionsRemote)
        self.assertFalse(actions.new_on_cursor)
        self.assertEqual((actions.worker, actions.model), ("claude", None))
        for plan, model in (({"worker_backend": "cursor", "cursor_model": "gpt-5.3-codex"}, "gpt-5.3-codex"), ({}, "auto")):
            with self.subTest(plan=plan):
                cli = select(plan, self.state)  # Cursor's CLI in a lane, with or without a lane registry.
                self.assertIsInstance(cli, build_controller.ActionsRemote)
                self.assertFalse(cli.new_on_cursor)
                self.assertEqual((cli.worker, cli.model), ("cursor", model))
        for plan in ({"worker_backend": "cursor", "cursor_model": "auto; rm -rf /"}, {"worker_backend": "cursor", "cursor_model": ""},
                     {"worker_backend": "codex"}):
            with self.subTest(plan=plan), self.assertRaises(ValueError):
                select(plan, self.state)
        for plan in ({"worker_backend": "cursor-cloud"},):
            with self.subTest(plan=plan):
                self.assertIs(type(select(plan, self.state)), Remote)  # No lanes ever ran: plain Cursor.
                (self.state / "lane-agents.json").write_text("{}")
                mixed = select(plan, self.state)
                self.assertIsInstance(mixed, build_controller.ActionsRemote)
                self.assertTrue(mixed.new_on_cursor)  # Lanes finish on Actions; new work goes to Cursor.
                (self.state / "lane-agents.json").unlink()

    def dispatched_inputs(self):
        return [c[2]["inputs"] for c in self.remote.calls if c[1].endswith("/dispatches")]

    def test_cursor_lane_dispatches_the_cursor_worker_and_keeps_it(self):
        self.remote = FakeLaneRemote(self.state, self.control, self.bare, worker="cursor", model="auto")
        self.launch()
        self.assertEqual(self.remote.load()[LANE_AGENT]["worker"], "cursor")
        self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "fix"}})
        # A later controller on another model still sends the model the lane started with.
        later = FakeLaneRemote(self.state, self.control, self.bare, worker="cursor", model="gpt-5.3-codex")
        later.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "fix again"}})
        sent = self.dispatched_inputs() + [c[2]["inputs"] for c in later.calls if c[1].endswith("/dispatches")]
        self.assertEqual([(i["worker"], i["model"]) for i in sent], [("cursor", "auto")] * 3)

    def test_codex_lane_dispatches_the_codex_worker_with_its_model(self):
        self.remote = FakeLaneRemote(self.state, self.control, self.bare, worker="codex", shares={"codex": 1},
                                     codex_model="gpt-6.2-sol")
        self.launch()
        agent = self.remote.load()[LANE_AGENT]
        self.assertEqual((agent["worker"], agent["branch"][:15]), ("codex", "claude/togavsu-"))
        self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "fix"}})
        self.assertEqual([(i["worker"], i["model"]) for i in self.dispatched_inputs()], [("codex", "gpt-6.2-sol")] * 2)
        with self.assertRaises(ValueError):
            FakeLaneRemote(self.state, self.control, self.bare, worker="codex", shares={"codex": 1})  # No model.

    def test_claude_lanes_keep_running_claude_after_the_switch(self):
        self.launch()  # A claude-actions lane, as release-final was before the switch.
        registry = json.loads((self.state / "lane-agents.json").read_text())
        del registry[LANE_AGENT]["worker"]  # Lanes created before the field existed.
        (self.state / "lane-agents.json").write_text(json.dumps(registry))
        cursor = FakeLaneRemote(self.state, self.control, self.bare, worker="cursor", model="auto")
        cursor.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "fix"}})
        sent = self.dispatched_inputs() + [c[2]["inputs"] for c in cursor.calls if c[1].endswith("/dispatches")]
        self.assertEqual(len(sent), 2)
        self.assertTrue(all("worker" not in i and "model" not in i for i in sent))  # The workflow defaults to claude.

    def test_lane_cannot_publish_control_or_unsafe_workflow_changes(self):
        safe = "name: Product CI\non: [push]\npermissions:\n  contents: read\njobs: {}\n"
        cases = {
            "new workflow": {".github/workflows/x.yml": safe},
            "review gate": {".github/workflows/codex-checkpoint.yml": safe},
            "controller": {"scripts/build_controller.py": "pass\n"},
            "installer": {"deploy/controller/run_controller.py": "pass\n"},
            "Cursor rules": {".cursor/rules/togavsu.mdc": "agent rules\n"},
            "other Cursor file": {".cursor/other.mdc": "agent rules\n"},
            "symlink": {"internal/one/link": None},
            "owned read-only workflow": {".github/workflows/product-ci.yml": safe},
            "escaped write scope": {".github/workflows/product-ci.yml": safe.replace("read", '"wr\\x69te"')},
            "repository setting": {".github/CODEOWNERS": "* @someone\n"},
            "non-ASCII workflow name": {".github/workflows/\u00e9.yml": safe + "# ${{ secrets.X }}\n"},
            "backslash workflow name": {".github/workflows/a\\b.yml": safe},
            "non-ASCII control file": {"deploy/controller/\u00e9.py": "pass\n"},
            "modules PRD": {"togavsu-initial-modules-prd.md": "scope\n"},
            "module core changes": {"docs/modules/CORE-CHANGES.md": "scope\n"},
            "batch 2 core changes": {"docs/modules/CORE-CHANGES-2.md": "scope\n"},
            "batch2 plan": {"docs/build/batch2-plan.json": "{}\n"},
            "batch 2 acceptance index": {"docs/build/acceptance-batch2.json": "[]\n"},
            "LawPay acceptance index": {"docs/build/acceptance-lawpay.json": "[]\n"},
            "LawPay decision record": {"docs/decisions/2026-12-03-lawpay-in-core.md": "scope\n"},
            "release acceptance index": {"docs/build/acceptance-release.json": "[]\n"},
            "release decision record": {"docs/decisions/2026-12-04-alpha-release-pipeline.md": "scope\n"},
            "marketplace safety decision record": {"docs/decisions/2026-12-06-marketplace-safety.md": "scope\n"},
            "batch 3 PRD": {"togavsu-features-batch3-prd.md": "scope\n"},
            "batch 3 acceptance index": {"docs/build/acceptance-batch3.json": "[]\n"},
            "module review gate": {".github/workflows/module-checkpoint.yml": safe},
            "module review policy": {"docs/build/prompts/module-review.md": "scope\n"},
            "batch 3 module assignments": {"docs/build/module-tasks-batch3.json": "{}\n"},
            "layout module assignments": {"docs/build/module-tasks-layouts.json": "{}\n"},
            "file record decision record": {"docs/decisions/2026-12-09-filed-text-records.md": "scope\n"},
            "file record acceptance index": {"docs/build/acceptance-records.json": "[]\n"},
            "update rollback decision record": {"docs/decisions/2026-12-11-failed-update-after-start.md": "scope\n"},
            "module spec": {"docs/modules/email/SPEC.md": "scope\n"},
        }
        for label, files in cases.items():
            with self.subTest(label):
                self.setUp()
                run_id = self.launch()["run"]["id"]
                head, bundle = self.lane_commit(self.base, label, files)
                self.finish(run_id, self.base, head, bundle)
                self.assertEqual(self.remote.agent(self.record)["status"], "ERROR")
                self.assertNotEqual(subprocess.run(["git", "-C", str(self.bare), "rev-parse", "--verify", "-q",
                    "refs/heads/claude/togavsu-one-12345678"], capture_output=True).returncode, 0)
                self.assertFalse(self.remote.pulls)

    def test_refused_create_dispatch_leaves_no_agent_for_a_clean_retry(self):
        self.remote.dispatch_error = "gh: No ref found for: main (HTTP 422)"
        with self.assertRaises(RuntimeError):
            self.launch()
        with self.assertRaises(AgentNotFound):  # Nothing was sent, so the controller retries the launch.
            self.remote.agent(self.record)
        kept = self.remote.load()[LANE_AGENT]
        self.assertEqual(kept["runs"], [])  # Kept unsent, with the worker and branch it was given.
        self.remote.dispatch_error = None
        self.assertTrue(self.launch()["run"]["id"])
        self.assertEqual(self.remote.load()[LANE_AGENT]["branch"], kept["branch"])

    def test_refused_or_lost_followup_reports_error_not_creating(self):
        first = self.launch()["run"]["id"]
        self.remote.dispatch_error = "gh: Server Error (HTTP 422)"
        with self.assertRaises(build_controller.DispatchRefused):
            self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "fix"}})
        # Nothing was sent, so the run that really ran stays latest and the same instruction is retried.
        self.assertEqual(self.remote.agent(self.record)["run_id"], first)
        self.assertEqual([r["id"] for r in self.remote.load()[LANE_AGENT]["runs"]], [first])
        self.remote.dispatch_error = "gh: connection reset"  # Ambiguous: maybe created, so wait, then give up.
        with self.assertRaises(RuntimeError):
            self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "fix again"}})
        self.assertEqual(self.remote.agent(self.record)["status"], "CREATING")
        registry = json.loads((self.state / "lane-agents.json").read_text())
        registry[LANE_AGENT]["runs"][-1]["dispatched_at"] = "2026-01-01T00:00:00+00:00"
        (self.state / "lane-agents.json").write_text(json.dumps(registry))
        self.assertEqual(self.remote.agent(self.record)["status"], "ERROR")

    def test_operator_rehomes_a_stopped_cursor_record_onto_a_cursor_cli_lane(self):
        plan = {"worker_backend": "cursor", "max_implementation_agents": 4, "tasks": [
            {"id": "one", "depends_on": [], "owned_paths": ["internal/one/"]}]}
        cursor_agent = "bc-c1cb681b-2606-42d3-b619-5750b5561c4a"
        stopped = {"agent_id": cursor_agent, "agent_status": "ERROR", "submitted": True, "halted": "Delivery outcome uncertain"}
        (self.state / "controller.json").write_text(json.dumps({"tasks": {"one": stopped}, "events": [], "tick": 0}))
        remote = FakeLaneRemote(self.state, self.control, self.bare, worker="cursor", model="auto")
        controller = Controller(remote, plan, self.state)
        controller.rehome("one", "integration lead")
        saved = json.loads((self.state / "controller.json").read_text())
        self.assertNotIn("one", saved["tasks"])
        self.assertIn("Cursor CLI lane", saved["events"][-1]["message"])
        cloud = Controller(build_controller.ActionsRemote(self.state, self.control, new_on_cursor=True),
                           dict(plan, worker_backend="cursor-cloud"), self.state)
        cloud.tasks["one"] = dict(stopped)
        with self.assertRaises(ValueError):
            cloud.rehome("one", "integration lead")  # Cloud Agents mode has no lane to rehome onto.

    def test_operator_rehomes_a_stopped_cursor_record(self):
        plan = {"worker_backend": "claude-actions", "max_implementation_agents": 4, "tasks": [
            {"id": "one", "depends_on": [], "owned_paths": ["internal/one/"]}]}
        cursor_agent = "bc-c1cb681b-2606-42d3-b619-5750b5561c4a"
        stopped = {"agent_id": cursor_agent, "agent_status": "ERROR", "submitted": True, "halted": "Delivery outcome uncertain"}
        (self.state / "controller.json").write_text(json.dumps({"tasks": {"one": dict(stopped)}, "events": [], "tick": 0}))
        controller = Controller(self.remote, plan, self.state)
        controller.rehome("one", "integration lead")
        saved = json.loads((self.state / "controller.json").read_text())
        self.assertNotIn("one", saved["tasks"])
        self.assertEqual(saved["retired_records"]["one"][0]["record"]["agent_id"], cursor_agent)
        self.assertIn("retired Cursor agent", saved["events"][-1]["message"])
        refusals = {"open PR": dict(stopped, pr=40), "still running": {"agent_id": cursor_agent, "agent_status": "RUNNING"},
                    "halted but running": {"agent_id": cursor_agent, "agent_status": "RUNNING", "halted": "x"},
                    "already a lane": dict(stopped, agent_id=LANE_AGENT), "finished": dict(stopped, completed={"pr": 1})}
        self.launch()
        for label, record in refusals.items():
            with self.subTest(label):
                controller.tasks["one"] = record
                with self.assertRaises(ValueError):
                    controller.rehome("one", "integration lead")


class FakeTagRemote(build_controller.ActionsRemote):
    """ActionsRemote whose GitHub is memory: refs, commits, pull requests and issue comments."""

    def __init__(self, state_dir, **backend):
        backend.setdefault("worker", "cursor-tag")
        super().__init__(state_dir, state_dir.parent, **backend)
        self.calls, self.refs, self.pulls, self.comments, self.mutations = [], {}, [], [], []
        self.comment_error, self.log, self.main = None, {}, set()

    def push(self, message, merge=None, branch="cursor/togavsu-one-12345678", main=False):
        # A commit on the lane branch (MERGE adds a second parent), or with MAIN a commit on the target branch.
        sha = "%040x" % (0xc0ffee + len(self.log))
        if main:
            self.log[sha] = {"message": message, "parents": ["a" * 40]}
            self.main.add(sha)
            return sha
        self.log[sha] = {"message": message, "parents": [self.refs[branch]] + ([merge] if merge else [])}
        self.refs[branch] = sha
        return sha

    def bot(self, body, edited=False):
        stamp = "2026-12-14T00:14:15Z"
        self.comments.append({"id": 1000 + len(self.comments), "user": {"login": "cursor[bot]"}, "body": body,
                              "created_at": stamp, "updated_at": "2026-12-14T00:40:00Z" if edited else stamp})
        return self.comments[-1]

    def gh(self, path, method="GET", payload=None, binary=False):
        self.calls.append((method, path, payload))
        if path.startswith("git/ref/heads/"):
            branch = urllib.parse.unquote(path[len("git/ref/heads/"):])
            if branch not in self.refs:
                raise RuntimeError("gh: Not Found (HTTP 404)")
            return {"object": {"sha": self.refs[branch]}}
        if path.startswith("compare/"):
            # Commits reachable from head and not from base; base "main" stops at the target branch's commits.
            base, head = urllib.parse.unquote(path[len("compare/"):]).split("...")
            stop = (lambda sha: sha in self.main) if base == "main" else (lambda sha: sha == base)
            listed, stack, seen, reached = [], [head], set(), base == "main"
            while stack:
                sha = stack.pop()
                if sha in seen:
                    continue
                seen.add(sha)
                if stop(sha):
                    reached = True
                    continue
                if sha not in self.log:
                    continue
                listed.insert(0, {"sha": sha, "parents": [{"sha": p} for p in self.log[sha]["parents"]],
                                  "commit": {"message": self.log[sha]["message"]}})
                stack += self.log[sha]["parents"]
            return {"status": "ahead" if reached else "diverged", "total_commits": len(listed), "commits": listed}
        if path.startswith("git/commits/") and method == "GET":
            return {"sha": path.rsplit("/", 1)[1], "tree": {"sha": "t" * 40}}
        if path == "git/commits" and method == "POST":
            return {"sha": "e" * 40}
        if path == "git/refs" and method == "POST":
            self.refs[payload["ref"].removeprefix("refs/heads/")] = payload["sha"]
            return {}
        if path.startswith("pulls?state=all"):
            return list(self.pulls)
        if path == "pulls" and method == "POST":
            pr = dict(payload, number=41, html_url="https://github.com/CharitonMedia/togavsu/pull/41", state="open",
                      node_id="PR_41")
            self.pulls.append(pr)
            return pr
        if path == "pulls/41":
            return self.pulls[0]
        if path == "issues/41/comments" and method == "POST":
            if self.comment_error:
                raise RuntimeError(self.comment_error)
            self.comments.append({"id": 1000 + len(self.comments), "user": {"login": "pattalkslaw-del"},
                                  "body": payload["body"], "created_at": "2026-12-14T00:14:08Z", "updated_at": "2026-12-14T00:14:08Z"})
            return self.comments[-1]
        if path.startswith("issues/41/comments?"):
            return list(self.comments) if "page=1" in path else []
        if path.startswith("issues/comments/") and method == "DELETE":
            self.comments = [c for c in self.comments if str(c["id"]) != path.rsplit("/", 1)[1]]
            return {}
        if path.startswith("issues/comments/") and method == "GET":
            found = next((c for c in self.comments if str(c["id"]) == path.rsplit("/", 1)[1]), None)
            if not found:
                raise RuntimeError("gh: Not Found (HTTP 404)")
            return dict(found, html_url="https://github.com/CharitonMedia/togavsu/pull/41#issuecomment-" + str(found["id"]))
        raise AssertionError("unexpected gh call " + method + " " + path)

    def graphql(self, query, variables):
        self.mutations.append(variables)
        self.pulls[0]["draft"] = False
        return {}


class TagLaneTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.state = Path(self.temp.name) / ".build-state"
        self.state.mkdir()
        self.remote = FakeTagRemote(self.state)
        self.record = {"agent_id": LANE_AGENT}
        self.base = "a" * 40

    def age_finish(self):
        # The grace period after a finish with no commits has passed.
        registry = self.remote.load()
        registry[LANE_AGENT]["runs"][-1]["finished_seen"] = "2026-12-13T00:00:00+00:00"
        self.remote.store(registry)

    def launch(self, remote=None, agent=LANE_AGENT, task="one"):
        return (remote or self.remote).cursor("POST", "/agents", {"agentId": agent, "name": "Togavsu " + task,
            "prompt": {"text": "Implement Togavsu assignment " + task + "."},
            "repos": [{"url": "https://github.com/CharitonMedia/togavsu", "startingRef": self.base}]})

    def test_launch_opens_draft_pr_on_empty_commit_and_tags_cursor(self):
        run_id = self.launch()["run"]["id"]
        agent = self.remote.load()[LANE_AGENT]
        self.assertEqual(agent["branch"], "cursor/togavsu-one-12345678")
        self.assertEqual(self.remote.refs[agent["branch"]], "e" * 40)
        commit = next(c for c in self.remote.calls if c[:2] == ("POST", "git/commits"))[2]
        self.assertEqual((commit["parents"], commit["tree"]), ([self.base], "t" * 40))
        self.assertTrue(self.remote.pulls[0]["draft"])
        self.assertEqual(self.remote.pulls[0]["base"], "main")
        tag = self.remote.comments[0]["body"]
        self.assertTrue(tag.startswith("@cursor "))
        self.assertIn("Implement Togavsu assignment one.", tag)
        self.assertIn("<!-- togavsu-lane-run: " + run_id + " -->", tag)
        self.assertIn("cursor/togavsu-one-12345678", tag)
        self.assertEqual(agent["runs"][0]["comment_id"], self.remote.comments[0]["id"])
        self.assertNotIn("/dispatches", " ".join(c[1] for c in self.remote.calls))  # No lane workflow, no key.
        snapshot = self.remote.agent(self.record)
        self.assertEqual(snapshot["status"], "CREATING")
        self.assertEqual(snapshot["git"]["branches"][0]["prUrl"], "https://github.com/CharitonMedia/togavsu/pull/41")
        build_controller.validate_snapshot(snapshot)

    def test_oversized_first_tag_leaves_a_lane_rehome_can_retire(self):
        controller, spec = self.tag_controller()
        with self.assertRaises(build_controller.DispatchRefused):
            self.remote.cursor("POST", "/agents", {"agentId": LANE_AGENT, "name": "Togavsu one",
                "prompt": {"text": "x" * 70_000},
                "repos": [{"url": "https://github.com/CharitonMedia/togavsu", "startingRef": self.base}]})
        lane = self.remote.load()[LANE_AGENT]
        self.assertEqual((lane["worker"], lane["runs"], self.remote.comments), ("cursor-tag", [], []))
        controller.tasks["one"] = {"agent_id": LANE_AGENT, "starting_sha": self.base, "repair_count": 0,
                                   "halted": "Launch refused, nothing was sent: too long"}
        controller.rehome("one", "integration lead")
        self.assertNotIn("one", controller.tasks)
        self.assertIn("retired", self.remote.load()[LANE_AGENT])

    def test_lost_tag_is_recovered_only_from_the_controllers_own_comment(self):
        self.remote.comment_error = "gh: connection reset"
        with self.assertRaises(RuntimeError):
            self.launch()
        self.remote.comment_error = None
        entry = self.remote.load()[LANE_AGENT]["runs"][0]
        marker = "<!-- togavsu-lane-run: " + entry["id"] + " -->"
        self.remote.comments.append({"id": 1000, "user": {"login": "someone-else"}, "created_at": "2026-12-14T00:14:08Z",
            "updated_at": "2026-12-14T00:14:08Z", "body": "@cursor quoted " + marker})
        self.assertEqual(self.remote.agent(self.record)["status"], "CREATING")
        self.assertNotIn("comment_id", self.remote.load()[LANE_AGENT]["runs"][0])
        for number in (1001, 1002):
            self.remote.comments.append({"id": number, "user": {"login": "pattalkslaw-del"},
                "created_at": "2026-12-14T00:14:08Z", "updated_at": "2026-12-14T00:14:08Z", "body": "@cursor x\n\n" + marker})
        with self.assertRaises(build_controller.ObservationError):
            self.remote.agent(self.record)

    def rid(self, index=-1):
        return self.remote.load()[LANE_AGENT]["runs"][index]["id"]

    def finish(self, ack, text="Done.", rid=None, at="2026-12-14T00:50:00Z"):
        # Cursor edits its acknowledgement into the run's summary.
        ack.update(body=text + ("\n\nRequest ID: " + (rid or self.rid()) if rid is not False else ""), updated_at=at)

    def seen_ack(self):
        # Cursor's acknowledgement, observed by a tick before Cursor edits it into a finish.
        ack = self.remote.bot("Taking a look!")
        self.remote.agent(self.record)
        return ack

    def test_a_stopped_run_stays_stopped_when_a_late_finish_arrives(self):
        self.launch()
        registry = self.remote.load()
        registry[LANE_AGENT]["runs"][0]["dispatched_at"] = "2026-12-13T00:00:00+00:00"
        self.remote.store(registry)
        with self.assertRaises(build_controller.ObservationError):
            self.remote.agent(self.record)  # Never answered: stopped.
        ack = self.remote.bot("Taking a look!")
        self.remote.push("Add one\n\nRequest ID: " + self.rid())
        self.finish(ack)
        with self.assertRaises(build_controller.ObservationError) as held:
            self.remote.agent(self.record)
        self.assertIn("never answered the tag", str(held.exception))
        self.assertNotIn("published", self.remote.load()[LANE_AGENT]["runs"][0])

    def test_finish_without_the_id_never_seen_as_an_acknowledgement_is_not_re_requested(self):
        self.launch()
        self.finish(self.remote.bot("Taking a look!"), "Done.", rid=False)  # Edited before any tick saw it.
        comments = len(self.remote.comments)
        self.remote.agent(self.record)
        self.assertEqual(len(self.remote.comments), comments)  # Could be any Cursor comment: no guess.
        self.assertNotIn("rerequested", self.remote.load()[LANE_AGENT]["runs"][0])

    def test_finish_with_the_id_counts_after_the_tag_was_deleted(self):
        self.launch()
        ack = self.seen_ack()
        self.remote.push("Add one\n\nRequest ID: " + self.rid())
        self.remote.comments.pop(0)  # Someone deleted the controller's tag mid-run.
        self.finish(ack)
        self.assertEqual(self.remote.agent(self.record)["status"], "FINISHED")

    def test_a_finish_on_a_deleted_branch_stops_instead_of_publishing_no_head(self):
        self.launch()
        ack = self.seen_ack()
        self.remote.push("Add one\n\nRequest ID: " + self.rid())
        del self.remote.refs["cursor/togavsu-one-12345678"]  # The lane branch vanished while its pull request is open.
        self.finish(ack)
        with self.assertRaises(build_controller.ObservationError):
            self.remote.agent(self.record)
        run = self.remote.load()[LANE_AGENT]["runs"][0]
        self.assertNotIn("published", run)
        self.assertIn("is gone", run["stopped"]["reason"])

    def test_a_recreated_branch_after_publishing_is_not_credited(self):
        self.finished_run()
        published = self.remote.load()[LANE_AGENT]["runs"][0]["published"]["head"]
        del self.remote.refs["cursor/togavsu-one-12345678"]
        with self.assertRaises(build_controller.ObservationError):  # Open pull request, branch gone: stop.
            self.remote.agent(self.record)
        self.assertIn("is gone", self.remote.load()[LANE_AGENT]["runs"][0]["stopped"]["reason"])
        self.assertTrue(published)

    def test_a_branch_deleted_after_its_pull_request_closed_keeps_the_published_head(self):
        self.finished_run()
        published = self.remote.load()[LANE_AGENT]["runs"][0]["published"]["head"]
        self.remote.pulls[0]["state"] = "closed"
        del self.remote.refs["cursor/togavsu-one-12345678"]
        snapshot = self.remote.agent(self.record)
        self.assertEqual(snapshot["status"], "FINISHED")
        self.assertEqual(snapshot["validated_head"], published)

    def test_an_acknowledgement_finished_under_another_request_id_stops_the_run(self):
        self.launch()
        ack = self.seen_ack()
        self.remote.push("Add one\n\nRequest ID: " + self.rid())
        self.finish(ack, rid="run-00000000-0000-4000-8000-000000000000")
        with self.assertRaises(build_controller.ObservationError):
            self.remote.agent(self.record)
        self.assertIn("another request's ID", self.remote.load()[LANE_AGENT]["runs"][0]["stopped"]["reason"])

    def test_unseen_finish_without_the_id_is_re_requested_when_commits_carry_the_id(self):
        self.launch()
        self.remote.push("Add one\n\nRequest ID: " + self.rid())
        link = '\n\n<a href="https://cursor.com/agents/bc-de24b109-16ff-4651-812b-7aac77c6b7fa">Open</a>'
        self.finish(self.remote.bot("Taking a look!" + link), "Done." + link, rid=False)  # Edited before any tick saw it.
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")
        self.assertIn("rerequested", self.remote.load()[LANE_AGENT]["runs"][0])
        self.assertIn("does not carry this request's ID", self.remote.comments[-1]["body"])

    def test_unseen_bugbot_comment_is_not_taken_for_a_finish_after_a_partial_push(self):
        self.launch()
        self.remote.push("Start\n\nRequest ID: " + self.rid())  # Work started, not finished.
        self.remote.bot("Bugbot found 1 potential issue.", edited=True)  # No agent link: not an acknowledgement.
        comments = len(self.remote.comments)
        self.remote.agent(self.record)
        self.assertEqual(len(self.remote.comments), comments)
        self.assertNotIn("rerequested", self.remote.load()[LANE_AGENT]["runs"][0])

    def test_a_stop_saves_into_the_stored_registry_not_an_older_copy(self):
        self.launch()
        registry = self.remote.load()
        stale = registry[LANE_AGENT]
        fresh = self.remote.load()
        fresh["other-lane"] = {"runs": [{"id": "run-other"}]}
        self.remote.store(fresh)  # Another lane dispatched after the snapshot was taken.
        with self.assertRaises(build_controller.ObservationError):
            self.remote.tag_stop(stale, stale["runs"][0], "Test stop")
        saved = self.remote.load()
        self.assertIn("other-lane", saved)
        self.assertIn("stopped", saved[LANE_AGENT]["runs"][0])

    def finished_run(self):
        # The first tag answered, its commit pushed and its summary up: published.
        self.launch()
        ack = self.remote.bot("Taking a look!")
        self.remote.push("Add one\n\nRequest ID: " + self.rid())
        self.finish(ack)
        self.assertEqual(self.remote.agent(self.record)["status"], "FINISHED")

    def test_tag_carries_its_request_id_and_asks_cursor_to_echo_it(self):
        run_id = self.launch()["run"]["id"]
        tag = self.remote.comments[0]["body"]
        self.assertTrue(tag.startswith("@cursor Request ID: " + run_id + "\n\n"))
        self.assertIn("make it the last line of every commit message", tag)
        self.assertIn("`Request ID: " + run_id + "`", tag)
        self.assertEqual(build_controller.TAG_REQUEST.findall(tag), [run_id, run_id])

    def test_cursor_reply_drives_status_and_finish_marks_pr_ready(self):
        self.launch()
        ack = self.remote.bot("Taking a look!\n\n<a href=\"https://cursor.com/agents/bc-de24b109-16ff-4651-812b-7aac77c6b7fa\">Open</a>")
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")
        head = self.remote.push("Add the feature\n\nRequest ID: " + self.rid() + "\n\nCo-authored-by: Cursor <c@cursor.com>")
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")  # Pushed, summary not up yet.
        self.finish(ack, "Done. Added the feature.\n\nRequest ID: `" + self.rid() + "`", rid=False)
        snapshot = self.remote.agent(self.record)
        self.assertEqual(snapshot["status"], "FINISHED")
        build_controller.validate_snapshot(snapshot)
        self.assertEqual(self.remote.mutations, [{"id": "PR_41"}])
        self.assertFalse(self.remote.pulls[0]["draft"])
        self.assertEqual(self.remote.load()[LANE_AGENT]["runs"][0]["published"]["head"], head)

    def test_finish_without_new_commits_leaves_draft_for_the_controller(self):
        self.launch()
        self.finish(self.remote.bot("Taking a look!"), "I could not finish.")
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")  # Its push may still be on the way.
        self.assertNotIn("published", self.remote.load()[LANE_AGENT]["runs"][0])
        self.age_finish()
        self.assertEqual(self.remote.agent(self.record)["status"], "FINISHED")
        self.assertTrue(self.remote.load()[LANE_AGENT]["runs"][0]["published"]["no_commits"])
        self.assertEqual(self.remote.mutations, [])
        self.assertTrue(self.remote.pulls[0]["draft"])  # The controller's draft follow-up tags Cursor again.

    def test_main_commits_brought_in_by_a_merge_need_no_request_id(self):
        self.launch()
        ack = self.remote.bot("Taking a look!")
        upstream = self.remote.push("Someone's work on main", main=True)  # No request ID: never Cursor's.
        self.remote.push("Merge main into the branch\n\nRequest ID: " + self.rid(), merge=upstream)
        self.remote.push("Add one\n\nRequest ID: " + self.rid())
        self.finish(ack)
        self.assertEqual(self.remote.agent(self.record)["status"], "FINISHED")

    def test_merge_commit_without_the_request_id_is_not_credited(self):
        self.launch()
        ack = self.remote.bot("Taking a look!")
        upstream = self.remote.push("Someone's work on main", main=True)
        merge = self.remote.push("Merge main into the branch", merge=upstream)  # A merge can change code too.
        self.remote.push("Add one\n\nRequest ID: " + self.rid())
        self.finish(ack)
        self.remote.agent(self.record)
        self.age_finish()
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")
        self.assertIn(merge, self.remote.comments[-1]["body"])  # Re-requested by the merge's hash.

    def test_reply_without_an_ack_or_id_is_kept_and_the_tag_is_held_until_the_operator_acts(self):
        self.launch()
        self.remote.bot("Unable to authenticate your request. Please make sure to connect your GitHub account to Cursor.")
        self.assertEqual(self.remote.agent(self.record)["status"], "CREATING")
        entry = self.remote.load()[LANE_AGENT]["runs"][0]
        self.assertIn("Unable to authenticate", entry["unlinked_reply"]["reply"])
        registry = self.remote.load()
        registry[LANE_AGENT]["runs"][0]["dispatched_at"] = "2026-12-13T00:00:00+00:00"
        self.remote.store(registry)
        with self.assertRaises(build_controller.ObservationError) as held:
            self.remote.agent(self.record)  # The tag is on the pull request: the worker slot stays held.
        self.assertIn("--rehome", str(held.exception))
        self.assertTrue(self.remote.load()[LANE_AGENT]["runs"][0]["lost"])
        with self.assertRaises(build_controller.DispatchRefused) as refused:
            self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "Try again."}})
        self.assertTrue(refused.exception.halt)

    def test_reply_carrying_an_earlier_requests_id_does_not_answer_a_new_tag(self):
        self.finished_run()
        first = self.rid()
        self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "Fix the failing test."}})
        self.remote.bot("One more note on the earlier work.\n\nRequest ID: " + first)
        self.assertEqual(self.remote.agent(self.record)["status"], "CREATING")
        self.assertNotIn("answered", self.remote.load()[LANE_AGENT]["runs"][-1])
        self.remote.bot("Taking a look!")
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")

    def test_summary_carrying_another_requests_id_does_not_finish_this_run(self):
        self.launch()
        self.remote.bot("Taking a look!")
        self.remote.bot("Finished.\n\nRequest ID: run-11111111-2222-4333-8444-555555555555", edited=True)
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")
        self.assertNotIn("rerequested", self.remote.load()[LANE_AGENT]["runs"][0])

    def test_commit_carrying_another_requests_id_stops_for_the_operator(self):
        self.launch()
        ack = self.remote.bot("Taking a look!")
        self.remote.push("Late work\n\nRequest ID: run-11111111-2222-4333-8444-555555555555")
        self.remote.push("Add one\n\nRequest ID: " + self.rid())
        self.finish(ack)
        with self.assertRaises(build_controller.ObservationError) as held:
            self.remote.agent(self.record)
        self.assertIn("another request's ID", str(held.exception))
        self.assertNotIn("published", self.remote.load()[LANE_AGENT]["runs"][0])

    def test_unanswered_tag_holds_its_slot_after_the_grace_period(self):
        self.launch()
        registry = self.remote.load()
        registry[LANE_AGENT]["runs"][0]["dispatched_at"] = "2026-12-13T00:00:00+00:00"
        self.remote.store(registry)
        with self.assertRaises(build_controller.ObservationError):
            self.remote.agent(self.record)
        self.assertTrue(self.remote.load()[LANE_AGENT]["runs"][0]["lost"])

    def test_tag_never_posted_is_an_error_that_frees_its_slot(self):
        self.launch()
        registry = self.remote.load()
        run = registry[LANE_AGENT]["runs"][0]
        for key in ("comment_id", "tag_posted"):
            run.pop(key)
        run.update(state="dispatch_failed")
        self.remote.store(registry)
        self.remote.comments.clear()
        self.assertEqual(self.remote.agent(self.record)["status"], "ERROR")

    def test_follow_up_tags_only_the_new_instruction(self):
        self.finished_run()
        run_id = self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "Fix the failing test."}})["run"]["id"]
        tag = self.remote.comments[-1]["body"]
        self.assertIn("Fix the failing test.", tag)
        self.assertNotIn("Implement Togavsu assignment one.", tag)
        self.assertTrue(tag.startswith("@cursor Request ID: " + run_id))
        self.assertEqual(len(self.remote.pulls), 1)  # Same pull request, no second branch.
        self.assertEqual(self.remote.agent(self.record)["status"], "CREATING")
        self.assertEqual(self.remote.agent(self.record)["run_id"], run_id)

    def test_retried_first_tag_refuses_a_branch_moved_off_the_start_commit(self):
        self.remote.comment_error = "gh: Forbidden (HTTP 403)"
        with self.assertRaises(build_controller.DispatchRefused):
            self.launch()  # The tag was refused: nothing posted, the draft pull request and start commit remain.
        self.remote.comment_error = None
        self.remote.push("Pushed before any tag\n\nRequest ID: run-00000000-0000-4000-8000-000000000000")
        with self.assertRaises(build_controller.DispatchRefused) as refused:
            self.launch()
        self.assertTrue(refused.exception.halt)
        self.assertIn("no request ID check covered", str(refused.exception))
        self.assertFalse([c for c in self.remote.comments if c["body"].startswith("@cursor")])

    def test_retried_first_tag_refuses_a_closed_pull_request(self):
        self.remote.comment_error = "gh: Forbidden (HTTP 403)"
        with self.assertRaises(build_controller.DispatchRefused):
            self.launch()
        self.remote.comment_error = None
        self.remote.pulls[0]["state"] = "closed"  # The integration lead closed the draft before retiring the lane.
        with self.assertRaises(build_controller.DispatchRefused) as refused:
            self.launch()
        self.assertTrue(refused.exception.halt)
        self.assertIn("is closed", str(refused.exception))
        self.assertFalse([c for c in self.remote.comments if c["body"].startswith("@cursor")])

    def test_a_fresh_summary_waits_for_a_final_push_before_publishing(self):
        self.launch()
        ack = self.seen_ack()
        self.remote.push("Part one\n\nRequest ID: " + self.rid())
        fresh = dt.datetime.now(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        self.finish(ack, at=fresh)  # Summary up between pushes.
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")
        self.assertNotIn("published", self.remote.load()[LANE_AGENT]["runs"][0])
        self.remote.push("Part two\n\nRequest ID: " + self.rid())
        ack["updated_at"] = "2026-12-14T00:50:00Z"  # Fifteen minutes on.
        self.assertEqual(self.remote.agent(self.record)["status"], "FINISHED")
        self.assertEqual(self.remote.load()[LANE_AGENT]["runs"][0]["published"]["head"], self.remote.refs["cursor/togavsu-one-12345678"])

    def test_follow_up_links_the_assignment_tag_it_points_to(self):
        self.finished_run()
        first = self.remote.comments[0]["id"]
        self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "Fix the failing test."}})
        self.assertIn("#issuecomment-" + str(first), self.remote.comments[-1]["body"])

    def test_follow_up_resends_the_assignment_when_its_tag_was_deleted(self):
        self.finished_run()
        self.remote.comments.pop(0)  # The tag that carried the assignment is gone.
        self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "Fix the failing test."}})
        tag = self.remote.comments[-1]["body"]
        self.assertIn("Implement Togavsu assignment one.", tag)
        self.assertIn("Fix the failing test.", tag)
        self.assertTrue(self.remote.load()[LANE_AGENT]["runs"][-1]["full"])

    def test_follow_ups_after_a_resent_assignment_link_the_resent_tag(self):
        self.finished_run()
        self.remote.comments.pop(0)  # The first assignment tag is gone, so the next tag carries it all again.
        self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "Fix the failing test."}})
        resent = self.remote.comments[-1]
        registry = self.remote.load()
        registry[LANE_AGENT]["runs"][-1]["published"] = {"head": self.remote.refs["cursor/togavsu-one-12345678"], "time": "x"}
        self.remote.store(registry)
        self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "Fix the lint."}})
        tag = self.remote.comments[-1]["body"]
        self.assertIn("#issuecomment-" + str(resent["id"]), tag)
        self.assertNotIn("Implement Togavsu assignment one.", tag)
        self.assertFalse(self.remote.load()[LANE_AGENT]["runs"][-1]["full"])

    def test_one_re_request_asks_for_the_summary_and_the_commit_ids_together(self):
        self.launch()
        ack = self.seen_ack()
        sha = self.remote.push("Add one")  # No request ID on the commit either.
        self.finish(ack, rid=False)
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")
        ask = self.remote.comments[-1]["body"]
        self.assertIn("does not carry this request's ID", ask)
        self.assertIn(sha, ask)
        self.assertIn("Covers:", ask)
        self.remote.push("Cover\n\nCovers: " + sha + "\n\nRequest ID: " + self.rid())
        self.remote.bot("Done.\n\nRequest ID: " + self.rid(), edited=True)
        self.age_finish()
        self.assertEqual(self.remote.agent(self.record)["status"], "FINISHED")

    def test_lost_comment_response_is_found_by_its_marker(self):
        self.remote.comment_error = "gh: connection reset"
        with self.assertRaises(RuntimeError):
            self.launch()
        self.remote.comment_error = None
        entry = self.remote.load()[LANE_AGENT]["runs"][0]
        self.remote.comments.append({"id": 1000, "user": {"login": "pattalkslaw-del"}, "created_at": "2026-12-14T00:14:08Z",
            "updated_at": "2026-12-14T00:14:08Z", "body": "@cursor x\n\n<!-- togavsu-lane-run: " + entry["id"] + " -->"})
        self.assertEqual(self.remote.agent(self.record)["status"], "CREATING")
        self.assertEqual(self.remote.load()[LANE_AGENT]["runs"][0]["comment_id"], 1000)
        self.assertEqual(entry["base"], "e" * 40)  # Saved before the comment POST.
        self.remote.bot("Done, nothing to change.\n\nRequest ID: " + entry["id"], edited=True)
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")
        self.age_finish()
        self.assertEqual(self.remote.agent(self.record)["status"], "FINISHED")
        self.assertEqual(self.remote.mutations, [])  # No commits, so the draft stays for the controller's follow-up.
        self.assertTrue(self.remote.pulls[0]["draft"])

    def test_refused_first_tag_leaves_no_agent_and_the_retry_sends_the_current_assignment(self):
        self.remote.comment_error = "gh: Forbidden (HTTP 403)"
        with self.assertRaises(build_controller.DispatchRefused):
            self.launch()
        with self.assertRaises(AgentNotFound):  # Nothing was sent, so the launch is retried.
            self.remote.agent(self.record)
        kept = self.remote.load()[LANE_AGENT]
        self.assertEqual((kept["runs"], kept["worker"], kept["pr"]), ([], "cursor-tag", 41))

        self.remote.comment_error = None
        self.remote.cursor("POST", "/agents", {"agentId": LANE_AGENT, "name": "Togavsu one",
            "prompt": {"text": "Implement the shortened assignment one."},
            "repos": [{"url": "https://github.com/CharitonMedia/togavsu", "startingRef": self.base}]})
        self.assertIn("Implement the shortened assignment one.", self.remote.comments[-1]["body"])
        self.assertNotIn("Implement Togavsu assignment one.", self.remote.comments[-1]["body"])
        self.assertEqual(self.remote.load()[LANE_AGENT]["assignment"], "Implement the shortened assignment one.")
        self.assertEqual(len(self.remote.pulls), 1)  # Same branch and pull request as the refused attempt.
        self.assertEqual(len([c for c in self.remote.calls if c[:2] == ("POST", "git/refs")]), 1)

    def test_bot_comment_without_an_id_after_the_ack_does_not_fail_the_run(self):
        self.launch()
        ack = self.remote.bot("Taking a look!")
        self.remote.bot("Bugbot review summary with no request ID.")
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")
        self.remote.push("Add one\n\nRequest ID: " + self.rid())
        self.finish(ack)
        self.assertEqual(self.remote.agent(self.record)["status"], "FINISHED")

    def test_summary_without_the_id_gets_one_re_request_then_stops(self):
        self.launch()
        self.finish(self.seen_ack(), "Done.", rid=False)
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")  # Never credited without the ID.
        rerequest = self.remote.comments[-1]
        self.assertTrue(rerequest["body"].startswith("@cursor Request ID: " + self.rid()))
        self.assertIn("<!-- togavsu-lane-rerequest: " + self.rid() + " -->", rerequest["body"])
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")
        self.assertEqual(len([c for c in self.remote.comments if "rerequest" in c["body"]]), 1)  # Asked once.
        self.finish(self.seen_ack(), "Done again.", rid=False)
        with self.assertRaises(build_controller.ObservationError) as held:
            self.remote.agent(self.record)
        self.assertIn("without request ID", str(held.exception))

    def test_re_requested_summary_with_the_id_finishes_the_run(self):
        self.launch()
        self.remote.push("Add one\n\nRequest ID: " + self.rid())
        self.finish(self.seen_ack(), "Done.", rid=False)
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")
        self.finish(self.remote.bot("Taking a look!"), "Done, it was this request's work.")
        self.assertEqual(self.remote.agent(self.record)["status"], "FINISHED")
        self.assertFalse(self.remote.pulls[0]["draft"])

    def test_commit_without_the_id_gets_one_re_request_and_a_covering_commit_finishes(self):
        self.launch()
        ack = self.remote.bot("Taking a look!")
        bare = self.remote.push("Add one")
        self.finish(ack)
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")  # Its tagged commit may still come.
        self.assertNotIn("rerequested", self.remote.load()[LANE_AGENT]["runs"][0])
        self.age_finish()
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")
        rerequest = self.remote.comments[-1]["body"]
        self.assertIn(bare, rerequest)
        self.assertIn("Do not rewrite history", rerequest)
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")  # The earlier summary no longer counts.
        ack = self.remote.bot("Taking a look!")
        self.remote.push("Cover the earlier commit\n\nCovers: " + bare + "\n\nRequest ID: " + self.rid())
        self.finish(ack)
        self.assertEqual(self.remote.agent(self.record)["status"], "FINISHED")
        self.assertFalse(self.remote.pulls[0]["draft"])

    def test_commit_still_without_the_id_after_its_re_request_stops(self):
        self.launch()
        ack = self.remote.bot("Taking a look!")
        self.remote.push("Add one")
        self.finish(ack)
        self.remote.agent(self.record)
        self.age_finish()
        self.remote.agent(self.record)  # Re-requested.
        self.finish(self.remote.bot("Taking a look!"), "Nothing more to add.")
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")
        self.age_finish()
        with self.assertRaises(build_controller.ObservationError) as held:
            self.remote.agent(self.record)
        self.assertIn("still lacks request ID", str(held.exception))
        self.assertNotIn("published", self.remote.load()[LANE_AGENT]["runs"][0])

    def test_unanswered_re_request_stops_for_the_operator(self):
        self.launch()
        self.finish(self.seen_ack(), "Done.", rid=False)
        self.remote.agent(self.record)
        registry = self.remote.load()
        registry[LANE_AGENT]["runs"][0]["rerequested"]["time"] = "2026-12-13T00:00:00+00:00"
        self.remote.store(registry)
        with self.assertRaises(build_controller.ObservationError) as held:
            self.remote.agent(self.record)
        self.assertIn("never answered the re-request", str(held.exception))

    def test_branch_that_no_longer_builds_on_the_runs_base_stops(self):
        self.launch()
        ack = self.remote.bot("Taking a look!")
        self.remote.refs["cursor/togavsu-one-12345678"] = "f" * 40  # Rewritten: not a descendant of the base.
        self.finish(ack)
        with self.assertRaises(build_controller.ObservationError) as held:
            self.remote.agent(self.record)
        self.assertIn("no longer builds on", str(held.exception))

    def test_published_run_stays_finished_when_its_comments_disappear(self):
        self.finished_run()
        self.remote.comments.clear()  # Tag and summary deleted after the run was published.
        snapshot = self.remote.agent(self.record)
        self.assertEqual(snapshot["status"], "FINISHED")
        build_controller.validate_snapshot(snapshot)

    def test_no_tag_is_posted_past_an_unanswered_one(self):
        self.launch()
        registry = self.remote.load()
        registry[LANE_AGENT]["runs"][0]["dispatched_at"] = "2026-12-13T00:00:00+00:00"
        self.remote.store(registry)
        with self.assertRaises(build_controller.ObservationError):
            self.remote.agent(self.record)  # Lost: Cursor never answered, and the slot stays held.
        with self.assertRaises(build_controller.DispatchRefused) as refused:
            self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "Try again."}})
        self.assertTrue(refused.exception.halt)
        self.assertEqual(len(self.remote.comments), 1)
        self.assertEqual(len(self.remote.load()[LANE_AGENT]["runs"]), 1)

    def test_running_tag_whose_ack_is_gone_still_blocks_a_second_tag(self):
        self.launch()
        self.remote.bot("Taking a look!")
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")
        del self.remote.comments[1]  # The acknowledgement is gone while its agent may still be working.
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")  # Answered stays answered.
        with self.assertRaises(build_controller.DispatchRefused) as refused:
            self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "try again"}})
        self.assertTrue(refused.exception.halt)
        self.assertEqual([c for c in self.remote.comments if "try again" in c["body"]], [])

    def test_oversized_correction_is_a_known_refusal_with_no_run_recorded(self):
        self.finished_run()
        comments = len(self.remote.comments)
        with self.assertRaises(build_controller.DispatchRefused) as refused:
            self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "x" * 70_000}})
        self.assertTrue(refused.exception.halt)  # The follow-up clears its intent and stops: nothing to reconcile.
        self.assertIn("shorten the instruction", str(refused.exception))
        self.assertEqual(len(self.remote.load()[LANE_AGENT]["runs"]), 1)
        self.assertEqual(len(self.remote.comments), comments)

    def test_finish_posted_before_a_correction_push_on_a_ready_pr_waits_for_the_push(self):
        self.finished_run()
        self.assertFalse(self.remote.pulls[0]["draft"])  # Ready for review from here on.
        self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "Fix the failing test."}})
        self.finish(self.remote.bot("Taking a look!"), at="2026-12-14T00:59:00Z")
        # The summary is up but the correction push has not landed: the old head is not the run's result.
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")
        self.assertNotIn("published", self.remote.load()[LANE_AGENT]["runs"][-1])
        head = self.remote.push("Fix the test\n\nRequest ID: " + self.rid())  # The push lands.
        self.assertEqual(self.remote.agent(self.record)["status"], "FINISHED")
        self.assertEqual(self.remote.load()[LANE_AGENT]["runs"][-1]["published"]["head"], head)

    def test_tag_whose_post_response_was_lost_holds_its_slot_and_blocks_a_second_tag(self):
        self.remote.comment_error = "gh: connection reset"  # Ambiguous: GitHub may have taken the tag.
        with self.assertRaises(RuntimeError):
            self.launch()
        self.remote.comment_error = None
        registry = self.remote.load()
        self.assertTrue(registry[LANE_AGENT]["runs"][-1]["tag_posted"])
        registry[LANE_AGENT]["runs"][-1]["dispatched_at"] = "2026-12-13T00:00:00+00:00"
        self.remote.store(registry)
        with self.assertRaises(build_controller.ObservationError):
            self.remote.agent(self.record)  # Lost: no marker, no answer, yet the tag may be on the pull request.
        with self.assertRaises(build_controller.DispatchRefused) as refused:
            self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "try again"}})
        self.assertTrue(refused.exception.halt)
        self.assertEqual([c for c in self.remote.comments if "try again" in c["body"]], [])

    def test_operator_retires_an_empty_lane_on_any_worker(self):
        controller, spec = self.tag_controller()
        self.remote.store({LANE_AGENT: {"task": "one", "branch": "claude/togavsu-one-12345678", "starting_sha": self.base,
                                        "assignment": "Implement Togavsu assignment one.", "runs": [], "worker": "claude"}})
        controller.tasks["one"] = {"agent_id": LANE_AGENT, "starting_sha": self.base, "repair_count": 0,
                                   "halted": "Launch refused, nothing was sent: gh: Forbidden (HTTP 403)"}
        controller.rehome("one", "integration lead")
        self.assertNotIn("one", controller.tasks)
        self.assertIn("retired", self.remote.load()[LANE_AGENT])

    def test_tag_lane_notes_must_be_public_and_only_public_notes_are_posted(self):
        controller, spec = self.tag_controller()
        self.launch()
        controller.tasks["one"] = {"agent_id": LANE_AGENT, "starting_sha": self.base, "repair_count": 0}
        with self.assertRaises(ValueError) as private:
            controller.note("one", "integration lead", "Use the client's ledger at the firm")
        self.assertIn("--public", str(private.exception))
        controller.note("one", "integration lead", "Keep the migration reversible", public=True)
        record = controller.tasks["one"]
        record["operator_notes"].append({"time": "x", "operator": "lead", "text": "Private detail"})  # From before.
        prompt = build_controller.with_operator_notes(record, "Fix it.", public_only=controller.tag_lane(record))
        self.assertIn("Keep the migration reversible", prompt)
        self.assertNotIn("Private detail", prompt)
        self.assertIn("Private detail", build_controller.with_operator_notes(record, "Fix it."))

    def test_summary_naming_two_request_ids_does_not_finish_this_run(self):
        self.launch()
        ack = self.remote.bot("Taking a look!")
        self.remote.push("Add one\n\nRequest ID: " + self.rid())
        self.finish(ack, "Done for both.\n\nRequest ID: run-11111111-2222-4333-8444-555555555555")
        self.assertNotEqual(self.remote.agent(self.record)["status"], "FINISHED")
        self.assertNotIn("published", self.remote.load()[LANE_AGENT]["runs"][0])
        self.assertNotIn("answered", self.remote.load()[LANE_AGENT]["runs"][0])  # A two-ID reply answers nothing.
        registry = self.remote.load()
        registry[LANE_AGENT]["runs"][0]["dispatched_at"] = "2026-12-13T00:00:00+00:00"
        self.remote.store(registry)
        with self.assertRaises(build_controller.ObservationError) as held:
            self.remote.agent(self.record)  # Its deadline still runs.
        self.assertIn("never answered the tag", str(held.exception))

    def test_hash_mentioned_outside_a_covers_line_does_not_credit_a_commit(self):
        self.launch()
        ack = self.remote.bot("Taking a look!")
        bare = self.remote.push("Add one")
        self.remote.push("Follow-up to " + bare + "\n\nRequest ID: " + self.rid())
        self.finish(ack)
        self.remote.agent(self.record)
        self.age_finish()
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")
        self.assertIn(bare, self.remote.comments[-1]["body"])  # Re-requested: the mention is not a Covers: line.

    def test_generic_reply_does_not_answer_a_re_request(self):
        self.launch()
        self.finish(self.seen_ack(), "Done.", rid=False)
        self.remote.agent(self.record)
        self.remote.bot("Bugbot review summary with no request ID.")
        registry = self.remote.load()
        registry[LANE_AGENT]["runs"][0]["rerequested"]["time"] = "2026-12-13T00:00:00+00:00"
        self.remote.store(registry)
        with self.assertRaises(build_controller.ObservationError) as held:
            self.remote.agent(self.record)
        self.assertIn("never answered the re-request", str(held.exception))

    def test_push_after_publish_stops_the_lane_and_refuses_another_tag(self):
        self.finished_run()
        self.remote.push("Unrequested change")
        with self.assertRaises(build_controller.ObservationError) as held:
            self.remote.agent(self.record)
        self.assertIn("after its run was published", str(held.exception))
        comments = len(self.remote.comments)
        with self.assertRaises(build_controller.DispatchRefused) as refused:
            self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "Fix the failing test."}})
        self.assertTrue(refused.exception.halt)
        self.assertEqual((len(self.remote.comments), len(self.remote.load()[LANE_AGENT]["runs"])), (comments, 1))

    def test_merge_after_publish_stops_the_lane(self):
        self.finished_run()
        upstream = self.remote.push("Someone's work on main", main=True)
        self.remote.push("Merge branch 'main' into the lane branch", merge=upstream)  # GitHub's update-branch merge.
        with self.assertRaises(build_controller.ObservationError) as held:
            self.remote.agent(self.record)
        self.assertIn("after its run was published", str(held.exception))

    def test_main_commits_alone_after_publish_keep_the_run_finished(self):
        self.finished_run()
        self.remote.push("Someone's work on main", main=True)
        self.assertEqual(self.remote.agent(self.record)["status"], "FINISHED")
        self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "Fix the failing test."}})
        self.assertEqual(self.remote.agent(self.record)["status"], "CREATING")

    def test_tag_reads_the_branch_once_for_its_check_and_its_base(self):
        self.finished_run()
        reads, original = [], self.remote.branch_head
        def head(branch):
            reads.append(branch)
            if len(reads) == 2:  # A second read would see a push the check never saw.
                self.remote.push("Late unrequested change")
            return original(branch)
        self.remote.branch_head = head
        before = original(self.remote.load()[LANE_AGENT]["branch"])
        self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "Fix the failing test."}})
        self.assertEqual(len(reads), 1)
        self.assertEqual(self.remote.load()[LANE_AGENT]["runs"][-1]["base"], before)

    def test_edited_bugbot_comment_does_not_trigger_a_re_request(self):
        self.launch()
        self.remote.bot("Taking a look!")
        self.remote.agent(self.record)
        self.remote.bot("Bugbot review summary with no request ID.", edited=True)
        comments = len(self.remote.comments)
        self.assertEqual(self.remote.agent(self.record)["status"], "RUNNING")
        self.assertEqual(len(self.remote.comments), comments)
        self.assertNotIn("rerequested", self.remote.load()[LANE_AGENT]["runs"][0])

    def test_finished_snapshot_names_the_head_its_request_id_check_covered(self):
        self.finished_run()
        snapshot = self.remote.agent(self.record)
        self.assertEqual(snapshot["validated_head"], self.remote.load()[LANE_AGENT]["runs"][0]["published"]["head"])

    def tag_controller(self):
        plan = {"worker_backend": "cursor-tag", "max_implementation_agents": 4, "tasks": [
            {"id": "one", "depends_on": [], "owned_paths": ["internal/one/"]}]}
        controller = Controller(self.remote, plan, self.state)
        controller.occupied = 0
        return controller, plan["tasks"][0]

    def test_refused_launch_is_retried_then_halts_after_three(self):
        controller, spec = self.tag_controller()
        controller.tasks["one"] = {"agent_id": LANE_AGENT, "starting_sha": self.base, "repair_count": 0}
        self.remote.comment_error = "gh: Forbidden (HTTP 403)"
        controller.launch(spec, self.base)
        record = controller.tasks["one"]
        self.assertNotIn("submitted", record)
        self.assertIn("retrying", record["waiting"])
        self.assertEqual(controller.occupied, 0)
        controller.launch(spec, self.base)
        controller.launch(spec, self.base)
        self.assertIn("Launch refused, nothing was sent", record["halted"])
        self.assertEqual(len(self.remote.pulls), 1)  # Every retry reused the one pull request.

    def test_operator_retires_an_unanswered_tag_lane_only_once_its_pr_is_closed(self):
        controller, spec = self.tag_controller()
        self.launch()
        controller.tasks["one"] = {"agent_id": LANE_AGENT, "starting_sha": self.base, "submitted": True,
                                   "halted": "Dispatch refused, nothing was sent: Cursor never answered tag"}
        self.remote.pulls[0]["head"] = {"ref": "cursor/togavsu-one-12345678"}
        with self.assertRaises(ValueError) as still_open:
            controller.rehome("one", "integration lead")
        self.assertIn("Close pull request #41", str(still_open.exception))
        self.remote.pulls[0].update(state="closed", merged=True)
        with self.assertRaises(ValueError):
            controller.rehome("one", "integration lead")  # Merged work is never retired.
        self.remote.pulls[0].update(merged=False)
        working = self.remote.bot("Taking a look!")
        with self.assertRaises(ValueError) as live:
            controller.rehome("one", "integration lead")  # Closing the pull request does not stop Cursor.
        self.assertIn("still says it is taking a look", str(live.exception))
        self.remote.comments.remove(working)
        with self.assertRaises(ValueError) as gone:
            controller.rehome("one", "integration lead")  # The refusal saved it: its disappearance proves nothing.
        self.assertIn("may still be running", str(gone.exception))
        self.remote.comments.append(dict(working, body="Done."))  # Edited past "Taking a look": the agent stopped.
        controller.rehome("one", "integration lead")
        self.assertFalse([c for c in self.remote.comments if c["body"].startswith("@cursor")])  # Its open tag is gone.
        self.assertNotIn("one", controller.tasks)
        lane = self.remote.load()[LANE_AGENT]
        self.assertEqual((lane["retired"]["operator"], lane["retired"]["pr"]), ("integration lead", 41))
        self.assertIn("closed without merge", controller.state["events"][-1]["message"])
        self.assertEqual(self.remote.pick(self.remote.load()), "cursor-tag")

    def test_rehome_refuses_while_a_saved_acknowledgement_is_gone_or_still_looking(self):
        controller, spec = self.tag_controller()
        self.launch()
        ack = self.seen_ack()  # Saved on the run: Cursor started an agent.
        controller.tasks["one"] = {"agent_id": LANE_AGENT, "starting_sha": self.base, "submitted": True, "halted": "Stopped"}
        self.remote.pulls[0].update(head={"ref": "cursor/togavsu-one-12345678"}, state="closed", merged=False)
        self.remote.comments.remove(ack)  # The acknowledgement vanished; Cursor may still be running.
        with self.assertRaises(ValueError) as gone:
            controller.rehome("one", "integration lead")
        self.assertIn("may still be running", str(gone.exception))
        self.remote.comments.append(dict(ack, body="Done."))  # Edited past "Taking a look": the agent stopped.
        controller.rehome("one", "integration lead")
        self.assertNotIn("one", controller.tasks)

    def test_operator_retires_a_launch_refused_before_any_pull_request(self):
        controller, spec = self.tag_controller()
        self.remote.store({LANE_AGENT: {"task": "one", "branch": "cursor/togavsu-one-12345678", "starting_sha": self.base,
                                        "assignment": "Implement Togavsu assignment one.", "runs": [],
                                        "worker": "cursor-tag"}})
        controller.tasks["one"] = {"agent_id": LANE_AGENT, "starting_sha": self.base, "repair_count": 0,
                                   "halted": "Launch refused, nothing was sent: gh: Forbidden (HTTP 403)"}
        self.remote.pulls.append({"number": 41, "head": {"ref": "cursor/togavsu-one-12345678"}})
        with self.assertRaises(ValueError):
            controller.rehome("one", "integration lead")  # GitHub shows a pull request the record lacks.
        self.remote.pulls.clear()
        controller.rehome("one", "integration lead")
        self.assertNotIn("one", controller.tasks)
        self.assertEqual(self.remote.load()[LANE_AGENT]["retired"]["pr"], None)
        self.assertIn("before any pull request or tag", controller.state["events"][-1]["message"])

    def test_oversized_tag_sends_nothing(self):
        with self.assertRaises(build_controller.DispatchRefused) as refused:
            self.remote.cursor("POST", "/agents", {"agentId": LANE_AGENT, "name": "Togavsu one",
                "prompt": {"text": "x" * 70_000},
                "repos": [{"url": "https://github.com/CharitonMedia/togavsu", "startingRef": self.base}]})
        self.assertTrue(refused.exception.halt)
        self.assertEqual([c for c in self.remote.calls if c[0] == "POST"], [])

    def test_shares_split_new_lanes_by_weight(self):
        remote = FakeTagRemote(self.state, shares={"cursor-tag": 3, "claude": 1})
        remote.dispatch = lambda registry, agent_id, prompt: (remote.store(registry), "run-x")[1]
        picks = []
        for number in range(8):
            agent = "bc-%08d-1234-4234-8234-123456789abc" % number
            self.launch(remote, agent=agent, task="t" + str(number))
            picks.append(remote.load()[agent]["worker"])
        self.assertEqual(picks.count("cursor-tag"), 6)
        self.assertEqual(picks.count("claude"), 2)
        self.assertEqual(picks[0], "cursor-tag")
        self.assertTrue(remote.load()["bc-00000001-1234-4234-8234-123456789abc"]["branch"].startswith(
            ("cursor/togavsu-", "claude/togavsu-")))

    def test_refused_first_tag_keeps_its_worker_while_another_lane_launches(self):
        remote = FakeTagRemote(self.state, shares={"cursor-tag": 1, "claude": 1})
        remote.comment_error = "gh: Forbidden (HTTP 403)"
        with self.assertRaises(build_controller.DispatchRefused):
            self.launch(remote)
        remote.comment_error = None
        other = "bc-00000002-1234-4234-8234-123456789abc"
        real = remote.dispatch
        remote.dispatch = lambda registry, agent_id, prompt: (remote.store(registry), "run-x")[1]
        self.launch(remote, agent=other, task="two")
        self.assertEqual(remote.load()[other]["worker"], "claude")  # The kept Cursor lane still counts.
        remote.dispatch = real
        self.launch(remote)
        kept = remote.load()[LANE_AGENT]
        self.assertEqual((kept["worker"], kept["pr"], len(kept["runs"])), ("cursor-tag", 41, 1))
        self.assertEqual(len(remote.pulls), 1)  # No second draft or branch for the same assignment.

    def test_older_lanes_do_not_count_toward_shares(self):
        (self.state / "lane-agents.json").write_text(json.dumps({"bc-old": {"worker": "claude", "runs": []}}))
        remote = FakeTagRemote(self.state, shares={"cursor-tag": 1, "claude": 1})
        self.assertEqual(remote.pick(remote.load()), "cursor-tag")

    def test_plan_selects_cursor_tag_with_shares(self):
        select = build_controller.select_remote
        tag = select({"worker_backend": "cursor-tag", "worker_shares": {"cursor-tag": 3, "claude": 1}}, self.state)
        self.assertEqual((tag.worker, tag.shares, tag.model), ("cursor-tag", {"cursor-tag": 3, "claude": 1}, None))
        self.assertEqual(select({"worker_backend": "cursor-tag"}, self.state).shares, {"cursor-tag": 1})
        mixed = select({"worker_backend": "cursor-tag", "codex_model": "gpt-6.2-sol",
                        "worker_shares": {"cursor-tag": 3, "claude": 1, "codex": 1}}, self.state)
        self.assertEqual((mixed.codex_model, mixed.model), ("gpt-6.2-sol", None))
        for plan in ({"worker_backend": "cursor-tag", "worker_shares": {"claude": 1}},
                     {"worker_backend": "cursor-tag", "worker_shares": {"cursor-tag": 0}},
                     {"worker_backend": "cursor-tag", "worker_shares": {"cursor-tag": 1, "codex": 1}},
                     {"worker_backend": "cursor-cloud", "worker_shares": {"cursor-tag": 1}}):
            with self.subTest(plan=plan), self.assertRaises(ValueError):
                select(plan, self.state)


class LaneDispatchValidationTests(unittest.TestCase):
    """Runs the Validate dispatch step of the protected lane workflow."""

    def validate(self, worker):
        text = (Path(__file__).resolve().parents[1] / ".github/workflows/lane-agent.yml").read_text()
        step = text[text.index("- name: Validate dispatch"):]
        body = step[step.index("<<'PY'\n") + len("<<'PY'\n"):]
        lines = body[:body.index("\n          PY\n")].splitlines()
        script = "\n".join(l[10:] for l in lines)
        env = dict(os.environ, LANE_AGENT=LANE_AGENT, LANE_RUN="run-12345678-1234-4234-8234-123456789abc",
                   LANE_TASK="one", LANE_BRANCH="claude/togavsu-one-12345678", LANE_BASE="a" * 40,
                   LANE_WORKER=worker, LANE_MODEL="gpt-6.2-sol", GITHUB_ACTOR="pattalkslaw-del",
                   GITHUB_REF="refs/heads/main", GITHUB_RUN_ATTEMPT="1")
        return subprocess.run([sys.executable, "-I", "-c", script], env=env, capture_output=True, text=True)

    def test_codex_lanes_run_inside_codex_sandbox_with_the_sign_in_hidden(self):
        self.assertNotEqual(self.validate("claude").returncode, 0)
        self.assertNotEqual(self.validate("codex").returncode, 0)
        text = (Path(__file__).resolve().parents[1] / ".github/workflows/lane-agent.yml").read_text()
        self.assertNotIn("--dangerously-bypass-approvals-and-sandbox", text)
        check = text[text.index("- name: Check Codex sign-in"):text.index("- name: Start Postgres for Codex")]
        profile = check[check.index("cat > \"$CODEX_HOME/config.toml\" <<EOF"):check.index("\n          EOF\n")]
        self.assertIn('default_permissions = "lane"', profile)
        self.assertIn('approval_policy = "never"', profile)
        for feature in ("apps", "plugins", "remote_plugin", "browser_use"):
            self.assertIn(feature + " = false", profile)  # No ChatGPT connectors or plugins inside a lane.
        self.assertIn('":minimal" = "read"', profile)
        self.assertNotIn("CODEX_HOME", profile.split("\n", 1)[1])  # The sign-in is never a sandbox path.
        self.assertNotIn('"$RUNNER_TEMP" =', profile)  # Only its scratch and output folders are.
        self.assertIn("No MCP servers configured", check)
        run = text[text.index("- name: Run assignment"):text.index("- name: Stop Postgres for Codex")]
        self.assertIn("codex exec --strict-config", run)
        self.assertNotIn("--ignore-user-config", run)  # It would drop the lane profile and run read-only, unsandboxed.
        self.assertIn("GH_TOKEN: ${{ inputs.worker != 'codex' && github.token || '' }}", run)


    def test_every_workflow_python_runs_isolated_so_a_checked_out_module_cannot_load(self):
        text = (Path(__file__).resolve().parents[1] / ".github/workflows/lane-agent.yml").read_text()
        for match in re.finditer(r"python3(?= )(?! -I )", text):
            self.fail("non-isolated python3 at offset %d" % match.start())
        step = text[text.index("- name: Prepare assignment"):text.index("- name: Run assignment")]
        body = step[step.rindex("<<'PY'\n") + len("<<'PY'\n"):]
        script = "\n".join(l[10:] for l in body[:body.index("\n          PY\n")].splitlines())
        with tempfile.TemporaryDirectory() as temp:
            checkout, runner = Path(temp) / "checkout", Path(temp) / "runner"
            checkout.mkdir()
            (runner / "lane-out").mkdir(parents=True)
            marker = Path(temp) / "shadowed"
            # A follow-up checks out the worker's earlier head, which could carry a module named like a standard one.
            (checkout / "base64.py").write_text("import pathlib\npathlib.Path(%r).write_text('ran')\n" % str(marker))
            env = dict(os.environ, RUNNER_TEMP=str(runner), LANE_TASK="one", LANE_BRANCH="codex/togavsu-one-12345678",
                       LANE_BASE="a" * 40, LANE_WORKER="codex",
                       PROMPT_Z=base64.b64encode(zlib.compress(b"Build it.")).decode())
            result = subprocess.run([sys.executable, "-I", "-c", script], cwd=checkout, env=env, capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertFalse(marker.exists())
            self.assertTrue((runner / "lane-out" / "prompt.md").read_text().endswith("Build it."))


class CodexLaneCommitTests(unittest.TestCase):
    """Runs the step that commits a Codex lane's work: code first, then reports naming that code commit."""

    @staticmethod
    def fingerprint_script(temp):
        # The tree fingerprint helper as the Prepare assignment step writes it.
        text = (Path(__file__).resolve().parents[1] / ".github/workflows/lane-agent.yml").read_text()
        body = text[text.index("<<'FP'\n") + len("<<'FP'\n"):]
        path = Path(temp) / "lane-tree-fingerprint.py"
        path.write_text("\n".join(l[10:] for l in body[:body.index("\n          FP\n")].splitlines()) + "\n")
        return path

    def commit_env(self, temp):
        runner = Path(temp) / "runner"
        (runner / "lane-out").mkdir(parents=True, exist_ok=True)
        return dict(os.environ, LANE_TASK="one", RUNNER_TEMP=str(runner), LANE_TREE_FP=str(self.fingerprint_script(temp)))

    def tree_line(self, temp, repo):
        result = subprocess.run([sys.executable, "-I", str(self.fingerprint_script(temp))], cwd=repo, check=True,
                                capture_output=True, text=True)
        return result.stdout.strip()

    def test_reports_naming_the_tested_commit_go_in_a_report_only_commit_after_the_code(self):
        text = (Path(__file__).resolve().parents[1] / ".github/workflows/lane-agent.yml").read_text()
        step = text[text.index("- name: Run assignment"):text.index("- name: Stop Postgres for Codex")]
        body = step[step.index("<<'PY'\n") + len("<<'PY'\n"):]
        script = "\n".join(l[10:] for l in body[:body.index("\n          PY\n")].splitlines())
        with tempfile.TemporaryDirectory() as temp:
            repo, out = Path(temp) / "repo", Path(temp) / "code-sha.txt"
            subprocess.run(["git", "init", "-q", str(repo)], check=True)
            run = lambda *a: subprocess.run(["git", "-C", str(repo)] + list(a), check=True, capture_output=True,
                                            text=True).stdout.strip()
            for key, value in (("user.email", "t@example.com"), ("user.name", "t")):
                run("config", key, value)
            (repo / "README").write_text("base\n")
            run("add", "README")
            run("commit", "-q", "-m", "base")
            (repo / "code.go").write_text("package x\n")
            fixture = 'const placeholder = "LANE_COMMIT_SHA"\n'
            (repo / "fixture_test.go").write_text(fixture)  # Source naming the literal is code, kept byte for byte.
            reports = repo / "docs" / "build" / "reports"
            reports.mkdir(parents=True)
            outside = Path(temp) / "outside.txt"
            outside.write_text("LANE_COMMIT_SHA stays\n")
            (repo / "link.txt").symlink_to(outside)
            line = self.tree_line(temp, repo)  # Taken after the tests, before the reports are written.
            (reports / "report.json").write_text('{"tested": "LANE_COMMIT_SHA", "tree": "' + line + '"}\n')
            result = subprocess.run([sys.executable, "-I", "-c", script, str(out)], cwd=repo,
                                    env=self.commit_env(temp), capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            code = out.read_text()
            self.assertEqual(run("rev-parse", "HEAD~1"), code)
            self.assertEqual(run("show", "--name-only", "--format=", code).split(),
                             ["code.go", "fixture_test.go", "link.txt"])
            self.assertEqual(run("show", "--name-only", "--format=", "HEAD").split(), ["docs/build/reports/report.json"])
            self.assertEqual(json.loads((reports / "report.json").read_text())["tested"], code)
            self.assertEqual((repo / "fixture_test.go").read_text(), fixture)
            self.assertEqual(run("show", code + ":fixture_test.go") + "\n", fixture)
            self.assertEqual(outside.read_text(), "LANE_COMMIT_SHA stays\n")  # Links are never written through.


    def test_a_result_edited_after_its_tested_tree_is_withheld(self):
        text = (Path(__file__).resolve().parents[1] / ".github/workflows/lane-agent.yml").read_text()
        step = text[text.index("- name: Run assignment"):text.index("- name: Stop Postgres for Codex")]
        body = step[step.index("<<'PY'\n") + len("<<'PY'\n"):]
        script = "\n".join(l[10:] for l in body[:body.index("\n          PY\n")].splitlines())
        with tempfile.TemporaryDirectory() as temp:
            repo, out = Path(temp) / "repo", Path(temp) / "code-sha.txt"
            subprocess.run(["git", "init", "-q", str(repo)], check=True)
            run = lambda *a: subprocess.run(["git", "-C", str(repo)] + list(a), check=True, capture_output=True,
                                            text=True).stdout.strip()
            for key, value in (("user.email", "t@example.com"), ("user.name", "t")):
                run("config", key, value)
            (repo / "README").write_text("base\n")
            run("add", "README")
            run("commit", "-q", "-m", "base")
            (repo / "code.go").write_text("package x\n")
            env = self.commit_env(temp)
            line = self.tree_line(temp, repo)
            (Path(env["RUNNER_TEMP"]) / "lane-out" / "pr-body.md").write_text("Tested LANE_COMMIT_SHA.\n" + line + "\n")
            (repo / "code.go").write_text("package x\n\nfunc Untested() {}\n")  # Edited after the tests ran.
            result = subprocess.run([sys.executable, "-I", "-c", script, str(out)], cwd=repo, env=env,
                                    capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("tested tree does not match", result.stderr)
            self.assertEqual(run("ls-files"), "README")
            self.assertFalse(out.exists())
            (Path(env["RUNNER_TEMP"]) / "lane-out" / "pr-body.md").write_text("Tested LANE_COMMIT_SHA.\n" + self.tree_line(temp, repo) + "\n")
            result = subprocess.run([sys.executable, "-I", "-c", script, str(out)], cwd=repo, env=env,
                                    capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)

    def test_an_embedded_repository_is_refused_before_anything_is_staged(self):
        text = (Path(__file__).resolve().parents[1] / ".github/workflows/lane-agent.yml").read_text()
        step = text[text.index("- name: Run assignment"):text.index("- name: Stop Postgres for Codex")]
        body = step[step.index("<<'PY'\n") + len("<<'PY'\n"):]
        script = "\n".join(l[10:] for l in body[:body.index("\n          PY\n")].splitlines())
        with tempfile.TemporaryDirectory() as temp:
            repo, out = Path(temp) / "repo", Path(temp) / "code-sha.txt"
            subprocess.run(["git", "init", "-q", str(repo)], check=True)
            run = lambda *a: subprocess.run(["git", "-C", str(repo)] + list(a), check=True, capture_output=True,
                                            text=True).stdout.strip()
            for key, value in (("user.email", "t@example.com"), ("user.name", "t")):
                run("config", key, value)
            (repo / "README").write_text("base\n")
            run("add", "README")
            run("commit", "-q", "-m", "base")
            subprocess.run(["git", "init", "-q", str(repo / "vendor" / "nested")], check=True)
            result = subprocess.run([sys.executable, "-I", "-c", script, str(out)], cwd=repo,
                                    env=self.commit_env(temp), capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("embedded repository", result.stderr)
            self.assertEqual(run("ls-files"), "README")  # Nothing staged or committed.
            self.assertFalse(out.exists())
        self.assertIn('"--ignore-submodules=all"', text[text.index("- name: Package result"):])


class LaneWorkflowCacheTests(unittest.TestCase):
    def test_lane_jobs_save_no_shared_go_cache(self):
        # The worker writes the Go caches; a saved Actions cache would hand its content to trusted CI runs.
        text = (Path(__file__).resolve().parents[1] / ".github/workflows/lane-agent.yml").read_text()
        steps = re.findall(r"- uses: actions/setup-go@[0-9a-f]+\n((?:\s{8,}.*\n)+)", text)
        self.assertTrue(steps)
        for step in steps:
            self.assertRegex(step, r"\n\s+cache: false\n")
        self.assertNotIn("actions/cache", text)


class LanePackageScanTests(unittest.TestCase):
    """Runs the Package result step of the protected lane workflow against a local repository."""

    # A piece of a real repository secret still withholds the whole result.
    TOKEN = "sk-ant-oat01-" + "Q" * 48
    CURSOR = "crsr" + "_" + "ab12" * 16

    def setUp(self):
        text = (Path(__file__).resolve().parents[1] / ".github/workflows/lane-agent.yml").read_text()
        step = text[text.index("- name: Package result"):]
        # The scanner runs isolated, and holds only the credential of the worker that ran.
        self.assertIn("python3 -I - <<'PY'\n", step)
        self.assertIn("SECRET_GATEWAY: ${{ startsWith(inputs.task, 'pr-') && steps.scoped.outputs.token || (!startsWith(inputs.task, 'pr-') && secrets.TOGAVSU_BUILD_GATEWAY_TOKEN) || '' }}", step)
        self.assertNotIn("secrets.CURSOR_API_KEY", step)
        self.assertNotIn("secrets.CLAUDE_CODE_OAUTH_TOKEN", step)
        start = step.index("python3 -I - <<'PY'\n") + len("python3 -I - <<'PY'\n")
        lines = []
        for line in step[start:].splitlines():
            if line.strip() == "PY":
                break
            lines.append(line)
        indent = min(len(l) - len(l.lstrip()) for l in lines if l.strip())
        self.script = "\n".join(l[indent:] for l in lines)
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.repo = Path(self.temp.name) / "repo"
        self.runner = Path(self.temp.name) / "runner"
        self.runner.mkdir()
        subprocess.run(["git", "init", "-q", str(self.repo)], check=True)
        for key, value in (("user.email", "t@example.com"), ("user.name", "t")):
            self.git("config", key, value)
        self.commit("README", "base\n")
        self.base = self.git("rev-parse", "HEAD")
        self.git("checkout", "-q", "-b", "lane")

    def git(self, *args):
        return subprocess.run(["git", "-C", str(self.repo)] + list(args), check=True, capture_output=True, text=True).stdout.strip()

    def commit(self, name, text):
        path = self.repo / name
        if text is None:
            path.unlink()
            self.git("rm", "-q", name)
        else:
            path.write_bytes(text) if isinstance(text, bytes) else path.write_text(text)
            self.git("add", name)
        self.git("commit", "-q", "-m", "change " + name)

    def package(self, **extra):
        env = dict(os.environ, RUNNER_TEMP=str(self.runner), LANE_BASE=self.base, LANE_AGENT=LANE_AGENT,
                   LANE_RUN="run-1", LANE_TASK="one", LANE_BRANCH="claude/togavsu-one-12345678",
                   CLAUDE_OUTCOME="success", SECRET_OAUTH=self.TOKEN, SECRET_CURSOR=self.CURSOR, SECRET_GITHUB="")
        env.update(extra)
        return subprocess.run([sys.executable, "-I", "-c", self.script], cwd=self.repo, env=env, capture_output=True, text=True)

    def test_token_added_then_removed_is_withheld(self):
        self.commit("debug.txt", "env dump " + self.TOKEN + "\n")
        self.commit("debug.txt", None)
        self.assertEqual(self.git("diff", self.base + "..HEAD"), "")
        result = self.package()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("credential", result.stderr)
        self.assertFalse((self.runner / "lane-pack" / "lane.bundle").exists())

    def test_codex_sign_in_in_history_is_withheld(self):
        home = Path(self.temp.name) / "codex-home"
        home.mkdir()
        refresh = "rt_" + "Zq7" * 20  # Not shaped like any token the scanner strips: only the sign-in file finds it.
        # The run replaced the sign-in after copying it: the scan still knows the token from before the run.
        (self.runner / "codex-signin-start.json").write_text(json.dumps([refresh]))
        (home / "auth.json").write_text(json.dumps({"auth_mode": "chatgpt", "tokens": {"refresh_token": "rt_" + "Wv4" * 20}}))
        self.commit("notes.txt", "saved " + refresh[::-1] + "\n")
        result = self.package(LANE_WORKER="codex", CODEX_HOME=str(home), SECRET_OAUTH="", SECRET_CURSOR="")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("credential", result.stderr)
        self.assertFalse((self.runner / "lane-pack" / "lane.bundle").exists())
        shutil.rmtree(self.runner / "lane-pack")
        missing = self.package(LANE_WORKER="codex", CODEX_HOME=str(home / "gone"), SECRET_OAUTH="", SECRET_CURSOR="")
        self.assertIn("Cannot read the Codex sign-in", missing.stderr)
        shutil.rmtree(self.runner / "lane-pack")
        (self.runner / "codex-signin-start.json").unlink()
        unsaved = self.package(LANE_WORKER="codex", CODEX_HOME=str(home), SECRET_OAUTH="", SECRET_CURSOR="")
        self.assertIn("Cannot read the Codex sign-in", unsaved.stderr)

    def test_codex_pr_body_gets_the_commit_the_workflow_made(self):
        home = Path(self.temp.name) / "codex-home"
        home.mkdir()
        (self.runner / "codex-signin-start.json").write_text(json.dumps(["rt_" + "Zq7" * 20]))
        (home / "auth.json").write_text(json.dumps({"auth_mode": "chatgpt", "tokens": {"refresh_token": "rt_" + "Zq7" * 20}}))
        self.commit("feature.txt", "done\n")
        (self.runner / "lane-out").mkdir()
        (self.runner / "lane-out" / "pr-body.md").write_text("Tested revision LANE_COMMIT_SHA.\n")
        result = self.package(LANE_WORKER="codex", CODEX_HOME=str(home), SECRET_OAUTH="", SECRET_CURSOR="")
        self.assertEqual(result.returncode, 0, result.stderr)
        data = json.loads((self.runner / "lane-pack" / "lane-result.json").read_text())
        self.assertEqual(data["pr_body"], "Tested revision " + self.git("rev-parse", "HEAD") + ".\n")

    def test_linked_pr_files_are_not_followed_out_of_the_sandbox_folder(self):
        home = Path(self.temp.name) / "codex-home"
        home.mkdir()
        (self.runner / "codex-signin-start.json").write_text(json.dumps(["rt_" + "Zq7" * 20]))
        (home / "auth.json").write_text(json.dumps({"auth_mode": "chatgpt", "tokens": {"refresh_token": "rt_" + "Zq7" * 20}}))
        hidden = Path(self.temp.name) / "runner-only.txt"
        hidden.write_text("a runner file the sandbox could not read\n")
        self.commit("feature.txt", "done\n")
        out = self.runner / "lane-out"
        out.mkdir()
        (out / "pr-title.txt").symlink_to(hidden)
        (out / "pr-body.md").symlink_to(hidden)
        result = self.package(LANE_WORKER="codex", CODEX_HOME=str(home), SECRET_OAUTH="", SECRET_CURSOR="")
        self.assertEqual(result.returncode, 0, result.stderr)
        data = json.loads((self.runner / "lane-pack" / "lane-result.json").read_text())
        self.assertNotIn("runner file", json.dumps(data))
        self.assertEqual(data["pr_body"], "")

    def test_cursor_key_in_history_is_withheld(self):
        self.commit("debug.txt", "env dump " + self.CURSOR + "\n")
        result = self.package()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("credential", result.stderr)
        self.assertFalse((self.runner / "lane-pack" / "lane.bundle").exists())

    def test_cursor_shaped_fixture_line_is_stripped(self):
        self.commit("fixture.txt", "keep\nfake crsr" + "_" + "0" * 40 + "\n")
        result = self.package()
        self.assertEqual(result.returncode, 0, result.stderr)
        data = json.loads((self.runner / "lane-pack" / "lane-result.json").read_text())
        self.assertEqual(data["credential_lines_removed"], {"fixture.txt": 1})

    def test_clean_history_is_bundled(self):
        self.commit("work.txt", "done\n")
        result = self.package()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue((self.runner / "lane-pack" / "lane.bundle").exists())
        data = json.loads((self.runner / "lane-pack" / "lane-result.json").read_text())
        self.assertEqual(data["head"], self.git("rev-parse", "lane"))

    PNG = b"\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\xff\xfe\x80\x81"

    def test_binary_file_is_bundled(self):
        self.commit("screenshot.png", self.PNG + bytes(range(256)))
        result = self.package()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue((self.runner / "lane-pack" / "lane.bundle").exists())

    def test_token_inside_binary_file_is_withheld(self):
        self.commit("screenshot.png", self.PNG + b"tEXt" + self.TOKEN.encode() + b"\xff\x00")
        result = self.package()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("credential", result.stderr)
        self.assertFalse((self.runner / "lane-pack" / "lane.bundle").exists())

    # Shaped like a GitHub token but not a repository secret, as a lane's fake test fixture would be.
    FAKE = "gh" + "p_" + "A" * 36

    def result(self):
        return json.loads((self.runner / "lane-pack" / "lane-result.json").read_text())

    def lane_log(self):
        return self.git("log", "-p", "-m", "--text", "--format=%H%n%B", self.base + "..lane")

    def test_fake_token_line_is_removed_and_the_rest_is_kept(self):
        self.commit("redact_test.go", "package x\nconst a = 1\nvar fake = \"" + self.FAKE + "\"\nconst b = 2\n")
        self.commit("work.txt", "done\n")
        result = self.package()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue((self.runner / "lane-pack" / "lane.bundle").exists())
        data = self.result()
        self.assertEqual(data["head"], self.git("rev-parse", "lane"))
        self.assertEqual(data["credential_lines_removed"], {"redact_test.go": 1})
        self.assertIn("Credential guard: removed 1 line(s)", data["pr_body"])
        self.assertEqual(self.git("show", "lane:redact_test.go"), "package x\nconst a = 1\nconst b = 2")
        self.assertEqual(self.git("show", "lane:work.txt"), "done")
        self.assertNotIn(self.FAKE, self.lane_log())
        self.assertEqual(len(self.git("rev-list", self.base + "..lane").split()), 2)

    def test_evidence_naming_a_commit_the_guard_rewrote_is_withheld(self):
        self.commit("redact_test.go", "package x\nvar fake = \"" + self.FAKE + "\"\n")
        tested = self.git("rev-parse", "HEAD")
        (self.runner / "lane-out").mkdir()
        (self.runner / "lane-out" / "pr-body.md").write_text("Tests pass on " + tested + ".\n")
        result = self.package()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("test evidence no longer matches", result.stderr)
        self.assertFalse((self.runner / "lane-pack" / "lane.bundle").exists())

    def test_short_abbreviation_of_a_rewritten_commit_is_withheld(self):
        self.commit("redact_test.go", "package x\nvar fake = \"" + self.FAKE + "\"\n")
        tested = self.git("rev-parse", "HEAD")
        (self.runner / "lane-out").mkdir()
        (self.runner / "lane-out" / "pr-body.md").write_text("Tests pass on " + tested[:7].upper() + ".\n")
        result = self.package()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("test evidence no longer matches", result.stderr)

    def test_unrelated_hex_in_the_body_does_not_withhold(self):
        self.commit("work.txt", "done\n")
        (self.runner / "lane-out").mkdir()
        (self.runner / "lane-out" / "pr-body.md").write_text("Tests pass on " + self.git("rev-parse", "HEAD") + ".\n")
        result = self.package()
        self.assertEqual(result.returncode, 0, result.stderr)  # Nothing was rewritten, so its hash is still current.

    def test_report_naming_a_commit_the_guard_rewrote_is_withheld(self):
        self.commit("redact_test.go", "package x\nvar fake = \"" + self.FAKE + "\"\n")
        tested = self.git("rev-parse", "HEAD")
        (self.repo / "docs" / "build" / "reports").mkdir(parents=True)
        self.commit("docs/build/reports/one.json", '{"tested": "' + tested + '"}\n')
        result = self.package()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("test evidence no longer matches", result.stderr)

    def test_body_line_the_guard_removes_still_withholds_when_it_names_a_rewritten_commit(self):
        self.commit("redact_test.go", "package x\nvar fake = \"" + self.FAKE + "\"\n")
        tested = self.git("rev-parse", "HEAD")
        (self.runner / "lane-out").mkdir()
        (self.runner / "lane-out" / "pr-body.md").write_text("Tests pass on " + tested + " with " + self.FAKE + ".\n")
        result = self.package()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("test evidence no longer matches", result.stderr)

    def test_report_line_the_guard_removes_still_withholds_when_it_names_a_rewritten_commit(self):
        self.commit("redact_test.go", "package x\nvar fake = \"" + self.FAKE + "\"\n")
        tested = self.git("rev-parse", "HEAD")
        (self.repo / "docs" / "build" / "reports").mkdir(parents=True)
        self.commit("docs/build/reports/one.json", '{"tested": "' + tested + '", "token": "' + self.FAKE + '"}\n')
        result = self.package()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("test evidence no longer matches", result.stderr)

    def test_fake_token_added_then_removed_is_scrubbed_from_history(self):
        self.commit("debug.txt", "keep me\nleft " + self.FAKE + "\n")
        self.commit("debug.txt", "keep me\n")
        result = self.package()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn(self.FAKE, self.lane_log())
        self.assertEqual(self.git("show", "lane:debug.txt"), "keep me")

    def test_fake_token_in_pr_text_and_summary_drops_only_those_lines(self):
        (self.runner / "lane-out").mkdir()
        (self.runner / "lane-out" / "pr-body.md").write_text("Fixed the ledger.\nSample " + self.FAKE + "\nTests pass.\n")
        (self.runner / "lane-claude.json").write_text(json.dumps({"result": "ok\nused " + self.FAKE + "\nend"}))
        self.commit("work.txt", "done\n")
        result = self.package()
        self.assertEqual(result.returncode, 0, result.stderr)
        data = self.result()
        self.assertTrue(data["pr_body"].startswith("Fixed the ledger.\nTests pass.\n"))
        self.assertEqual(data["summary"], "ok\nend")
        self.assertEqual(data["credential_lines_removed"], {"PR body": 1, "run summary": 1})

    def test_fake_token_in_binary_file_drops_only_that_file(self):
        self.commit("screenshot.png", self.PNG + b"tEXt" + self.FAKE.encode() + b"\xff\x00")
        self.commit("work.txt", "done\n")
        result = self.package()
        self.assertEqual(result.returncode, 0, result.stderr)
        files = self.git("ls-tree", "-r", "--name-only", "lane").split()
        self.assertNotIn("screenshot.png", files)
        self.assertIn("work.txt", files)
        self.assertEqual(self.result()["credential_lines_removed"], {"screenshot.png": 1})

    def test_merged_main_commit_keeps_its_parent_and_content(self):
        self.git("checkout", "-q", "-b", "main-side", self.base)
        self.commit("main.txt", "from main\n")
        side = self.git("rev-parse", "HEAD")
        self.git("checkout", "-q", "lane")
        self.commit("fixture.txt", "a\nt " + self.FAKE + "\n")
        self.git("merge", "-q", "--no-edit", "main-side")
        result = self.package()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.git("rev-list", "--parents", "-n", "1", "lane").split()[2], side)
        self.assertEqual(self.git("show", "lane:main.txt"), "from main")
        self.assertEqual(self.git("show", "lane:fixture.txt"), "a")
        self.assertNotIn(self.FAKE, self.lane_log())

    def test_token_shaped_text_merged_in_from_main_withholds_the_result(self):
        self.git("checkout", "-q", "-b", "main-side", self.base)
        self.commit("main_fixture.txt", "m " + self.FAKE + "\n")
        self.git("checkout", "-q", "lane")
        self.commit("work.txt", "done\n")
        self.git("merge", "-q", "--no-edit", "main-side")
        result = self.package()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("credential", result.stderr)
        self.assertFalse((self.runner / "lane-pack" / "lane.bundle").exists())

    def test_removal_notice_survives_a_full_pr_body(self):
        (self.runner / "lane-out").mkdir()
        (self.runner / "lane-out" / "pr-body.md").write_text("x" * 70000)
        self.commit("fixture.txt", "a\nt " + self.FAKE + "\n")
        result = self.package()
        self.assertEqual(result.returncode, 0, result.stderr)
        body = self.result()["pr_body"]
        self.assertLessEqual(len(body), 60000)
        self.assertIn("Credential guard: removed 1 line(s)", body)




ZEN_MODELS = ["deepseek-v4.1-flash-free", "big-pickle"]
NVIDIA_MODELS = ["moonshotai/kimi-k3.1-pro", "z-ai/glm-5.3-flash", "nvidia/nemotron-3-ultra-550b-a55b"]
ROLLOVER = ["cursor-tag", "cursor", "zen", "nvidia", "claude"]


class LimitResetTests(unittest.TestCase):
    CLOCK = dt.datetime(2026, 12, 19, 3, 0, tzinfo=dt.timezone.utc)

    def reset(self, text, retry_after=None):
        return build_controller.limit_reset(text, retry_after, self.CLOCK)

    def test_reset_times_workers_give_are_read(self):
        hour = dt.timedelta(hours=1)
        self.assertEqual(self.reset("Claude AI usage limit reached|1797652800"), self.CLOCK + hour)
        self.assertEqual(self.reset("You've hit your usage limit. Try again in 2 days 3 hours."),
                         self.CLOCK + dt.timedelta(days=2, hours=3))
        self.assertEqual(self.reset("Provider request failed with HTTP 429. Retry-After: 3600"), self.CLOCK + hour)
        self.assertEqual(self.reset("Rate limit exceeded. Retry after 30 minutes."), self.CLOCK + hour / 2)  # Not 30 s.
        self.assertEqual(self.reset("Rate limit exceeded. Retry after 90 seconds."), self.CLOCK + dt.timedelta(seconds=90))
        self.assertEqual(self.reset("Your limit resets at 2026-12-19T09:00:00Z"), self.CLOCK + 6 * hour)
        self.assertEqual(self.reset("Too many requests", retry_after=120), self.CLOCK + dt.timedelta(minutes=2))

    def test_no_time_a_past_time_or_a_far_time_gives_none(self):
        self.assertIsNone(self.reset("Usage limit reached. Upgrade your plan."))
        self.assertIsNone(self.reset("limit resets at 2026-12-01T00:00:00Z"))
        self.assertIsNone(self.reset("limit resets at 2027-06-01T00:00:00Z"))

    def test_limit_text_needs_the_workers_own_words(self):
        for text in ("You've hit your usage limit", "Provider request failed with HTTP 429: Too Many Requests",
                     "Rate limit exceeded", "Resource has been exhausted (e.g. check quota).", "Out of credits"):
            self.assertTrue(build_controller.LIMIT_TEXT.search(text), text)
        for text in ("Tests failed: 429 passed, 2 failed", "Implemented the login form", "Done.",
                     "Tests failed in the rate limit handler", "Added quota checks to the upload API",
                     "go test: exceeded the time limit", "Agent hit the context limit"):
            self.assertFalse(build_controller.LIMIT_TEXT.search(text), text)


class RolloverLaneTests(unittest.TestCase):
    setUp = LaneBackendTests.setUp
    git = LaneBackendTests.git
    launch = LaneBackendTests.launch
    lane_commit = LaneBackendTests.lane_commit
    finish = LaneBackendTests.finish
    dispatched_inputs = LaneBackendTests.dispatched_inputs

    def lanes(self, **backend):
        backend.setdefault("worker", "cursor")
        backend.setdefault("model", "auto")
        backend.setdefault("shares", {"cursor": 1})
        backend.setdefault("models", {"zen": ZEN_MODELS, "nvidia": NVIDIA_MODELS})
        backend.setdefault("rollover", ["cursor", "zen", "nvidia", "claude"])
        self.remote = FakeLaneRemote(self.state, self.control, self.bare, **backend)
        return self.remote

    def test_a_capped_worker_takes_one_lane_at_a_time_and_its_limit_holds_a_minute(self):
        remote = self.lanes(models={"openrouter": ["openrouter/free"]}, rollover=["cursor", "openrouter", "claude"],
                            lane_limits={"openrouter": 1}, worker_retry={"openrouter": 1})
        remote.mark_limited("cursor", "usage limit reached")
        self.assertEqual(remote.pick({}), "openrouter")
        busy = {"bc-x": {"worker": "openrouter", "runs": [{"id": "run-1"}]}}
        self.assertEqual(remote.pick(busy), "claude")  # One OpenRouter lane is running: the next goes on.
        busy["bc-x"]["runs"][-1]["published"] = {"head": "a"}
        self.assertEqual(remote.pick(busy), "openrouter")
        record = remote.mark_limited("openrouter", "Error: HTTP 429 Too Many Requests")
        held = build_controller.parse_time(record["until"]) - build_controller.parse_time(record["since"])
        self.assertEqual(held, dt.timedelta(minutes=1))
        for bad in ({"openrouter": 0}, {"nobody": 1}, {"openrouter": True}):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                self.lanes(models={"openrouter": ["openrouter/free"]}, rollover=["cursor", "openrouter"], lane_limits=bad)

    def test_limits_and_lane_caps_are_shared_with_the_other_controller(self):
        shared = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, shared)
        main_state, batch2_state = shared / ".build-state", shared / ".build-state-batch2"
        main_state.mkdir()
        batch2_state.mkdir()
        options = dict(worker="cursor", model="auto", shares={"cursor": 1}, rollover=["cursor", "openrouter", "claude"],
                       models={"openrouter": ["openrouter/free"]}, lane_limits={"openrouter": 1}, shared_dir=shared)
        main = build_controller.ActionsRemote(main_state, self.control, **options)
        batch2 = build_controller.ActionsRemote(batch2_state, self.control, **options)
        main.mark_limited("cursor", "usage limit reached")
        self.assertTrue(batch2.limited("cursor"))  # One Cursor account, one limit.
        (batch2_state / "lane-agents.json").write_text(json.dumps({"bc-y": {"worker": "openrouter", "runs": [{"id": "r"}]}}))
        self.assertEqual(main.pick({}), "claude")  # The other controller holds OpenRouter's one lane.
        self.assertFalse(main.worker_status()["openrouter"]["available"])
        lane = {"bc-z": {"worker": "openrouter", "runs": [{"id": "r2", "published": {"head": "a"}}]}}
        with self.assertRaises(build_controller.WorkersLimited):  # Its correction waits for the slot, unsent.
            main.reroute(lane, "bc-z")

    def test_a_lane_whose_last_run_ended_holds_no_slot(self):
        remote = self.lanes(models={"openrouter": ["openrouter/free"]}, rollover=["cursor", "openrouter", "claude"],
                            lane_limits={"openrouter": 1})
        for end in ("rejected", "lost", "stopped", "refused", "published"):
            with self.subTest(end=end):
                ended = {"bc-x": {"worker": "openrouter", "runs": [{"id": "run-1", end: {"time": "t"}}]}}
                self.assertFalse(remote.full("openrouter", ended))
        self.assertTrue(remote.full("openrouter", {"bc-x": {"worker": "openrouter", "runs": [{"id": "run-1"}]}}))

    def test_a_limited_share_wraps_around_the_rollover_order(self):
        remote = self.lanes(worker="claude", shares={"claude": 1}, rollover=["zen", "claude"], model=None)
        remote.mark_limited("claude", "usage limit reached")
        self.assertEqual(remote.pick({}), "zen")

    def test_opencode_workers_need_an_ordered_model_list(self):
        for models in ({}, {"zen": []}, {"zen": ["ok", "ok"]}, {"zen": ["bad model"]}, {"zen": ["m"] * 9}):
            with self.subTest(models=models), self.assertRaises(ValueError):
                self.lanes(models=models, rollover=["cursor", "zen"])
        with self.assertRaises(ValueError):
            self.lanes(rollover=["cursor", "gemini"])  # Not a lane worker.
        with self.assertRaises(ValueError):
            self.lanes(rollover=["cursor", "zen", "zen"])
        # A worker in neither the shares nor the rollover needs no models.
        self.assertEqual(self.lanes(models=None, rollover=[]).models, {})

    def test_opencode_lane_sends_its_models_in_order(self):
        self.lanes(worker="nvidia", shares={"nvidia": 1}, rollover=[])
        self.launch()
        agent = self.remote.load()[LANE_AGENT]
        self.assertEqual((agent["worker"], agent["model"]), ("nvidia", ",".join(NVIDIA_MODELS)))
        inputs = self.dispatched_inputs()[0]
        self.assertEqual((inputs["worker"], inputs["model"]), ("nvidia", ",".join(NVIDIA_MODELS)))
        self.assertTrue(re.fullmatch(build_controller.LANE_MODELS_PATTERN, inputs["model"]))

    def test_limited_worker_takes_no_new_lane_and_the_rollover_covers_for_it(self):
        remote = self.lanes(shares={"cursor": 3, "claude": 1})
        remote.mark_limited("cursor", "usage limit reached")
        # Cursor's share goes to the next free worker after it in the rollover order, not to Claude's share.
        self.assertEqual(remote.pick({}), "zen")
        remote.mark_limited("claude", "usage limit reached")
        self.assertEqual(remote.pick({}), "zen")
        remote.mark_limited("zen", "HTTP 429")
        remote.mark_limited("nvidia", "HTTP 429")
        with self.assertRaises(build_controller.WorkersLimited) as limited:
            remote.pick({})
        self.assertTrue(limited.exception.until)
        with self.assertRaises(build_controller.WorkersLimited):
            self.launch()
        self.assertEqual(self.remote.load(), {})  # Nothing was recorded or sent.
        self.assertEqual(self.dispatched_inputs(), [])

    def test_limit_without_a_reset_time_is_tried_again_after_the_plan_interval(self):
        remote = self.lanes(limit_retry=dt.timedelta(minutes=30))
        before = dt.datetime.now(dt.timezone.utc)
        record = remote.mark_limited("cursor", "usage limit reached")
        until = parse = build_controller.parse_time(record["until"])
        self.assertFalse(record["reset_given"])
        self.assertTrue(before + dt.timedelta(minutes=29) < until < before + dt.timedelta(minutes=31))
        given = remote.mark_limited("cursor", "usage limit reached. Retry-After: 7200")
        self.assertTrue(given["reset_given"])
        self.assertTrue(remote.limited("cursor"))
        self.assertFalse(remote.limited("cursor", clock=parse + dt.timedelta(hours=3)))

    def test_lane_that_hits_its_limit_moves_to_the_next_worker_with_its_branch_and_work(self):
        self.lanes()
        run = self.launch()["run"]["id"]
        head, bundle = self.lane_commit(self.base, "part of one")
        self.finish(run, self.base, head, bundle, conclusion="failure",
                    limit={"text": "You've hit your usage limit. Try again in 3 hours.", "retry_after": None})
        snapshot = self.remote.agent(self.record)
        self.assertEqual(snapshot["status"], "ERROR")
        self.assertEqual((snapshot["limit"]["worker"], snapshot["limit"]["reset_given"]), ("cursor", True))
        self.assertTrue(self.remote.limited("cursor"))
        branch = self.remote.load()[LANE_AGENT]["branch"]
        self.assertEqual(self.git(self.bare, "rev-parse", branch), head)  # The partial work is kept.
        self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "carry on"}})
        agent = self.remote.load()[LANE_AGENT]
        self.assertEqual((agent["worker"], agent["model"], agent["branch"]), ("zen", ",".join(ZEN_MODELS), branch))
        self.assertEqual([(r["from"], r["to"]) for r in agent["rollovers"]], [("cursor", "zen")])
        inputs = self.dispatched_inputs()[-1]
        self.assertEqual((inputs["worker"], inputs["model"], inputs["base"]), ("zen", ",".join(ZEN_MODELS), head))
        self.assertEqual(agent["runs"][-1]["worker"], "zen")
        # Observed again, the limited run does not mark the worker a second time.
        limits = (self.state / "worker-limits.json").read_text()
        self.remote.run(self.record, run)
        self.assertEqual((self.state / "worker-limits.json").read_text(), limits)

    def test_without_a_rollover_plan_no_worker_is_held_back(self):
        remote = self.lanes(rollover=[])
        run = self.launch()["run"]["id"]
        self.finish(run, self.base, self.base, None, conclusion="failure",
                    limit={"text": "You've hit your usage limit.", "retry_after": None})
        self.assertNotIn("limit", self.remote.agent(self.record))
        remote.mark_limited("cursor", "usage limit reached")
        self.assertIsNone(remote.limited("cursor"))
        self.assertEqual(remote.pick({}), "cursor")
        remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "fix"}})
        self.assertEqual(self.dispatched_inputs()[-1]["worker"], "cursor")

    def test_a_failed_branch_read_puts_the_lane_back_before_anything_is_sent(self):
        remote = self.lanes()
        self.launch()
        remote.mark_limited("cursor", "usage limit reached")
        real = remote.branch_head
        remote.branch_head = lambda branch: (_ for _ in ()).throw(RuntimeError("gh: connection reset"))
        with self.assertRaises(build_controller.DispatchRefused) as refused:  # Known unsent: retried, not held.
            remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "fix"}})
        self.assertFalse(refused.exception.halt)
        agent = remote.load()[LANE_AGENT]
        self.assertEqual((agent["worker"], agent.get("rollovers"), len(agent["runs"])), ("cursor", None, 1))
        remote.branch_head = real
        remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "fix"}})
        self.assertEqual(remote.load()[LANE_AGENT]["worker"], "zen")

    def test_a_later_reset_is_kept_when_another_lane_reports_no_time(self):
        remote = self.lanes()
        long = remote.mark_limited("cursor", "You've hit your usage limit. Try again in 3 days.")
        short = remote.mark_limited("cursor", "usage limit reached")
        self.assertEqual(short["until"], long["until"])
        self.assertTrue(remote.limited("cursor")["reset_given"])

    def test_a_limited_next_worker_is_skipped_and_the_order_wraps_past_the_end(self):
        remote = self.lanes()
        remote.mark_limited("zen", "HTTP 429")
        self.assertEqual(remote.next_worker("cursor"), "nvidia")
        self.assertEqual(remote.next_worker("claude"), "cursor")  # Wraps; tag lanes are never a target.
        remote.mark_limited("nvidia", "HTTP 429")
        remote.mark_limited("claude", "usage limit")
        self.assertIsNone(remote.next_worker("cursor"))

    def test_failure_that_is_not_a_limit_moves_nothing(self):
        self.lanes()
        run = self.launch()["run"]["id"]
        self.finish(run, self.base, self.base, None, conclusion="failure",
                    limit={"text": "Tests failed in internal/one", "retry_after": None})
        snapshot = self.remote.agent(self.record)
        self.assertNotIn("limit", snapshot)
        self.assertFalse((self.state / "worker-limits.json").exists())
        self.remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "fix"}})
        self.assertEqual(self.dispatched_inputs()[-1]["worker"], "cursor")

    def test_worker_status_shows_every_worker_and_its_limit(self):
        remote = self.lanes(shares={"cursor": 1, "claude": 1})
        remote.mark_limited("cursor", "usage limit reached. Retry-After: 3600")
        status = remote.worker_status()
        self.assertEqual(list(status), ["cursor", "claude", "zen", "nvidia"])
        self.assertFalse(status["cursor"]["available"])
        self.assertTrue(status["cursor"]["reset_given"])
        self.assertEqual((status["zen"]["share"], status["zen"]["rollover_position"]), (0, 2))
        self.assertEqual(status["nvidia"]["model"], ",".join(NVIDIA_MODELS))
        self.assertTrue(status["claude"]["available"])

    def test_plan_settings_select_rollover_models_and_retry(self):
        select = build_controller.select_remote
        plan = {"worker_backend": "cursor-tag", "worker_shares": {"cursor-tag": 3, "claude": 1},
                "worker_rollover": ROLLOVER, "cursor_model": "auto", "zen_models": ZEN_MODELS,
                "nvidia_models": NVIDIA_MODELS, "worker_limit_retry_minutes": 45}
        remote = select(plan, self.state)
        self.assertEqual((remote.rollover, remote.models["zen"], remote.limit_retry),
                         (ROLLOVER, ZEN_MODELS, dt.timedelta(minutes=45)))
        for bad in ({"worker_limit_retry_minutes": 0}, {"worker_limit_retry_minutes": "60"}, {"nvidia_models": []},
                    {"worker_backend": "cursor-cloud", "worker_shares": None}):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                select(dict(plan, **bad), self.state)

    def test_workers_flag_prints_status_without_a_tick(self):
        plan = Path(self.temp.name) / "plan.json"
        plan.write_text(json.dumps({"worker_backend": "cursor-tag", "worker_shares": {"cursor-tag": 1},
                                    "worker_rollover": ["cursor-tag", "nvidia"], "nvidia_models": NVIDIA_MODELS}))
        script = Path(__file__).resolve().with_name("build_controller.py")
        result = subprocess.run([sys.executable, "-I", str(script), "--plan", str(plan), "--state", str(self.state),
                                 "--workers"], capture_output=True, text=True, env=dict(os.environ, TOGAVSU_ALERT_EMAIL=""))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(sorted(json.loads(result.stdout)), ["cursor-tag", "nvidia"])
        self.assertFalse((self.state / "controller.json").exists())


class RolloverTagLaneTests(unittest.TestCase):
    setUp = TagLaneTests.setUp
    launch = TagLaneTests.launch

    def tag_lanes(self):
        self.remote = FakeTagRemote(self.state, shares={"cursor-tag": 1}, rollover=ROLLOVER, model="auto",
                                    models={"zen": ZEN_MODELS, "nvidia": NVIDIA_MODELS})
        self.remote.dispatched = []
        real = self.remote.gh

        def gh(path, method="GET", payload=None, binary=False):
            if path.endswith("/dispatches"):
                self.remote.calls.append((method, path, payload))
                self.remote.dispatched.append(payload["inputs"])
                return {}
            return real(path, method, payload, binary)
        self.remote.gh = gh
        return self.remote

    def test_cursor_limit_reply_deletes_the_tag_and_the_lane_waits_for_cursor(self):
        remote = self.tag_lanes()
        self.launch()
        tag = remote.comments[0]["id"]
        remote.bot("You've hit your usage limit for Background Agents. Your limit resets in 4 hours.")
        snapshot = remote.agent(self.record)
        self.assertEqual((snapshot["status"], snapshot["limit"]["worker"]), ("ERROR", "cursor-tag"))
        self.assertTrue(snapshot["limit"]["reset_given"])
        self.assertNotIn(tag, [c["id"] for c in remote.comments])  # A late start after the reset can't happen.
        run = remote.load()[LANE_AGENT]["runs"][-1]
        self.assertEqual(run["refused"]["reason"], "Cursor answered with its usage limit")
        # Cursor's app can still push to the branch, so the lane never moves: it waits for Cursor's reset.
        with self.assertRaises(build_controller.WorkersLimited) as limited:
            remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "carry on"}})
        self.assertTrue(limited.exception.stays)
        self.assertEqual(limited.exception.until, remote.limits()["cursor-tag"]["until"])
        agent = remote.load()[LANE_AGENT]
        self.assertEqual((agent["worker"], agent.get("rollovers")), ("cursor-tag", None))
        self.assertEqual(remote.dispatched, [])
        self.assertEqual(remote.pick({}), "cursor")  # New assignments go to the next free worker.

    def limit_reply(self, remote):
        self.launch()
        remote.bot("You've hit your usage limit for Background Agents. Your limit resets in 4 hours.")
        return remote.agent(self.record)

    def test_a_tag_lane_with_a_tag_still_in_play_keeps_its_report(self):
        remote = self.tag_lanes()
        self.launch()
        remote.mark_limited("cursor-tag", "usage limit reached")
        with self.assertRaises(build_controller.DispatchRefused) as refused:  # The unanswered tag, not a limit.
            remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "carry on"}})
        self.assertTrue(refused.exception.halt)

    def test_a_tag_from_an_older_controller_keeps_its_instruction_for_the_takeover(self):
        remote = self.tag_lanes()
        self.launch()
        registry = remote.load()
        run = registry[LANE_AGENT]["runs"][-1]
        run.pop("prompt_z")
        remote.store(registry)
        text = next(c["body"] for c in remote.comments if c["id"] == run["comment_id"])
        remote.bot("You've hit your usage limit for Background Agents. Your limit resets in 4 hours.")
        remote.agent(self.record)
        self.assertNotIn(run["comment_id"], [c["id"] for c in remote.comments])
        kept = remote.run_prompt(LANE_AGENT, run["id"])
        self.assertIn("Implement Togavsu assignment one.", text)
        self.assertTrue(kept.startswith("Implement Togavsu assignment one."), kept[:80])
        # Only the instruction: a new tag carries its own request ID, rule and marker.
        self.assertNotIn("Request ID", kept)
        self.assertNotIn("<!-- togavsu-lane", kept)
        self.assertNotIn("@cursor", kept)

    def test_no_re_request_goes_to_cursor_while_it_is_limited(self):
        remote = self.tag_lanes()
        self.launch()
        registry = remote.load()
        agent, entry = registry[LANE_AGENT], registry[LANE_AGENT]["runs"][-1]
        remote.mark_limited("cursor-tag", "usage limit reached")
        posted = len(remote.comments)
        remote.tag_rerequest(registry, agent, entry, "Your summary lacks the ID.")
        self.assertEqual(len(remote.comments), posted)
        self.assertNotIn("rerequested", entry)

    def test_no_answer_in_fifteen_minutes_means_cursor_is_out(self):
        remote = self.tag_lanes()
        self.launch()
        registry = remote.load()
        run = registry[LANE_AGENT]["runs"][-1]
        tag = run["comment_id"]
        run["dispatched_at"] = (dt.datetime.now(dt.timezone.utc) - dt.timedelta(minutes=16)).isoformat()
        remote.store(registry)
        snapshot = remote.agent(self.record)
        self.assertEqual((snapshot["status"], snapshot["limit"]["worker"]), ("ERROR", "cursor-tag"))
        self.assertTrue(remote.limited("cursor-tag"))
        self.assertNotIn(tag, [c["id"] for c in remote.comments])  # A late start can't pick it up.
        self.assertEqual(remote.load()[LANE_AGENT]["runs"][-1]["refused"]["reason"],
                         "Cursor did not answer within 15 minutes")

    def test_any_cursor_reply_keeps_the_operator_hold_after_fifteen_minutes(self):
        for body in ("Please link your Cursor account to GitHub to use background agents.", None):
            with self.subTest(body=body):
                self.state = Path(tempfile.mkdtemp())
                self.addCleanup(shutil.rmtree, self.state)
                remote = self.tag_lanes()
                self.launch()
                if body:
                    remote.bot(body)
                else:
                    remote.bot("Taking a look! " + build_controller.TAG_AGENT_LINK + "x")
                registry = remote.load()
                registry[LANE_AGENT]["runs"][-1]["dispatched_at"] = (
                    dt.datetime.now(dt.timezone.utc) - dt.timedelta(minutes=16)).isoformat()
                remote.store(registry)
                try:
                    remote.agent(self.record)
                except Exception:
                    pass  # The operator stop for an unanswered tag.
                run = remote.load()[LANE_AGENT]["runs"][-1]
                self.assertNotIn("refused", run)
                self.assertFalse(remote.limited("cursor-tag"))

    def test_silence_is_timed_from_the_tag_and_rechecked_after_the_delete(self):
        remote = self.tag_lanes()
        self.launch()
        registry = remote.load()
        run = registry[LANE_AGENT]["runs"][-1]
        run["dispatched_at"] = (dt.datetime.now(dt.timezone.utc) - dt.timedelta(minutes=16)).isoformat()
        remote.store(registry)
        tag = next(c for c in remote.comments if c["id"] == run["comment_id"])
        tag["created_at"] = dt.datetime.now(dt.timezone.utc).isoformat()  # A slow POST: the tag is two seconds old.
        snapshot = remote.agent(self.record)
        self.assertNotIn("limit", snapshot)
        self.assertNotIn("lost", remote.load()[LANE_AGENT]["runs"][-1])
        tag["created_at"] = "2026-12-14T00:14:08Z"
        real = remote.tag_comments
        calls = []

        def answered_late(number):
            # Cursor answers between the controller's read and its delete: seen only on the read after the delete.
            if tag not in remote.comments and not calls:
                calls.append(remote.bot("Taking a look! " + build_controller.TAG_AGENT_LINK + "x"))
                calls[0]["id"] = 9999  # Comment IDs only grow.
            return real(number)
        remote.tag_comments = answered_late
        with self.assertRaises(Exception):
            remote.agent(self.record)
        run = remote.load()[LANE_AGENT]["runs"][-1]
        self.assertNotIn("refused", run)
        self.assertTrue(run.get("stopped"))
        self.assertIn(9999, run["acks"])

    def test_an_answer_after_a_silence_refusal_restores_the_operator_hold(self):
        remote = self.tag_lanes()
        self.launch()
        registry = remote.load()
        registry[LANE_AGENT]["runs"][-1]["dispatched_at"] = (
            dt.datetime.now(dt.timezone.utc) - dt.timedelta(minutes=16)).isoformat()
        remote.store(registry)
        self.assertEqual(remote.agent(self.record)["status"], "ERROR")
        late = remote.bot("Taking a look! " + build_controller.TAG_AGENT_LINK + "x")
        late["id"] = 9999
        with self.assertRaises(build_controller.ObservationError):
            remote.agent(self.record)
        run = remote.load()[LANE_AGENT]["runs"][-1]
        self.assertNotIn("refused", run)
        self.assertTrue(run.get("stopped"))
        self.assertEqual(len(remote.tag_unanswered(remote.load()[LANE_AGENT])), 1)  # No new tag while it may run.
        self.assertIn(9999, run["acks"])  # The late "Taking a look" is kept for the operator and a later finish.

    def silent_refusal(self):
        remote = self.tag_lanes()
        self.launch()
        registry = remote.load()
        registry[LANE_AGENT]["runs"][-1]["dispatched_at"] = (
            dt.datetime.now(dt.timezone.utc) - dt.timedelta(minutes=16)).isoformat()
        remote.store(registry)
        self.assertEqual(remote.agent(self.record)["status"], "ERROR")
        return remote

    def test_a_late_answer_found_right_before_the_next_tag_holds_the_lane(self):
        remote = self.silent_refusal()
        remote.limits_path.write_text("{}")  # Cursor's limit has passed: the lane may be tagged again.
        late = remote.bot("Taking a look! " + build_controller.TAG_AGENT_LINK + "x")
        late["id"] = 9999  # Cursor answered after the last tick and before the retry.
        posted = len(remote.comments)
        with self.assertRaises(build_controller.DispatchRefused) as refused:
            remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "carry on"}})
        self.assertTrue(refused.exception.halt)
        self.assertTrue(refused.exception.live)  # The answered run keeps its worker slot.
        self.assertEqual(len(remote.comments), posted)  # No second tag while Cursor may be working.
        run = remote.load()[LANE_AGENT]["runs"][-1]
        self.assertNotIn("refused", run)
        self.assertTrue(run.get("stopped"))
        self.assertIn(9999, run["acks"])

    def test_an_answer_landing_between_the_recheck_and_the_retry_tag_holds_both(self):
        remote = self.silent_refusal()
        remote.limits_path.write_text("{}")
        real = remote.gh

        def answered_first(path, method="GET", payload=None, binary=False):
            if path == "issues/41/comments" and method == "POST":
                remote.bot("Taking a look! " + build_controller.TAG_AGENT_LINK + "x")["id"] = 1001  # Just before the tag.
                tag = real(path, method, payload, binary)
                tag["id"] = 1002  # Comment IDs only grow.
                return tag
            return real(path, method, payload, binary)
        remote.gh = answered_first
        remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "carry on"}})
        remote.gh = real
        retry = remote.bot("Taking a look! " + build_controller.TAG_AGENT_LINK + "y")
        retry["id"] = 1003  # Cursor took up the retry too.
        with self.assertRaises(build_controller.ObservationError):
            remote.agent(self.record)
        old, new = remote.load()[LANE_AGENT]["runs"][-2:]
        self.assertNotIn("refused", old)
        self.assertEqual(old["acks"], [1001])
        self.assertIn(1003, new["acks"])  # Kept before the stop, which later ticks only repeat.
        self.assertTrue(old.get("stopped"))  # Saved in the same write as the restored hold.
        self.assertTrue(new.get("stopped"))
        with self.assertRaises(build_controller.ObservationError) as again:  # Later ticks: two Cursor runs may be live.
            remote.agent(self.record)
        self.assertEqual(again.exception.slots, 2)
        self.assertEqual(len(remote.tag_unanswered(remote.load()[LANE_AGENT])), 2)

    def test_a_push_that_fails_the_retrys_branch_check_holds_the_withdrawn_run(self):
        remote = self.silent_refusal()
        remote.limits_path.write_text("{}")
        real = remote.tag_branch_check

        def pushed_first(agent):
            remote.push("Work on the withdrawn request")  # Cursor pushed after the recheck, before the branch check.
            return real(agent)
        remote.tag_branch_check = pushed_first
        posted = len(remote.comments)
        with self.assertRaises(build_controller.DispatchRefused) as refused:
            remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "carry on"}})
        self.assertTrue(refused.exception.live)  # The withdrawn run keeps its worker slot.
        self.assertEqual(len(remote.comments), posted)
        run = remote.load()[LANE_AGENT]["runs"][-1]
        self.assertNotIn("refused", run)
        self.assertTrue(run.get("stopped"))

    def test_a_late_reply_holds_the_lane_even_when_the_branch_cannot_be_read(self):
        remote = self.silent_refusal()
        remote.limits_path.write_text("{}")
        late = remote.bot("Taking a look! " + build_controller.TAG_AGENT_LINK + "x")
        late["id"] = 9999
        real = remote.tag_branch_check

        def unreadable(branch):
            raise RuntimeError("gh: Bad Gateway (HTTP 502)")
        remote.tag_branch_check = lambda agent: real(agent)
        remote.branch_head = unreadable
        with self.assertRaises(build_controller.DispatchRefused) as refused:
            remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "carry on"}})
        self.assertTrue(refused.exception.live)
        run = remote.load()[LANE_AGENT]["runs"][-1]
        self.assertNotIn("refused", run)
        self.assertIn(9999, run["acks"])

    def retry_with_answer_between(self, remote):
        real = remote.gh

        def answered_first(path, method="GET", payload=None, binary=False):
            if path == "issues/41/comments" and method == "POST":
                remote.bot("Taking a look! " + build_controller.TAG_AGENT_LINK + "x")["id"] = 1001  # Just before the tag.
                tag = real(path, method, payload, binary)
                tag["id"] = 1002
                return tag
            return real(path, method, payload, binary)
        remote.gh = answered_first
        remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "carry on"}})
        remote.gh = real

    def test_an_answer_between_the_tags_holds_both_even_when_the_branch_cannot_be_read(self):
        remote = self.silent_refusal()
        remote.limits_path.write_text("{}")
        self.retry_with_answer_between(remote)

        def unreadable(branch):
            raise RuntimeError("gh: Bad Gateway (HTTP 502)")
        remote.branch_head = unreadable
        with self.assertRaises(build_controller.ObservationError) as stopped:
            remote.agent(self.record)
        self.assertEqual(stopped.exception.slots, 2)
        old, new = remote.load()[LANE_AGENT]["runs"][-2:]
        self.assertNotIn("refused", old)
        self.assertTrue(old.get("stopped") and new.get("stopped"))

    def test_a_reply_carrying_the_withdrawn_requests_id_after_the_retry_holds_both(self):
        remote = self.silent_refusal()
        remote.limits_path.write_text("{}")
        old_id = remote.load()[LANE_AGENT]["runs"][-1]["id"]
        remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "carry on"}})
        late = remote.bot("Taking a look! Request ID: " + old_id + " " + build_controller.TAG_AGENT_LINK + "x")
        late["id"] = 5000  # After the retry tag.
        with self.assertRaises(build_controller.ObservationError) as stopped:
            remote.agent(self.record)
        self.assertEqual(stopped.exception.slots, 2)
        old, new = remote.load()[LANE_AGENT]["runs"][-2:]
        self.assertNotIn("refused", old)
        self.assertIn(5000, old["acks"])
        self.assertNotIn(5000, new.get("acks", []))

    def test_a_push_that_fails_the_branch_check_holds_without_another_read(self):
        remote = self.silent_refusal()
        remote.limits_path.write_text("{}")
        real_check, real_comments = remote.tag_branch_check, remote.tag_comments
        reads = []

        def pushed_first(agent):
            remote.push("Work on the withdrawn request")
            return real_check(agent)

        def once(number):
            reads.append(number)
            if len(reads) > 1:
                raise RuntimeError("gh: Bad Gateway (HTTP 502)")
            return real_comments(number)
        remote.tag_branch_check, remote.tag_comments = pushed_first, once
        with self.assertRaises(build_controller.DispatchRefused) as refused:
            remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "carry on"}})
        self.assertTrue(refused.exception.live)
        self.assertNotIn("refused", remote.load()[LANE_AGENT]["runs"][-1])

    def retry(self, remote):
        remote.limits_path.write_text("{}")
        remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "carry on"}})
        return remote.load()[LANE_AGENT]["runs"][-1]

    def test_two_acknowledgements_after_the_retry_tag_hold_both_runs(self):
        remote = self.silent_refusal()
        new = self.retry(remote)
        for n in (1, 2):  # Cursor answers each tag once: one of these is the withdrawn tag's.
            remote.bot("Taking a look! " + build_controller.TAG_AGENT_LINK + str(n))["id"] = new["comment_id"] + n
        with self.assertRaises(build_controller.ObservationError) as stopped:
            remote.agent(self.record)
        self.assertEqual(stopped.exception.slots, 2)
        old, new = remote.load()[LANE_AGENT]["runs"][-2:]
        self.assertNotIn("refused", old)
        self.assertTrue(new.get("stopped"))

    def test_one_acknowledgement_after_the_retry_tag_is_the_retrys(self):
        remote = self.silent_refusal()
        new = self.retry(remote)
        remote.bot("Taking a look! " + build_controller.TAG_AGENT_LINK + "x")["id"] = new["comment_id"] + 1
        self.assertEqual(remote.agent(self.record)["status"], "RUNNING")
        self.assertEqual(remote.load()[LANE_AGENT]["runs"][-2]["refused"]["reason"], build_controller.TAG_SILENT)

    def test_a_reply_to_an_older_withdrawn_tag_holds_it(self):
        remote = self.silent_refusal()
        first = remote.load()[LANE_AGENT]["runs"][-1]["id"]
        self.retry(remote)
        registry = remote.load()
        registry[LANE_AGENT]["runs"][-1]["dispatched_at"] = (
            dt.datetime.now(dt.timezone.utc) - dt.timedelta(minutes=16)).isoformat()
        remote.store(registry)
        self.assertEqual(remote.agent(self.record)["status"], "ERROR")  # The second tag was silent too.
        self.retry(remote)
        late = remote.bot("Taking a look! Request ID: " + first + " " + build_controller.TAG_AGENT_LINK + "x")
        late["id"] = 9000
        with self.assertRaises(build_controller.ObservationError):
            remote.agent(self.record)
        runs = remote.load()[LANE_AGENT]["runs"]
        held = next(r for r in runs if r["id"] == first)
        self.assertNotIn("refused", held)
        self.assertEqual(held["held_with"], runs[-1]["id"])

    def test_a_reply_carrying_the_withdrawn_id_holds_it_when_the_retry_tag_was_not_found(self):
        remote = self.silent_refusal()
        old_id = remote.load()[LANE_AGENT]["runs"][-1]["id"]
        new = self.retry(remote)
        registry = remote.load()
        registry[LANE_AGENT]["runs"][-1].pop("comment_id")  # The retry's POST answer was lost.
        remote.store(registry)
        tag = next(c for c in remote.comments if c["id"] == new["comment_id"])
        tag["body"] = tag["body"].split("<!--")[0]  # And its marker can't be found.
        late = remote.bot("Taking a look! Request ID: " + old_id + " " + build_controller.TAG_AGENT_LINK + "x")
        late["id"] = 9000
        with self.assertRaises(build_controller.ObservationError):
            remote.agent(self.record)
        self.assertNotIn("refused", remote.load()[LANE_AGENT]["runs"][-2])

    def test_an_acknowledgement_of_the_retrys_re_request_is_not_the_withdrawn_tags(self):
        remote = self.silent_refusal()
        new = self.retry(remote)
        remote.bot("Taking a look! " + build_controller.TAG_AGENT_LINK + "1")["id"] = new["comment_id"] + 1
        registry = remote.load()
        ask = {"id": new["comment_id"] + 2, "user": {"login": "pattalkslaw-del"}, "body": "@cursor Request ID: " + new["id"],
               "created_at": "2026-12-14T00:20:00Z", "updated_at": "2026-12-14T00:20:00Z"}
        remote.comments.append(ask)
        registry[LANE_AGENT]["runs"][-1]["rerequested"] = {"time": build_controller.now(), "why": "x", "comment_id": ask["id"]}
        remote.store(registry)
        remote.bot("Taking a look! " + build_controller.TAG_AGENT_LINK + "2")["id"] = new["comment_id"] + 3
        try:
            remote.agent(self.record)
        except build_controller.ObservationError:
            pass
        old = remote.load()[LANE_AGENT]["runs"][-2]
        self.assertEqual(old["refused"]["reason"], build_controller.TAG_SILENT)
        self.assertNotIn("held_with", old)

    def test_a_reply_to_a_withdrawn_tag_after_a_published_retry_holds_the_next_tag(self):
        remote = self.silent_refusal()
        first = remote.load()[LANE_AGENT]["runs"][-1]["id"]
        self.retry(remote)
        registry = remote.load()
        registry[LANE_AGENT]["runs"][-1]["published"] = {"head": remote.refs["cursor/togavsu-one-12345678"],
                                                         "time": build_controller.now()}
        remote.store(registry)
        late = remote.bot("Taking a look! Request ID: " + first + " " + build_controller.TAG_AGENT_LINK + "x")
        late["id"] = 9000
        posted = len(remote.comments)
        with self.assertRaises(build_controller.DispatchRefused) as refused:
            remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "next correction"}})
        self.assertTrue(refused.exception.live)
        self.assertEqual(len(remote.comments), posted)
        held = next(r for r in remote.load()[LANE_AGENT]["runs"] if r["id"] == first)
        self.assertNotIn("refused", held)
        self.assertIn(9000, held["acks"])

    def test_the_retry_tag_goes_out_when_cursor_stayed_silent(self):
        remote = self.silent_refusal()
        remote.limits_path.write_text("{}")
        posted = len(remote.comments)
        remote.cursor("POST", "/agents/" + LANE_AGENT + "/runs", {"prompt": {"text": "carry on"}})
        self.assertEqual(len(remote.comments), posted + 1)

    def test_a_lost_delete_response_still_finishes_the_withdrawal(self):
        remote = self.tag_lanes()
        self.launch()
        registry = remote.load()
        run = registry[LANE_AGENT]["runs"][-1]
        tag = run["comment_id"]
        run["dispatched_at"] = (dt.datetime.now(dt.timezone.utc) - dt.timedelta(minutes=16)).isoformat()
        remote.store(registry)
        real = remote.gh

        def lost(path, method="GET", payload=None, binary=False):
            answer = real(path, method, payload, binary)
            if method == "DELETE":
                raise RuntimeError("gh: Bad Gateway (HTTP 502)")  # GitHub deleted the tag; the answer was lost.
            return answer
        remote.gh = lost
        with self.assertRaises(Exception):
            remote.agent(self.record)
        remote.gh = real
        self.assertNotIn(tag, [c["id"] for c in remote.comments])
        self.assertIn("withdrawing", remote.load()[LANE_AGENT]["runs"][-1])
        snapshot = remote.agent(self.record)  # The tag is gone now; the saved withdrawal finishes it.
        self.assertEqual((snapshot["status"], snapshot["limit"]["worker"]), ("ERROR", "cursor-tag"))
        run = remote.load()[LANE_AGENT]["runs"][-1]
        self.assertEqual(run["refused"]["reason"], build_controller.TAG_SILENT)
        self.assertNotIn("withdrawing", run)
        self.assertNotIn("lost", run)

    def test_a_lost_delete_response_then_an_answer_keeps_the_operator_hold(self):
        remote = self.tag_lanes()
        self.launch()
        registry = remote.load()
        registry[LANE_AGENT]["runs"][-1]["dispatched_at"] = (
            dt.datetime.now(dt.timezone.utc) - dt.timedelta(minutes=16)).isoformat()
        remote.store(registry)
        real = remote.gh

        def lost(path, method="GET", payload=None, binary=False):
            answer = real(path, method, payload, binary)
            if method == "DELETE":
                raise RuntimeError("gh: Bad Gateway (HTTP 502)")
            return answer
        remote.gh = lost
        with self.assertRaises(Exception):
            remote.agent(self.record)
        remote.gh = real
        late = remote.bot("Taking a look! " + build_controller.TAG_AGENT_LINK + "x")
        late["id"] = 9999
        try:
            status = remote.agent(self.record)["status"]
        except build_controller.ObservationError:
            status = "STOPPED"  # The operator stop for a tag Cursor answered late.
        self.assertIn(status, ("RUNNING", "STOPPED"))  # Either way the run keeps its slot.
        run = remote.load()[LANE_AGENT]["runs"][-1]
        self.assertNotIn("refused", run)
        self.assertIn(9999, run["acks"])  # Kept although it came after the usual window.
        self.assertFalse(remote.limited("cursor-tag"))
        self.assertEqual(len(remote.tag_unanswered(remote.load()[LANE_AGENT])), 1)  # No new tag while it may run.

    def test_silence_keeps_an_older_tags_instruction_before_deleting_it(self):
        remote = self.tag_lanes()
        self.launch()
        registry = remote.load()
        run = registry[LANE_AGENT]["runs"][-1]
        run.pop("prompt_z")
        run["dispatched_at"] = (dt.datetime.now(dt.timezone.utc) - dt.timedelta(minutes=16)).isoformat()
        remote.store(registry)
        remote.agent(self.record)
        kept = remote.run_prompt(LANE_AGENT, run["id"])
        self.assertTrue(kept and kept.startswith("Implement Togavsu assignment one."), kept)

    def test_a_review_or_edited_cursor_comment_is_never_a_limit_refusal(self):
        for body, edited in (("Bugbot: this handler ignores the provider's rate limit exceeded response", True),
                             ("Bugbot: HTTP 429 responses are mishandled", False),
                             ("The upload handler returns 429 Too Many Requests without a Retry-After.", False),
                             ("Rate limit exceeded is not handled here. " + build_controller.TAG_AGENT_LINK + "x", False),
                             ("You should add a rate limit to this endpoint.", False),
                             ("You have a usage limit check that never resets; upgrade your plan handling.", False)):
            with self.subTest(body=body):
                self.state = Path(tempfile.mkdtemp())
                self.addCleanup(shutil.rmtree, self.state)
                remote = self.tag_lanes()
                self.launch()
                remote.bot(body, edited=edited)
                self.assertNotIn("limit", remote.agent(self.record))
                self.assertFalse(remote.limited("cursor-tag"))
                self.assertEqual(len([c for c in remote.comments if c["user"]["login"] == "pattalkslaw-del"]), 1)

    def test_ordinary_cursor_reply_is_not_a_limit(self):
        remote = self.tag_lanes()
        self.launch()
        remote.bot("Please link your Cursor account to GitHub to use background agents.")
        snapshot = remote.agent(self.record)
        self.assertNotIn("limit", snapshot)
        self.assertFalse(remote.limited("cursor-tag"))


class RolloverControllerTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.remote = FakeRemote()
        self.mailer = FakeMailer()
        self.plan = {"tasks": [SPEC], "max_repairs": 1, "max_implementation_agents": 4, "alert_email": "lead@example.com"}
        self.controller = Controller(self.remote, self.plan, self.temp.name, mailer=self.mailer)
        self.controller.occupied = 0
        self.record = {"agent_id": "bc-one", "expected_branch": "cursor/one", "submitted": True, "pr": 7,
                       "repair_count": 0, "repair_problems": {}}
        self.controller.tasks["one"] = self.record
        # The lane registry the controller reads, as ActionsRemote keeps it; dispatch moves the lane, as reroute does.
        packed = base64.b64encode(zlib.compress(b"Fix the Codex finding in internal/one/store.go")).decode()
        self.lane = {"bc-one": {"pr": 7, "runs": [{"id": "run-old", "prompt_z": packed}]}}
        self.remote.load = lambda: self.lane
        self.remote.store = lambda registry: None
        self.remote.run_prompt = lambda agent, run: build_controller.ActionsRemote.run_prompt(self.remote, agent, run)
        real = self.remote.cursor

        def cursor(method, path, body=None):
            self.lane["bc-one"].setdefault("rollovers", []).append({"from": "cursor-tag", "to": "nvidia", "time": "t",
                "limit": {"until": "2026-12-19T07:00:00+00:00", "reset_given": True, "detail": "You've hit your usage limit"}})
            return real(method, path, body)
        self.remote.cursor = cursor

    def limited_snapshot(self, run="run-old"):
        return {"status": "ERROR", "run_id": run, "git": {"branches": []},
                "limit": {"worker": "cursor-tag", "until": "2026-12-19T07:00:00+00:00", "reset_given": True,
                          "detail": "You've hit your usage limit"}}

    def comments(self):
        return [c for c in self.remote.calls if c[:2] == ("POST", "issues/7/comments")]

    def test_limit_rolls_over_with_the_stopped_instruction_and_no_repair_budget(self):
        self.record["repair_problems"] = {problem_fingerprints("interrupted")[0]: {
            "fingerprint": problem_fingerprints("interrupted")[0], "attempts": 1}}
        self.controller.process(SPEC, self.record, self.limited_snapshot(), BASE)
        posts = [c for c in self.remote.calls if c[0] == "POST" and c[1].endswith("/runs")]
        self.assertEqual(len(posts), 1)
        text = posts[0][2]["prompt"]["text"]
        self.assertIn("reached its usage limit", text)
        self.assertIn("Fix the Codex finding in internal/one/store.go", text)  # The correction is not lost.
        self.assertEqual((self.record.get("repair_count"), self.record.get("correction_volume", 0)), (0, 0))
        self.assertNotIn(problem_fingerprints("interrupted")[0], self.record["repair_problems"])
        self.assertNotIn("stalled", self.record)
        self.assertEqual(len(self.comments()), 1)
        body = self.comments()[0][2]["body"]
        self.assertIn("Cursor (GitHub app) reached its usage limit", body)
        self.assertIn("continues on NVIDIA", body)
        self.assertIn("at its reset time", body)
        self.controller.send_rollover_notices()
        self.controller.send_rollover_notices()
        self.assertEqual(len(self.mailer.sent), 1)
        to, subject, mail = self.mailer.sent[0]
        self.assertEqual(to, "lead@example.com")
        self.assertIn("hit its usage limit", subject)
        self.assertIn("now on NVIDIA", mail)
        self.assertIn("https://github.com/CharitonMedia/togavsu/pull/7", mail)

    def test_rollover_forwards_only_the_instruction_and_keeps_its_end(self):
        correction = ("Continue on the same branch.\n\n## Current assignment\n\n{}\n\n## Correction\n\n"
                      + "x" * 50_000 + "FINDING: fix store.go")
        self.lane["bc-one"]["runs"][0]["prompt_z"] = base64.b64encode(zlib.compress(
            (correction + "\n\n" + build_controller.CI_OWNERSHIP).encode())).decode()
        self.controller.process(SPEC, self.record, self.limited_snapshot(), BASE)
        text = [c for c in self.remote.calls if c[0] == "POST" and c[1].endswith("/runs")][0][2]["prompt"]["text"]
        forwarded = text.split(build_controller.ROLLOVER_MARK, 1)[1]
        self.assertIn("FINDING: fix store.go", forwarded)
        self.assertNotIn("## Current assignment", forwarded)
        self.assertLess(len(forwarded), 41_000)
        # A second rollover forwards the same instruction, not the first rollover's whole prompt.
        self.lane["bc-one"]["runs"].append({"id": "run-new", "prompt_z": base64.b64encode(zlib.compress(text.encode())).decode()})
        self.record.pop("intent", None)
        self.record["last_dispatched_run_observed"] = True
        self.controller.roll_over("one", self.record, self.limited_snapshot("run-new"))
        again = [c for c in self.remote.calls if c[0] == "POST" and c[1].endswith("/runs")][-1][2]["prompt"]["text"]
        self.assertEqual(again.count(build_controller.ROLLOVER_MARK), 1)
        self.assertEqual(again.count("## Current assignment"), 1)

    def test_a_lane_without_a_pr_gets_its_switch_comment_once_the_pr_exists(self):
        self.lane["bc-one"]["pr"] = None
        self.record.pop("pr")
        self.lane["bc-one"]["rollovers"] = [{"from": "cursor", "to": "nvidia", "time": "t",
            "limit": {"until": "2026-12-19T07:00:00+00:00", "reset_given": False}}]
        self.controller.notice_reroutes("one", self.record)
        self.assertEqual(self.comments(), [])
        self.assertEqual(len(self.controller.state["rollover_notices"]), 1)  # The email does not wait.
        self.lane["bc-one"]["pr"] = 7
        self.controller.notice_reroutes("one", self.record)
        self.controller.notice_reroutes("one", self.record)
        self.assertEqual(len(self.comments()), 1)
        self.assertIn("since it gave no reset time", self.comments()[0][2]["body"])
        self.assertEqual(len(self.controller.state["rollover_notices"]), 1)

    def test_a_switch_made_by_an_ordinary_correction_is_announced_too(self):
        # Another lane already marked the worker limited; this lane moves inside an ordinary correction.
        self.controller.followup("one", self.record, {"status": "FINISHED", "run_id": "run-old"}, "review:x", "Fix it.")
        self.assertEqual(len(self.comments()), 1)
        self.assertTrue(self.lane["bc-one"]["rollovers"][0]["noticed"])
        self.controller.notice_reroutes("one", self.record)
        self.assertEqual(len(self.comments()), 1)  # Announced once.
        self.controller.send_rollover_notices()
        self.assertEqual(len(self.mailer.sent), 1)

    def test_failed_rollover_email_is_retried_later(self):
        self.controller.process(SPEC, self.record, self.limited_snapshot(), BASE)
        self.mailer.fail = True
        self.controller.send_rollover_notices()
        self.assertIn("rollover_mail_failure", self.controller.state)
        self.mailer.fail = False
        self.controller.send_rollover_notices()
        self.assertEqual(self.mailer.sent, [])  # Not before the retry wait.
        self.controller.state["rollover_mail_failure"]["time"] = "2026-01-01T00:00:00+00:00"
        self.controller.send_rollover_notices()
        self.assertEqual(len(self.mailer.sent), 1)

    def test_every_worker_limited_waits_without_a_halt_or_a_held_intent(self):
        def limited(*args, **kwargs):
            raise build_controller.WorkersLimited("2026-12-19T07:00:00+00:00")
        self.remote.cursor = limited
        self.controller.process(SPEC, self.record, self.limited_snapshot(), BASE)
        self.assertIn("Every build worker is at its usage limit", self.record["waiting"])
        self.assertNotIn("intent", self.record)
        self.assertNotIn("halted", self.record)
        self.assertEqual(self.controller.occupied, 0)
        notices = self.controller.state["rollover_notices"]
        self.assertEqual((len(notices), notices[0]["to"]), (1, None))
        self.assertIn("Every other build worker is at its limit", self.comments()[0][2]["body"])
        self.controller.process(SPEC, self.record, self.limited_snapshot(), BASE)
        self.assertEqual(len(self.controller.state["rollover_notices"]), 1)  # Once per stopped run.
        self.controller.send_rollover_notices()
        self.assertIn("waiting for the next free worker", self.mailer.sent[0][2])

    def test_a_cursor_tag_lane_at_its_limit_stays_with_cursor_and_says_so(self):
        def limited(*args, **kwargs):
            raise build_controller.WorkersLimited("2026-12-19T07:00:00+00:00", stays=True)
        self.remote.cursor = limited
        self.controller.process(SPEC, self.record, self.limited_snapshot(), BASE)
        self.assertTrue(self.record["waiting"].startswith("Cursor's GitHub app is at its usage limit"))
        self.assertNotIn("intent", self.record)
        self.assertNotIn("halted", self.record)
        notice = self.controller.state["rollover_notices"][0]
        self.assertEqual((notice["to"], notice["stays"]), (None, True))
        self.assertIn("the work stays with it here", self.comments()[0][2]["body"])
        self.controller.send_rollover_notices()
        self.assertIn("staying with Cursor on its branch", self.mailer.sent[0][2])

    def test_a_waiting_notice_finds_the_pull_request_from_the_snapshot(self):
        def limited(*args, **kwargs):
            raise build_controller.WorkersLimited("2026-12-19T07:00:00+00:00", stays=True)
        self.remote.cursor = limited
        self.record.pop("pr")
        snapshot = self.limited_snapshot()
        snapshot["git"]["branches"] = [{"branch": "cursor/one", "prUrl": "https://github.com/CharitonMedia/togavsu/pull/7"}]
        self.controller.process(SPEC, self.record, snapshot, BASE)
        self.assertEqual(self.controller.state["rollover_notices"][0]["pr"], 7)
        self.assertEqual(len(self.comments()), 1)

    def test_a_failed_waiting_comment_is_tried_again(self):
        def limited(*args, **kwargs):
            raise build_controller.WorkersLimited("2026-12-19T07:00:00+00:00", stays=True)
        self.remote.cursor = limited
        real = self.remote.gh
        self.remote.gh = lambda *a, **k: (_ for _ in ()).throw(RuntimeError("gh: Server Error (HTTP 502)"))
        self.controller.process(SPEC, self.record, self.limited_snapshot(), BASE)
        self.assertIs(self.controller.state["rollover_notices"][0]["commented"], False)
        self.remote.gh = real
        self.controller.process(SPEC, self.record, self.limited_snapshot(), BASE)
        self.assertIs(self.controller.state["rollover_notices"][0]["commented"], True)
        self.assertEqual(len(self.comments()), 1)

    def test_a_lane_that_meets_a_limit_another_lane_found_is_told_once(self):
        def limited(*args, **kwargs):
            raise build_controller.WorkersLimited("2026-12-19T07:00:00+00:00", stays=True)
        self.remote.cursor = limited
        self.remote.limits = lambda: {"cursor-tag": {"since": "2026-12-19T03:00:00+00:00", "reset_given": True,
                                                     "until": "2026-12-19T07:00:00+00:00", "detail": "limit"}}
        snapshot = {"status": "FINISHED", "run_id": "run-old", "git": {"branches": []}}
        for _ in range(2):
            self.controller.followup("one", self.record, snapshot, "sync:abc", "Merge main", repair=False)
        notices = self.controller.state["rollover_notices"]
        self.assertEqual(len(notices), 1)
        self.assertTrue(notices[0]["stays"])

    def test_a_launch_that_finds_every_worker_limited_is_known_unsent(self):
        del self.controller.tasks["one"]

        def limited(*args, **kwargs):
            raise build_controller.WorkersLimited("2026-12-19T07:00:00+00:00")
        self.remote.cursor = limited
        self.controller.launch(SPEC, BASE)
        record = self.controller.tasks["one"]
        self.assertTrue(record["launch_unsent"])  # So no tick asks Cursor about an agent ID nothing was sent for.
        self.assertNotIn("submitted", record)
        self.assertEqual(self.controller.occupied, 0)
        self.remote.cursor = lambda method, path, body=None: {"id": record["agent_id"], "status": "CREATING"}
        self.controller.launch(SPEC, BASE)
        self.assertNotIn("launch_unsent", record)
        self.assertTrue(record["submitted"])

    def test_unsent_notices_outlive_the_history_cap(self):
        notices = self.controller.state.setdefault("rollover_notices", [])
        notices.append({"task": "one", "from": "cursor-tag", "to": "zen", "until": "u", "sent": False})
        notices.extend({"task": "x", "from": "cursor-tag", "to": "zen", "until": "u", "sent": True} for _ in range(60))
        self.controller.add_notice("one", self.record, {"from": "cursor-tag", "to": "zen", "until": "u"}, comment=False)
        kept = self.controller.state["rollover_notices"]
        self.assertEqual(len([n for n in kept if n["sent"]]), 50)
        self.assertEqual(len([n for n in kept if not n["sent"]]), 2)  # Both unsent emails still go out.

    def test_finished_run_with_a_limit_note_is_not_rolled_over(self):
        snapshot = self.limited_snapshot()
        snapshot["status"] = "FINISHED"
        with patch.object(self.controller, "roll_over") as roll:
            try:
                self.controller.process(SPEC, self.record, snapshot, BASE)
            except Exception:
                pass
        roll.assert_not_called()


class RolloverWorkflowTests(unittest.TestCase):
    """The lane workflow's dispatch check and result step for OpenCode workers and usage limits."""

    def text(self):
        return (Path(__file__).resolve().parents[1] / ".github/workflows/lane-agent.yml").read_text()

    def validate(self, worker, model, branch="claude/togavsu-one-12345678"):
        text = self.text()
        step = text[text.index("- name: Validate dispatch"):]
        body = step[step.index("<<'PY'\n") + len("<<'PY'\n"):]
        script = "\n".join(l[10:] for l in body[:body.index("\n          PY\n")].splitlines())
        env = dict(os.environ, LANE_AGENT=LANE_AGENT, LANE_RUN="run-12345678-1234-4234-8234-123456789abc",
                   LANE_TASK="one", LANE_BRANCH=branch, LANE_BASE="a" * 40, LANE_WORKER=worker, LANE_MODEL=model,
                   GITHUB_ACTOR="pattalkslaw-del", GITHUB_REF="refs/heads/main", GITHUB_RUN_ATTEMPT="1")
        return subprocess.run([sys.executable, "-I", "-c", script], env=env, capture_output=True, text=True).returncode

    def test_dispatch_check_takes_model_lists_only_for_opencode_workers(self):
        self.assertEqual(self.validate("local", "qwen4-xenithium-b70-1,qwen4-xenithium-b70-2"), 0)
        self.assertEqual(self.validate("zen", "deepseek-v4.1-flash-free"), 0)
        self.assertEqual(self.validate("cheaper-free", "beam-contributor,flint-v1.1"), 0)
        self.assertEqual(self.validate("cheaper-paid", "deepseek-v4.1-flash-1214"), 0)
        for worker, model in (("codex", "gpt-6.2-sol"), ("cursor", "auto"), ("go", "glm-5.4"),
                              ("openrouter", "openai/gpt-5"), ("cheaper-paid", "other"), ("zen", "x")):
            self.assertNotEqual(self.validate(worker, model), 0)
        self.assertNotEqual(self.validate("zen", "deepseek-v4.1-flash-free", branch="other/togavsu-one"), 0)
        # The controller's patterns mirror the workflow's.
        self.assertTrue(re.fullmatch(build_controller.LANE_MODELS_PATTERN, ",".join(NVIDIA_MODELS)))

    def test_a_model_passed_over_in_its_check_does_not_mark_the_worker_limited(self):
        run = self.text()[self.text().index("- name: Run assignment"):self.text().index("- name: Stop Postgres for Codex")]
        loop = run[run.index('for model in "${models[@]}"'):run.index('echo "Running on $provider/$chosen"')]
        # Check errors go to their own file and join the worker's error output only when no model answered.
        self.assertIn('>> "$RUNNER_TEMP/lane-probe-errors.txt"', loop)
        self.assertNotIn('} >> "$errors"', loop)
        self.assertLess(loop.index('if [ -z "$chosen" ]'), loop.index('cat "$RUNNER_TEMP/lane-probe-errors.txt" >> "$errors"'))
        self.assertIn('rm -f "$RUNNER_TEMP/lane-probe-errors.txt"', loop[loop.rindex("fi"):])

    def run_step(self, model, fake):
        # Runs the Run assignment step for an nvidia lane with a stand-in opencode on PATH.
        text = self.text()
        step = text[text.index("- name: Run assignment"):text.index("- name: Stop Postgres for Codex")]
        body = step[step.index("run: |\n") + len("run: |\n"):]
        script = "\n".join(l[10:] for l in body.splitlines())
        temp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, temp)
        (temp / "bin").mkdir()
        (temp / "bin" / "opencode").write_text("#!/bin/bash\n" + fake)
        (temp / "bin" / "opencode").chmod(0o755)
        (temp / "lane-out").mkdir()
        (temp / "lane-out" / "prompt.md").write_text("Build it.")
        env = dict(os.environ, RUNNER_TEMP=str(temp), LANE_WORKER="nvidia", LANE_MODEL=model, LANE_PROBE_SECONDS="20",
                   PATH=str(temp / "bin") + os.pathsep + os.environ["PATH"])
        result = subprocess.run(["bash", "-e", "-c", script], env=env, capture_output=True, text=True, cwd=temp)
        return result, temp

    def test_opencode_lane_uses_the_first_model_that_answers(self):
        fake = ('m=""; while [ $# -gt 0 ]; do [ "$1" = -m ] && m="$2"; shift; done; input=$(cat)\n'
                'case "$m" in nvidia/first) echo "Error: Provider request failed with HTTP 429"; exit 1;;\n'
                '  nvidia/second) if [ "$input" = "Build it." ]; then echo "panic: build broke" >&2; exit 2; fi; echo ready;;\n'
                'esac\n')
        result, temp = self.run_step("first,second", fake)
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertIn("Running on nvidia/second", result.stdout)
        errors = (temp / "lane-errors.txt").read_text()
        self.assertIn("panic: build broke", errors)
        self.assertNotIn("429", errors)  # The passed-over model's limit is not the worker's.
        self.assertIn("opencode second exit 2", (temp / "lane-claude.json").read_text())
        none, temp = self.run_step("first", fake)
        self.assertEqual(none.returncode, 1)
        self.assertIn("HTTP 429", (temp / "lane-errors.txt").read_text())
        self.assertIn("no OpenCode model answered", (temp / "lane-claude.json").read_text())

    def test_each_opencode_worker_gets_only_its_own_key_and_a_pinned_cli(self):
        text = self.text()
        run = text[text.index("- name: Run assignment"):text.index("- name: Stop Postgres for Codex")]
        # Only the restricted LawLab gateway token reaches a model worker.
        self.assertIn("BUILD_GATEWAY_TOKEN: ${{ startsWith(inputs.task, 'pr-') && steps.scoped.outputs.token || (!startsWith(inputs.task, 'pr-') && secrets.TOGAVSU_BUILD_GATEWAY_TOKEN) || '' }}", run)
        for key in ("OPENCODE_API_KEY", "OPENROUTER_API_KEY", "NVIDIA_API_KEY", "CURSOR_API_KEY"):
            self.assertNotIn(key + ":", run)
        self.assertIn("SECRET_GATEWAY: ${{ startsWith(inputs.task, 'pr-') && steps.scoped.outputs.token || (!startsWith(inputs.task, 'pr-') && secrets.TOGAVSU_BUILD_GATEWAY_TOKEN) || '' }}", text)
        install = text[text.index("- name: Install OpenCode CLI"):text.index("- name: Check Codex sign-in")]
        self.assertIn("sha256sum --check --strict", install)
        self.assertIn('"$bin" --version', install)  # GITHUB_PATH reaches only later steps.
        self.assertNotIn("\n          opencode --version", install)
        self.assertIn("OPENCODE_SHA256:", install)
        self.assertIn('"mcp": {}', install)
        self.assertIn('"share": "disabled"', install)
        self.assertNotIn("secrets.NVIDIA_API_KEY", text)


class RolloverPackageTests(unittest.TestCase):
    TOKEN, CURSOR = LanePackageScanTests.TOKEN, LanePackageScanTests.CURSOR
    setUp = LanePackageScanTests.setUp
    git = LanePackageScanTests.git
    commit = LanePackageScanTests.commit
    package = LanePackageScanTests.package

    def result(self):
        return json.loads((self.runner / "lane-pack" / "lane-result.json").read_text())

    def test_failed_worker_with_a_limit_message_reports_it(self):
        (self.runner / "lane-errors.txt").write_text("starting\nError: Provider request failed with HTTP 429: Too Many "
                                                      "Requests\nRetry-After: 3959\nother noise\n")
        result = self.package(CLAUDE_OUTCOME="failure")
        self.assertEqual(result.returncode, 0, result.stderr)
        limit = self.result()["limit"]
        self.assertIn("HTTP 429", limit["text"])
        self.assertNotIn("other noise", limit["text"])
        self.assertEqual(limit["retry_after"], 3959)

    def test_reset_time_on_its_own_line_reaches_the_controller(self):
        (self.runner / "lane-errors.txt").write_text("Usage limit reached\nYour allowance resets at 2026-12-20T09:00:00Z\n"
                                                      "Your allowance resets next week\n")
        self.assertEqual(self.package(CLAUDE_OUTCOME="failure").returncode, 0)
        text = self.result()["limit"]["text"]
        self.assertIn("2026-12-20T09:00:00Z", text)
        self.assertEqual(build_controller.limit_reset(text, None, dt.datetime(2026, 12, 19, tzinfo=dt.timezone.utc)),
                         dt.datetime(2026, 12, 20, 9, tzinfo=dt.timezone.utc))
        shutil.rmtree(self.runner / "lane-pack")
        (self.runner / "lane-errors.txt").write_text("Tests failed\nretry after the fix\n")
        self.assertEqual(self.package(CLAUDE_OUTCOME="failure").returncode, 0)
        self.assertIsNone(self.result()["limit"])  # A reset-like line alone is not a limit.

    def test_success_or_another_failure_reports_no_limit(self):
        (self.runner / "lane-errors.txt").write_text("usage limit reached\n")
        self.assertEqual(self.package(CLAUDE_OUTCOME="success").returncode, 0)
        self.assertIsNone(self.result()["limit"])
        shutil.rmtree(self.runner / "lane-pack")
        (self.runner / "lane-errors.txt").write_text("panic: nil pointer\n")
        self.assertEqual(self.package(CLAUDE_OUTCOME="failure").returncode, 0)
        self.assertIsNone(self.result()["limit"])

    def test_a_recovered_429_before_another_failure_is_not_a_limit(self):
        (self.runner / "lane-errors.txt").write_text("Error: HTTP 429 Too Many Requests, retrying\nretried\n"
                                                     "Error: build failed: undefined: Store\n")
        self.assertEqual(self.package(CLAUDE_OUTCOME="failure").returncode, 0)
        self.assertIsNone(self.result()["limit"])
        shutil.rmtree(self.runner / "lane-pack")
        (self.runner / "lane-errors.txt").write_text("HTTP 429 Too Many Requests\nRetry-After: 900\nretried\n"
                                                     "panic: build broke\n")
        self.assertEqual(self.package(CLAUDE_OUTCOME="failure").returncode, 0)
        self.assertIsNone(self.result()["limit"])

    def test_only_the_final_limits_retry_after_counts(self):
        (self.runner / "lane-errors.txt").write_text("HTTP 429 Too Many Requests\nRetry-After: 3600\nretried\n"
                                                     "Error: HTTP 429 Too Many Requests\nRetry-After: 60\n")
        self.assertEqual(self.package(CLAUDE_OUTCOME="failure").returncode, 0)
        self.assertEqual(self.result()["limit"]["retry_after"], 60)
        self.assertNotIn("3600", self.result()["limit"]["text"])

    def test_an_opencode_lane_never_reads_its_final_text_for_a_limit(self):
        # The lane writes that file itself from OpenCode's exit status, so its result is the model's own words.
        (self.runner / "lane-claude.json").write_text(json.dumps({"result": "Tests hit HTTP 429 from the stub.",
                                                                   "is_error": True}))
        self.assertEqual(self.package(CLAUDE_OUTCOME="failure", LANE_WORKER="zen").returncode, 0)
        self.assertIsNone(self.result()["limit"])

    def test_a_long_work_summary_is_not_read_for_a_limit(self):
        (self.runner / "lane-claude.json").write_text(json.dumps({"result": "Worked on the upload handler. " * 20
                                                                   + "Rate limit exceeded responses now retry."}))
        self.assertEqual(self.package(CLAUDE_OUTCOME="failure").returncode, 0)
        self.assertIsNone(self.result()["limit"])
        shutil.rmtree(self.runner / "lane-pack")
        (self.runner / "lane-claude.json").write_text(json.dumps({"result": "Tests failed because the endpoint returned "
                                                                   "HTTP 429", "is_error": False}))
        self.assertEqual(self.package(CLAUDE_OUTCOME="failure").returncode, 0)
        self.assertIsNone(self.result()["limit"])  # A finished worker describing a failure is not a limit.
        shutil.rmtree(self.runner / "lane-pack")
        (self.runner / "lane-claude.json").write_text(json.dumps({"result": "Claude AI usage limit reached|1797652800",
                                                                   "is_error": True}))
        self.assertEqual(self.package(CLAUDE_OUTCOME="failure").returncode, 0)
        self.assertIn("usage limit reached", self.result()["limit"]["text"])

    def test_key_in_a_limit_message_withholds_the_result(self):
        key = "nvapi-" + "Kq7" * 20
        (self.runner / "lane-errors.txt").write_text("HTTP 429 for key " + key + "\n")
        result = self.package(CLAUDE_OUTCOME="failure", SECRET_NVIDIA=key, LANE_WORKER="nvidia")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("credential", result.stderr)
        shutil.rmtree(self.runner / "lane-pack")
        # A key-shaped string that is not this run's key loses its line instead.
        (self.runner / "lane-errors.txt").write_text("HTTP 429 for key nvapi-" + "Zz9" * 20 + "\nRate limit exceeded\n")
        self.assertEqual(self.package(CLAUDE_OUTCOME="failure").returncode, 0)
        self.assertEqual(self.result()["limit"]["text"], "Rate limit exceeded")


if __name__ == "__main__":
    unittest.main()
