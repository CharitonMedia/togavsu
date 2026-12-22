import http.server
import json
import re
import os
import shutil
import subprocess
import sys
import tempfile
import textwrap
import threading
import unittest
from pathlib import Path
from unittest.mock import patch

from check_review import append_only, digest, locked_contract, validate


class ReviewGateTests(unittest.TestCase):
    def setUp(self):
        self.base, self.head = "a"*40, "b"*40
        self.contract = locked_contract({"task_id": "contracts"})
        self.report = dict(reviewed_base=self.base, reviewed_head=self.head, task_id="contracts",
                           contract_digest=digest(self.contract), review_complete=True, summary="Reviewed bounded scope",
                           findings=[], advisories=[])
        self.blocker = dict(priority="P1", file="internal/settings/registry.go",
                            detail="The setup setting is not persisted.",
                            impact="First-run setup cannot finish.", kind="acceptance",
                            criterion="AC-001", criterion_text=self.contract["criteria"]["AC-001"],
                            base_evidence="", head_evidence="The first-run setup write returns without persisting the value.")

    def test_accepts_current_clean_review(self):
        self.assertEqual(validate(self.report, self.base, self.head, contract=self.contract), "pass")

    def test_rejects_stale_head_or_base(self):
        for field in ["reviewed_head", "reviewed_base"]:
            report = dict(self.report, **{field:"c"*40})
            with self.assertRaises(ValueError):
                validate(report,self.base,self.head,contract=self.contract)

    def test_rejects_incomplete_or_malformed_output(self):
        for change in (dict(review_complete=False), dict(findings=[{"detail": "defect"}]),
                       dict(summary=""), dict(advisories="Missing memo"), dict(findings=None)):
            with self.assertRaises(ValueError):
                validate(dict(self.report, **change), self.base, self.head, contract=self.contract)

    def test_rejects_missing_report(self):
        with self.assertRaises(ValueError):
            validate({},self.base,self.head,contract=self.contract)

    def test_cli_publishes_the_derived_verdict_for_the_controller(self):
        for findings, verdict, exit_code in (([], "pass", 0), ([self.blocker], "fail", 1)):
            with self.subTest(verdict=verdict), tempfile.TemporaryDirectory() as directory:
                path = Path(directory, "review-result.json")
                context = Path(directory, "review-context.json")
                summary = Path(directory, "summary.md")
                advisory = "The passing test could also be listed in the handoff memo."
                path.write_text(json.dumps(dict(self.report, findings=findings, advisories=[advisory])))
                context.write_text(json.dumps({"task_id": "contracts"}))
                result = subprocess.run(
                    [sys.executable, str(ROOT / "scripts/check_review.py"), str(path), self.base, self.head, str(context)],
                    env=dict(os.environ, GITHUB_STEP_SUMMARY=str(summary)), capture_output=True, text=True,
                )
                self.assertEqual(result.returncode, exit_code, result.stderr)
                saved = json.loads(path.read_text())
                self.assertEqual(saved["verdict"], verdict)
                self.assertEqual(json.loads(context.read_text())["validated_verdict"], verdict)
                self.assertEqual(saved["findings"], findings)
                self.assertIn(advisory, summary.read_text())

    def test_cli_keeps_malformed_reports_out_of_the_merge_artifact(self):
        for extra in ({"verdict": "pass"}, {"verdict": "fail"},
                      {"findings": [dict(self.blocker, unknown=True)]}):
            with self.subTest(extra=extra), tempfile.TemporaryDirectory() as directory:
                path = Path(directory, "review-result.json")
                context = Path(directory, "review-context.json")
                path.write_text(json.dumps(dict(self.report, **extra)))
                context.write_text(json.dumps({"task_id": "contracts"}))
                result = subprocess.run(
                    [sys.executable, str(ROOT / "scripts/check_review.py"), str(path), self.base, self.head, str(context)],
                    capture_output=True, text=True,
                )
                self.assertNotEqual(result.returncode, 0)
                self.assertFalse(path.exists())
                self.assertTrue(path.with_name("unvalidated-review.json").exists())
                self.assertNotIn("validated_verdict", json.loads(context.read_text()))

    def test_invented_criteria_and_changed_wording_are_advisory(self):
        for finding in (dict(self.blocker, criterion="NOT-APPROVED"),
                        dict(self.blocker, criterion_text="Changed acceptance requirement"),
                        dict(self.blocker, head_evidence="")):
            report = dict(self.report, findings=[finding], advisories=[])
            self.assertEqual(validate(report, self.base, self.head, contract=self.contract), "pass")
            self.assertEqual(report["findings"], [])
            self.assertIn("Not an authorized blocker", report["advisories"][0])

    def test_valid_finding_still_blocks_when_invented_one_is_removed(self):
        report = dict(self.report, findings=[self.blocker, dict(self.blocker, criterion="NEW")], advisories=[])
        self.assertEqual(validate(report, self.base, self.head, contract=self.contract), "fail")
        self.assertEqual(report["findings"], [self.blocker])

    def test_regression_needs_both_base_and_head_evidence(self):
        finding = dict(self.blocker, kind="regression", criterion="", criterion_text="",
                       base_evidence="Base checks the authorization scope.", head_evidence="Head removes that check.")
        report = dict(self.report, findings=[finding], advisories=[])
        self.assertEqual(validate(report, self.base, self.head, contract=self.contract), "fail")
        report = dict(self.report, findings=[dict(finding, base_evidence="")], advisories=[])
        with self.assertRaisesRegex(ValueError, "HOLD"):
            validate(report, self.base, self.head, contract=self.contract)

    def test_scope_rejection_is_not_a_new_acceptance_requirement(self):
        finding = dict(self.blocker, kind="scope", criterion="", criterion_text="",
                       head_evidence="A new billing feature has no place in the setup assignment.")
        report = dict(self.report, findings=[finding, self.blocker], advisories=[])
        self.assertEqual(validate(report, self.base, self.head, contract=self.contract), "fail")
        self.assertEqual(report["findings"], [finding])
        self.assertIn("Deferred until scope is corrected", report["advisories"][0])

    def test_contract_digest_and_unapproved_pr_hold(self):
        with self.assertRaisesRegex(ValueError, "exact approved acceptance contract"):
            validate(dict(self.report, contract_digest="wrong"), self.base, self.head, contract=self.contract)
        with self.assertRaisesRegex(ValueError, "HOLD"):
            locked_contract({"task_id": "contracts", "pr": 362},
                            {"version": 1, "contracts": {}, "task_digests": {}})
        with self.assertRaisesRegex(ValueError, "HOLD"):
            locked_contract({"task_id": "unknown", "pr": 7},
                            {"version": 1, "contracts": {}, "task_digests": {}})

    def test_registry_append_only_and_disallow_shadowing_old_tasks(self):
        registry = json.loads((ROOT / "docs/build/acceptance-locks.json").read_text())
        registry["contracts"] = {}
        proposal = json.loads(json.dumps(registry))
        proposal["contracts"]["pr:99999"] = {"scope": "One change", "criteria": {"X-01": "One test"},
                                                     "approved_by": "Patrick Nolan", "approval_ref": "owner approval record",
                                                     "repo": "CharitonMedia/togavsu"}
        self.assertTrue(append_only(registry, proposal))
        modified = json.loads(json.dumps(proposal))
        modified["contracts"]["pr:99999"]["criteria"]["X-02"] = "New obligation"
        self.assertFalse(append_only(proposal, modified))
        modified = json.loads(json.dumps(registry))
        modified["contracts"]["task:contracts"] = {"scope": "Replacement", "criteria": {"X-01": "New"},
                                                        "assignment_digest": "a" * 64}
        self.assertFalse(append_only(registry, modified))

    def test_exact_pasu_registry_sync_only(self):
        raw = (ROOT / "docs/build/acceptance-locks.json").read_bytes()
        registry = json.loads(raw)
        with tempfile.TemporaryDirectory() as directory:
            trusted = Path(directory)
            candidate = trusted / "candidate"
            candidate.mkdir()
            lock = Path("docs/build/acceptance-locks.json")
            (trusted / lock).parent.mkdir(parents=True)
            (trusted / lock).write_bytes(raw)
            (candidate / lock).parent.mkdir(parents=True)

            def git(*args):
                return subprocess.check_output(
                    ["git", "-C", str(candidate), *args],
                    stderr=subprocess.DEVNULL, text=True).strip()

            git("init")
            git("config", "user.name", "Synthetic test")
            git("config", "user.email", "test@example.invalid")
            git("commit", "--allow-empty", "-m", "Pasu before sync")
            base = git("rev-parse", "HEAD")

            def revision(content):
                (candidate / lock).write_bytes(content)
                git("add", str(lock))
                git("commit", "-m", "Synthetic registry candidate")
                return git("rev-parse", "HEAD")

            exact = revision(raw)
            context = {"repo": "CharitonMedia/togavsu", "pr": 384,
                       "task_id": "control", "base_ref": "build/pasu",
                       "base": base, "head": exact}
            with patch("check_review.ROOT", trusted):
                self.assertEqual(locked_contract(context, authorize_append=True),
                                 registry["contracts"]["pr:384"])
                for key, value in [("pr", 385), ("task_id", "unassigned"),
                                   ("base_ref", "main"), ("repo", "other/repo")]:
                    with self.subTest(key=key), self.assertRaises(ValueError):
                        locked_contract(dict(context, **{key: value}), authorize_append=True)
                different_bytes = revision(raw + b"\n")
                self.assertEqual(json.loads(raw + b"\n"), registry)
                with self.assertRaises(ValueError):
                    locked_contract(dict(context, head=different_bytes), authorize_append=True)
                bom_head = revision(b"\xef\xbb\xbf" + raw)
                with self.assertRaisesRegex(ValueError, "BOM"):
                    locked_contract(dict(context, head=bom_head), authorize_append=True)
                modified = json.loads(raw)
                modified["contracts"]["pr:362"]["criteria"]["P05-01"] = "changed"
                modified_head = revision(json.dumps(modified).encode())
                with self.assertRaises(ValueError):
                    locked_contract(dict(context, head=modified_head), authorize_append=True)

    def test_wrong_assignment_is_rejected_even_with_advisories_only(self):
        with self.assertRaisesRegex(ValueError, "different assignment"):
            validate(dict(self.report, advisories=["Copy the passing test into the memo."]),
                     self.base, self.head, "unassigned", self.contract)


ROOT = Path(__file__).resolve().parents[1]
WORKFLOW = (ROOT / ".github/workflows/codex-checkpoint.yml").read_text()


def step_script(name, index=0):
    """The inline Python of a workflow step, exactly as the workflow runs it."""
    step = WORKFLOW.split("- name: " + name + "\n", 1)[1].split("\n      - ", 1)[0]
    body = re.split(r"python3 (?:-I )?- <<'PY'\n", step)[index + 1].split("\n          PY", 1)[0]
    return textwrap.dedent(body)


def labels(*names):
    return [{"name": n} for n in names]


class ReviewConcurrencyTests(unittest.TestCase):
    def test_retries_do_not_cancel_current_review(self):
        block = WORKFLOW.split('concurrency:\n', 1)[1].split('jobs:\n', 1)[0]
        self.assertIn("github.run_attempt == '1' && format('pr-{0}', github.event.pull_request.number)", block)
        self.assertIn("format('run-{0}-{1}', github.run_id, github.run_attempt)", block)
        self.assertIn("cancel-in-progress: ${{ github.run_attempt == '1' }}", block)


class ReviewTargetTests(unittest.TestCase):
    def test_trusted_workspace_is_main_and_branch_targets_are_not_held_to_the_tip(self):
        steps = WORKFLOW.split("- name: Prepare exact revision context", 1)
        self.assertIn("ref: main\n", steps[0])
        self.assertNotIn("merge-base --is-ancestor", steps[1])
        self.assertIn('diff "$BASE_SHA...$HEAD_SHA" > review.diff', steps[1])


class ReviewContextTests(unittest.TestCase):
    """Label handling in the workflow's context and live-label steps."""

    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.cwd = Path(self.dir.name)
        (self.cwd / "docs/build").mkdir(parents=True)
        (self.cwd / "docs/build/tasks.json").symlink_to(ROOT / "docs" / "build" / "tasks.json")

    def context(self, *names):
        event = self.cwd / "event.json"
        event.write_text(json.dumps({"pull_request": {"number": 7, "title": "T", "body": "B", "base": {"ref": "main"}, "labels": labels(*names)}}))
        env = dict(os.environ, GITHUB_EVENT_PATH=str(event), BASE_SHA="a" * 40, HEAD_SHA="b" * 40)
        run = subprocess.run([sys.executable, "-c", step_script("Prepare exact revision context")],
                             cwd=self.cwd, env=env, capture_output=True, text=True)
        if run.returncode:
            return None
        return json.loads((self.cwd / "review-context.json").read_text())

    def test_task_id_from_labels(self):
        self.assertEqual(self.context()["task_id"], "unassigned")
        self.assertEqual(self.context("bug", "togavsu-task:control")["task_id"], "control")
        self.assertEqual(self.context()["title"], "T")

    def test_two_task_labels_or_the_reserved_name_fail_closed(self):
        self.assertIsNone(self.context("togavsu-task:a", "togavsu-task:b"))
        self.assertIsNone(self.context("togavsu-task:unassigned"))

    def test_an_empty_or_unknown_task_label_fails_closed(self):
        self.assertIsNone(self.context("togavsu-task:"))
        self.assertIsNone(self.context("togavsu-task:no-such-task"))
        self.assertEqual(self.context("togavsu-task:b3-cu3")["task_id"], "b3-cu3")

    def live(self, task_id, head, *names, title="T", text="B", base="a" * 40, ref="main", reviewed_ref="main"):
        body = json.dumps({"head": {"sha": head}, "base": {"sha": base, "ref": ref},
                           "labels": labels(*names), "title": title, "body": text}).encode()

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_response(200)
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *args):
                pass

        server = http.server.HTTPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.shutdown)
        (self.cwd / "review-context.json").write_text(json.dumps({"pr": 7, "task_id": task_id, "base_ref": reviewed_ref, "title": "T", "body": "B"}))
        env = dict(os.environ, API_URL=f"http://127.0.0.1:{server.server_port}", REPO="o/r",
                   GH_TOKEN="t", HEAD_SHA="b" * 40, BASE_SHA="a" * 40)
        env.pop("HTTP_PROXY", None); env.pop("http_proxy", None)
        env["NO_PROXY"] = env["no_proxy"] = "127.0.0.1"
        return subprocess.run([sys.executable, "-c", step_script("Validate independent verdict")],
                              cwd=self.cwd, env=env, capture_output=True, text=True).returncode

    def test_live_labels_must_still_match_the_reviewed_task(self):
        self.assertEqual(self.live("unassigned", "b" * 40), 0)
        self.assertEqual(self.live("control", "b" * 40, "togavsu-task:control"), 0)
        self.assertNotEqual(self.live("unassigned", "b" * 40, "togavsu-task:control"), 0)
        self.assertNotEqual(self.live("control", "b" * 40), 0)
        self.assertNotEqual(self.live("unassigned", "b" * 40, "togavsu-task:a", "togavsu-task:b"), 0)
        self.assertNotEqual(self.live("unassigned", "b" * 40, "togavsu-task:unassigned"), 0)

    def test_live_head_must_be_the_reviewed_head(self):
        self.assertNotEqual(self.live("unassigned", "c" * 40), 0)

    def test_live_base_must_be_the_reviewed_base(self):
        self.assertNotEqual(self.live("unassigned", "b" * 40, base="c" * 40), 0)
        self.assertNotEqual(self.live("unassigned", "b" * 40, ref="release"), 0)
        # A PR into any branch passes while its target is the one that was reviewed.
        self.assertEqual(self.live("unassigned", "b" * 40, ref="integration/x", reviewed_ref="integration/x"), 0)
        self.assertNotEqual(self.live("unassigned", "b" * 40, ref="main", reviewed_ref="integration/x"), 0)

    def test_live_title_and_description_must_be_the_reviewed_ones(self):
        self.assertNotEqual(self.live("unassigned", "b" * 40, title="Other"), 0)
        self.assertNotEqual(self.live("unassigned", "b" * 40, text="Other"), 0)

    def gate(self, task_id, path, renamed_from=None):
        shutil.rmtree(self.cwd / "candidate", ignore_errors=True)
        if not (self.cwd / "scripts").exists():
            (self.cwd / "scripts").symlink_to(ROOT / "scripts")
        repo = self.cwd / "candidate"
        git = lambda *a: subprocess.run(["git", "-C", str(repo), *a], check=True, capture_output=True, text=True).stdout.strip()
        repo.mkdir()
        git("init", "-q")
        if renamed_from:
            (repo / renamed_from).parent.mkdir(parents=True, exist_ok=True)
            (repo / renamed_from).write_text("same content, so git sees a rename\n" * 20)
            git("add", "-A")
        git("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "base")
        base = git("rev-parse", "HEAD")
        (repo / path).parent.mkdir(parents=True, exist_ok=True)
        if renamed_from:
            git("mv", renamed_from, path)
        else:
            (repo / path).write_text("x")
        git("add", "-A")
        git("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "head")
        (self.cwd / "review-context.json").write_text(json.dumps({"task_id": task_id}))
        env = dict(os.environ, BASE_SHA=base, HEAD_SHA=git("rev-parse", "HEAD"))
        return subprocess.run([sys.executable, "-c", step_script("Prepare exact revision context", 1)],
                              cwd=self.cwd, env=env, capture_output=True, text=True).returncode

    def test_gate_files_change_only_under_the_control_task(self):
        self.assertNotEqual(self.gate("unassigned", ".github/workflows/x.yml"), 0)
        self.assertNotEqual(self.gate("core-1", "scripts/check_review.py"), 0)
        self.assertEqual(self.gate("control", "docs/build/prompts/codex-review.md"), 0)
        self.assertEqual(self.gate("unassigned", "internal/core/app.go"), 0)

    def test_every_protected_controller_file_needs_the_control_task(self):
        self.assertNotEqual(self.gate("unassigned", "docs/build/AGENTS.md"), 0)
        self.assertNotEqual(self.gate("unassigned", "scripts/test_review_gate.py"), 0)
        self.assertNotEqual(self.gate("core-1", "togavsu-core-prd.md"), 0)
        self.assertEqual(self.gate("control", "docs/build/AGENTS.md"), 0)

    def test_a_labeled_task_may_change_its_workflows_but_not_the_gate(self):
        self.assertEqual(self.gate("platform", ".github/workflows/product-ci.yml"), 0)
        self.assertNotEqual(self.gate("alpha-first-run", ".github/workflows/product-ci.yml"), 0)
        self.assertNotEqual(self.gate("platform", ".github/workflows/brand-new.yml"), 0)
        self.assertNotEqual(self.gate("platform", ".github/CODEOWNERS"), 0)
        self.assertNotEqual(self.gate("unassigned", ".github/workflows/product-ci.yml"), 0)
        self.assertNotEqual(self.gate("platform", ".github/workflows/codex-checkpoint.yml"), 0)
        self.assertNotEqual(self.gate("platform", ".github/workflows/module-checkpoint.yml"), 0)

    def test_a_task_may_change_a_protected_file_it_owns_but_not_the_gate(self):
        self.assertEqual(self.gate("alpha-first-run", ".github/workflows/setup-checks.yml"), 0)
        self.assertNotEqual(self.gate("platform", ".github/workflows/setup-checks.yml"), 0)
        self.assertNotEqual(self.gate("alpha-first-run", ".github/workflows/codex-checkpoint.yml"), 0)
        self.assertNotEqual(self.gate("alpha-first-run", "scripts/build_controller.py"), 0)

    def test_runner_guard_and_workflow_doc_need_the_control_task(self):
        self.assertNotEqual(self.gate("unassigned", "docs/build/runner-guard/job-started.sh"), 0)
        self.assertNotEqual(self.gate("unassigned", "docs/build/WORKFLOW.md"), 0)
        self.assertNotEqual(self.gate("platform", "docs/build/WORKFLOW.md"), 0)
        self.assertEqual(self.gate("control", "docs/build/WORKFLOW.md"), 0)
        self.assertEqual(self.gate("control", "docs/build/runner-guard/job-started.sh"), 0)

    def test_renaming_a_protected_file_away_needs_the_control_task(self):
        self.assertNotEqual(self.gate("unassigned", "notes/agents.md", renamed_from="docs/build/AGENTS.md"), 0)
        self.assertEqual(self.gate("control", "notes/agents.md", renamed_from="docs/build/AGENTS.md"), 0)

    def test_paths_git_would_quote_are_still_checked(self):
        self.assertNotEqual(self.gate("unassigned", "docs/build/prompts/r\u00e9vision.md"), 0)
        self.assertNotEqual(self.gate("unassigned", ".github/workflows/a b.yml"), 0)


if __name__ == "__main__":
    unittest.main()
