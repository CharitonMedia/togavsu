"""Exercise the LawLab guard and evidence handling without a reviewer sign-in."""

import importlib.util
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch


ROOT = Path(__file__).resolve().parents[1]
GUARD = ROOT / "docs/build/runner-guard"
SPEC = importlib.util.spec_from_file_location("lawlab", GUARD / "lawlab-checkpoint.py")
lawlab = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(lawlab)


class LawLabTests(unittest.TestCase):
    def setUp(self):
        ref = {"repo": {"full_name": lawlab.REPO}, "sha": "a" * 40}
        self.pr = dict(state="open", number=222, base=dict(ref, ref=lawlab.BASE_BRANCH),
                       head=dict(ref, sha="b" * 40), labels=[], title="Proposal", body="Scope")
        self.current = lawlab.review_context(self.pr)
        sys.path.insert(0, str(ROOT / "scripts"))
        from check_review import digest
        self.contract = {"scope": "Review proposal", "criteria": {"TEST-01": "Review proposal"}}
        self.contract_digest = digest(self.contract)
        lock = patch("check_review.locked_contract", return_value=self.contract)
        lock.start()
        self.addCleanup(lock.stop)
        owner = {"login": lawlab.OWNER}
        self.run_record = dict(path=lawlab.WORKFLOW_PATH, event="workflow_dispatch", head_branch="main",
                               run_attempt=1, actor=owner, triggering_actor=owner,
                               head_repository={"full_name": lawlab.REPO}, status="completed", conclusion="success",
                               display_title="LawLab integration checkpoint for PR 222 request 104", id=32, run_number=5,
                               created_at="2026-12-13T21:14:00Z")
        self.admission = dict(id=110, context=lawlab.admission_context("104"), state="pending",
                              creator=owner, description="Owner-authorized LawLab run",
                              target_url=lawlab.run_url(32))
        requests = patch.object(lawlab, "latest_request", return_value="104")
        self.latest_request = requests.start()
        self.addCleanup(requests.stop)

    def evidence(self, directory):
        (directory / "review-context.json").write_text(json.dumps(self.current), encoding="utf-8")
        report = dict(reviewed_base=self.current["base"], reviewed_head=self.current["head"],
                      task_id="unassigned", review_complete=True, summary="Proposal reviewed", findings=[],
                      advisories=["Consider an example in a follow-up."], contract_digest=self.contract_digest)
        (directory / "review-result.json").write_text(json.dumps(report), encoding="utf-8")

    def test_fresh_publication_and_changed_context(self):
        with tempfile.TemporaryDirectory() as temp:
            self.evidence(Path(temp))
            env = {"PR_NUMBER": "222", "GITHUB_RUN_ID": "32"}
            args = ["lawlab", "publish", temp]
            run = dict(self.run_record, status="in_progress", conclusion=None)
            evidence_reads = [self.pr, run, [self.admission]]
            with patch.dict(os.environ, env), patch.object(sys, "argv", args):
                with patch.object(lawlab, "github", side_effect=[*evidence_reads, self.pr, {}]) as api:
                    with self.assertRaises(SystemExit) as result:
                        lawlab.main()
                    self.assertEqual(result.exception.code, 0)
                    endpoint, status = api.call_args.args
                    self.assertEqual(endpoint, "/statuses/" + self.current["head"])
                    self.assertEqual(status["state"], "success")
                    self.assertEqual(status["context"], lawlab.verdict_context("104"))
                for changed in [dict(self.pr, base=dict(self.pr["base"], sha="c" * 40)),
                                dict(self.pr, title="New scope")]:
                    with patch.object(lawlab, "github", side_effect=[*evidence_reads, changed]) as api:
                        with self.assertRaisesRegex(SystemExit, "changed"):
                            lawlab.main()
                        self.assertEqual(api.call_count, 4)
                    self.assertNotEqual(lawlab.status_context(self.current),
                                        lawlab.status_context(lawlab.review_context(changed)))
                self.latest_request.side_effect = ["104", "105"]
                with patch.object(lawlab, "github", side_effect=evidence_reads) as api:
                    with self.assertRaisesRegex(SystemExit, "newer owner request"):
                        lawlab.main()
                    self.assertEqual(api.call_count, 3)

    def test_publication_rejects_off_schema_review_even_with_a_clean_pass(self):
        with tempfile.TemporaryDirectory() as temp:
            evidence = Path(temp)
            self.evidence(evidence)
            result = evidence / "review-result.json"
            clean = json.loads(result.read_text(encoding="utf-8"))
            invalid_reports = (
                dict(clean, extra="unexpected"),
                dict(clean, findings=[dict(priority="P2", file="test", detail="finding", extra=True)]),
            )
            for invalid in invalid_reports:
                with self.subTest(invalid=invalid):
                    result.write_text(json.dumps(invalid), encoding="utf-8")
                    with patch.dict(os.environ, {"PR_NUMBER": "222", "GITHUB_RUN_ID": "32"}):
                        with patch.object(sys, "argv", ["lawlab", "publish", temp]):
                            with patch.object(lawlab, "github", return_value=self.pr) as api:
                                with self.assertRaisesRegex(SystemExit, "Review evidence rejected"):
                                    lawlab.main()
                                api.assert_called_once_with("/pulls/222")

    def test_verify_downloads_only_the_trusted_run_and_validates_the_files(self):
        run = self.run_record
        real_run = subprocess.run

        def download(command, **kwargs):
            if command[0] == "gh":
                self.assertEqual(command[:-1], ["gh", "run", "download", "32", "--repo", f"github.com/{lawlab.REPO}",
                                               "--name", "lawlab-checkpoint-1", "--dir"])
                self.evidence(Path(command[-1]))
                return subprocess.CompletedProcess(command, 0)
            return real_run(command, **kwargs)

        admission = self.admission
        with patch.object(lawlab, "github", side_effect=[run, [admission], self.pr, self.pr]) as api:
            with patch.object(lawlab.subprocess, "run", side_effect=download):
                self.assertEqual(lawlab.verify_run("32", self.current), 0)
            self.assertIn(f"/commits/{lawlab.ADMISSION_ANCHOR}/statuses?", api.call_args_list[1].args[0])
        changed = dict(self.pr, body="Updated during verification")
        with patch.object(lawlab, "github", side_effect=[run, [admission], self.pr, changed]):
            with patch.object(lawlab.subprocess, "run", side_effect=download):
                with self.assertRaisesRegex(SystemExit, "changed while verifying"):
                    lawlab.verify_run("32", self.current)
        for change in (dict(run_attempt=2), dict(triggering_actor={"login": "collaborator"}),
                       dict(path=".github/workflows/other.yml")):
            with patch.object(lawlab, "github", return_value=dict(run, **change)):
                with patch.object(lawlab.subprocess, "run") as process:
                    with self.assertRaisesRegex(SystemExit, "fresh owner dispatch"):
                        lawlab.verify_run("32", self.current)
                    process.assert_not_called()

    def test_only_the_bound_run_gets_a_snapshot(self):
        with tempfile.TemporaryDirectory() as temp:
            output = Path(temp) / "outputs"
            env = {"PR_NUMBER": "222", "LAWLAB_REQUEST": "104", "GITHUB_RUN_ID": "32",
                   "GITHUB_OUTPUT": str(output)}
            for records in ([], [dict(self.admission, creator={"login": "github-actions[bot]"})]):
                with patch.dict(os.environ, env), patch.object(sys, "argv", ["lawlab", "admit"]):
                    with patch.object(lawlab, "github", side_effect=[self.pr, *([records] * 7)]), \
                            patch.object(lawlab.time, "sleep") as pause:
                        with self.assertRaisesRegex(SystemExit, "no matching owner authorization"):
                            lawlab.main()
                        self.assertEqual(pause.call_count, 6)
                    self.assertFalse(output.exists())
            with patch.dict(os.environ, env), patch.object(sys, "argv", ["lawlab", "admit"]):
                with patch.object(lawlab, "github", side_effect=[self.pr, [], [self.admission]]) as api, \
                        patch.object(lawlab.time, "sleep") as pause:
                    lawlab.main()
                pause.assert_called_once_with(5)
                self.assertEqual(api.call_count, 3)
                self.assertEqual(output.read_text().strip(), "snapshot=" + lawlab.status_context(self.current))
            env["LAWLAB_SNAPSHOT"] = lawlab.status_context(self.current)
            updated = dict(self.pr, title="Edited after admission")
            with patch.dict(os.environ, env), patch.object(sys, "argv", ["lawlab", "prepare"]):
                with patch.object(lawlab, "github", return_value=updated):
                    with self.assertRaisesRegex(SystemExit, "changed after LawLab admission"):
                        lawlab.main()

    def test_admission_writes_no_status_for_ineligible_prs(self):
        ineligible = {
            "closed": dict(self.pr, state="closed"),
            "fork": dict(self.pr, head=dict(self.pr["head"], repo={"full_name": "other/togavsu"})),
            "wrong base": dict(self.pr, base=dict(self.pr["base"], ref="main")),
            "assigned task": dict(self.pr, labels=[{"name": "togavsu-task:control"}]),
        }
        with patch.dict(os.environ, {"PR_NUMBER": "222"}), patch.object(sys, "argv", ["lawlab", "admit"]):
            for case, pr in ineligible.items():
                with self.subTest(case=case), patch.object(lawlab, "github", return_value=pr) as api:
                    with self.assertRaises(SystemExit):
                        lawlab.main()
                    api.assert_called_once_with("/pulls/222")

    def test_deleted_run_keeps_its_original_owner_binding(self):
        forged = dict(self.admission, id=109, creator={"login": "github-actions[bot]"},
                      target_url=lawlab.run_url(31))
        replacement = dict(self.admission, id=111, target_url=lawlab.run_url(33))
        with patch.object(lawlab, "github", return_value=[replacement, self.admission, forged]):
            lawlab.require_admission(32, "104")
            for replay in (31, 33):
                with self.subTest(replay=replay):
                    with self.assertRaisesRegex(SystemExit, "no matching owner authorization"):
                        lawlab.require_admission(replay, "104")

    def test_dispatch_binds_only_the_run_id_from_github(self):
        for result in ({"workflow_run_id": 32}, {}, subprocess.CalledProcessError(1, "gh")):
            with self.subTest(result=result):
                def cli(command, **kwargs):
                    if "user" in command:
                        return lawlab.OWNER
                    if command[-3].endswith("/dispatches"):
                        self.assertEqual(json.loads(kwargs["input"]),
                                         {"ref": "main", "inputs": {"pr": "222", "request": "105"}})
                        if isinstance(result, Exception):
                            raise result
                        return json.dumps(result)
                    self.assertTrue(command[-3].endswith(f"/statuses/{lawlab.ADMISSION_ANCHOR}"))
                    self.assertEqual(json.loads(kwargs["input"])["context"], lawlab.request_context(222))
                    return '{"id": 105}'

                with patch.object(lawlab.subprocess, "check_output", side_effect=cli):
                    with patch.object(lawlab.subprocess, "run") as post:
                        if isinstance(result, dict) and "workflow_run_id" in result:
                            lawlab.dispatch(self.current)
                            pending, binding = [json.loads(call.kwargs["input"]) for call in post.call_args_list]
                            self.assertEqual(binding["target_url"], lawlab.run_url(32))
                            self.assertEqual(binding["context"], lawlab.admission_context("105"))
                        else:
                            with self.assertRaises((SystemExit, subprocess.CalledProcessError)):
                                lawlab.dispatch(self.current)
                            post.assert_called_once()
                            pending = json.loads(post.call_args.kwargs["input"])
                        self.assertEqual(pending["context"], lawlab.verdict_context("105"))
                        self.assertEqual(pending["state"], "pending")

    def test_verifier_metadata_uses_the_signed_in_cli(self):
        with patch.dict(os.environ, {"GH_TOKEN": ""}):
            response = subprocess.CompletedProcess([], 0, json.dumps(self.pr), "")
            with patch.object(lawlab.subprocess, "run", return_value=response) as process:
                self.assertEqual(lawlab.github("/pulls/222"), self.pr)
                self.assertEqual(process.call_args.args[0],
                                 ["gh", "api", "--hostname", "github.com", f"repos/{lawlab.REPO}/pulls/222"])

    def test_live_base_must_be_an_ancestor_of_the_head(self):
        with tempfile.TemporaryDirectory() as temp:
            git = ["git", "-C", temp, "-c", "user.name=Test", "-c", "user.email=test@example.com",
                   "-c", "commit.gpgsign=false", "-c", f"core.hooksPath={temp}/no-hooks"]

            def run(*args):
                return subprocess.check_output([*git, *args], text=True).strip()

            run("init", "-q", "-b", "integration")
            run("commit", "-q", "--allow-empty", "-m", "common base")
            fork = run("rev-parse", "HEAD")
            run("commit", "-q", "--allow-empty", "-m", "updated integration base")
            base = run("rev-parse", "HEAD")
            run("switch", "-q", "-c", "proposal", fork)
            run("commit", "-q", "--allow-empty", "-m", "proposal head")
            with self.assertRaisesRegex(SystemExit, "Update the pull request branch"):
                lawlab.require_current_base(git, {"base": base, "head": run("rev-parse", "HEAD")})
            run("merge", "-q", "--no-edit", "integration")
            lawlab.require_current_base(git, {"base": base, "head": run("rev-parse", "HEAD")})

    def test_patch_ignores_candidate_diff_attributes(self):
        probe = subprocess.run(["git", "--attr-source=HEAD", "--version"], capture_output=True)
        if probe.returncode:
            self.skipTest("attribute-independent diff requires Git 2.41 or newer")
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            git = ["git", "-C", temp, "-c", "user.name=Test", "-c", "user.email=test@example.com",
                   "-c", "commit.gpgsign=false", "-c", f"core.hooksPath={temp}/no-hooks"]

            def run(*args):
                return subprocess.check_output([*git, *args], text=True).strip()

            run("init", "-q", "-b", "integration")
            source = root / "reviewed.py"
            source.write_text("allow = False\n", encoding="utf-8")
            run("add", "reviewed.py")
            run("commit", "-qm", "base")
            base = run("rev-parse", "HEAD")
            source.write_text("allow = True\n", encoding="utf-8")
            (root / ".gitattributes").write_text("*.py -diff\n", encoding="utf-8")
            run("add", "reviewed.py", ".gitattributes")
            run("commit", "-qm", "candidate")
            revision = f"{base}...HEAD"
            self.assertIn("Binary files a/reviewed.py and b/reviewed.py differ", run("diff", revision))
            output = root / "review.diff"
            with output.open("wb") as diff:
                lawlab.write_review_patch(git, revision, diff)
            patch = output.read_text(encoding="utf-8")
            self.assertIn("-allow = False", patch)
            self.assertIn("+allow = True", patch)

    @unittest.skipUnless(sys.platform != "win32" and shutil.which("bash"), "requires bash")
    def test_runner_rejects_reruns_before_contacting_github(self):
        with tempfile.TemporaryDirectory() as temp:
            calls = Path(temp) / "called-git"
            git = Path(temp) / "git"
            git.write_text('#!/bin/sh\ntouch "$CALLS"\nprintf "%s\\trefs/heads/main\\n" "$GITHUB_WORKFLOW_SHA"\n')
            git.chmod(0o755)
            # End the hook's ancestry walk before it can inspect the actual CI worker.
            ps = Path(temp) / "ps"
            ps.write_text("#!/bin/sh\nprintf '1\\n'\n", encoding="utf-8")
            ps.chmod(0o755)
            env = dict(os.environ, PATH=temp + os.pathsep + os.environ["PATH"], CALLS=str(calls),
                       GITHUB_REPOSITORY=lawlab.REPO, GITHUB_EVENT_NAME="workflow_dispatch",
                       GITHUB_REF="refs/heads/main", GITHUB_ACTOR=lawlab.OWNER,
                       GITHUB_WORKFLOW_REF=f"{lawlab.REPO}/{lawlab.WORKFLOW_PATH}@refs/heads/main",
                       GITHUB_WORKFLOW_SHA="a" * 40, GITHUB_RUN_ATTEMPT="2")
            command = ["bash", str(GUARD / "lawlab-job-started.sh")]
            rejected = subprocess.run(command, env=env, capture_output=True, text=True)
            self.assertNotEqual(rejected.returncode, 0)
            self.assertIn("dispatch a fresh review", rejected.stdout)
            self.assertFalse(calls.exists())
            accepted = subprocess.run(command, env=dict(env, GITHUB_RUN_ATTEMPT="1"),
                                      capture_output=True, text=True)
            self.assertEqual(accepted.returncode, 0, accepted.stdout + accepted.stderr)
            self.assertTrue(calls.exists())

    def test_workflow_artifact_pins_and_attempt(self):
        workflows = ROOT / ".github/workflows"
        core = (workflows / "codex-checkpoint.yml").read_text(encoding="utf-8")
        integration = (workflows / "lawlab-checkpoint.yml").read_text(encoding="utf-8")
        upload, = (line.strip() for line in core.splitlines() if "uses: actions/upload-artifact@" in line)
        self.assertIn(upload, [line.strip() for line in integration.splitlines()])
        self.assertIn("name: lawlab-checkpoint-${{ github.run_attempt }}", integration)
        self.assertIn("format('lawlab-rejected-{0}-{1}', github.run_id, github.run_attempt)", integration)
        self.assertIn("format('lawlab-checkpoint-request-{0}', inputs.request)", integration)
        self.assertIn("  review:\n    needs: admit\n    if: github.run_attempt == '1'\n", integration)
        self.assertIn("group: togavsu-lawlab-review", integration)
        self.assertIn("lawlab-checkpoint.py admit", integration)

    def test_commit_status_permissions_follow_the_journal_access(self):
        integration = (ROOT / ".github/workflows/lawlab-checkpoint.yml").read_text(encoding="utf-8")
        admit, review_and_publish = integration.split("\n  review:\n")
        review, publish = review_and_publish.split("\n  publish:\n")
        for job in (admit, review):
            self.assertIn("\n      statuses: read\n", job)
            self.assertNotIn("\n      statuses: write\n", job)
        self.assertIn("\n      statuses: write\n", publish)


if __name__ == "__main__":
    unittest.main()
