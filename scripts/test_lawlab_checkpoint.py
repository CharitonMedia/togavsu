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
READ_LATEST_REQUEST = lawlab.latest_request


class LawLabTests(unittest.TestCase):
    def setUp(self):
        ref = {"repo": {"full_name": lawlab.REPO}, "sha": "a" * 40}
        self.pr = dict(state="open", number=222, base=dict(ref, ref=lawlab.BASE_BRANCH),
                       head=dict(ref, sha="b" * 40), labels=[], title="Proposal", body="Scope")
        self.current = lawlab.review_context(self.pr)
        owner = {"login": lawlab.OWNER}
        self.run_record = dict(path=lawlab.WORKFLOW_PATH, event="workflow_dispatch", head_branch="main",
                               run_attempt=1, actor=owner, triggering_actor=owner,
                               head_repository={"full_name": lawlab.REPO}, status="completed", conclusion="success",
                               display_title="LawLab integration checkpoint for PR 222 request 104", id=32, run_number=5,
                               created_at="2026-12-13T21:14:00Z")
        self.admission = dict(context=lawlab.admission_context(222), state="pending",
                              creator={"login": "github-actions[bot]"}, description="Authorized LawLab dispatch 5",
                              target_url=lawlab.run_url(32), created_at="2026-12-13T21:14:10Z")
        attestations = patch.object(lawlab, "has_admission_attestation", return_value=True)
        self.verify_attestation = attestations.start()
        self.addCleanup(attestations.stop)
        requests = patch.object(lawlab, "latest_request", return_value="104")
        requests.start()
        self.addCleanup(requests.stop)

    def evidence(self, directory):
        (directory / "review-context.json").write_text(json.dumps(self.current), encoding="utf-8")
        report = dict(reviewed_base=self.current["base"], reviewed_head=self.current["head"],
                      task_id="unassigned", verdict="pass", summary="Proposal reviewed", findings=[])
        (directory / "review-result.json").write_text(json.dumps(report), encoding="utf-8")

    def test_fresh_publication_and_changed_context(self):
        with tempfile.TemporaryDirectory() as temp:
            self.evidence(Path(temp))
            env = {"PR_NUMBER": "222", "GITHUB_RUN_ID": "32"}
            args = ["lawlab", "publish", temp]
            run = dict(self.run_record, status="in_progress", conclusion=None)
            listing = {"total_count": 1, "workflow_runs": [run]}
            evidence_reads = [self.pr, run, listing, [self.admission]]
            with patch.dict(os.environ, env), patch.object(sys, "argv", args):
                with patch.object(lawlab, "github", side_effect=[*evidence_reads, self.pr, {}]) as api:
                    with self.assertRaises(SystemExit) as result:
                        lawlab.main()
                    self.assertEqual(result.exception.code, 0)
                    endpoint, status = api.call_args.args
                    self.assertEqual(endpoint, "/statuses/" + self.current["head"])
                    self.assertEqual(status["state"], "success")
                    self.assertEqual(status["context"], lawlab.status_context(self.current))
                for changed in [dict(self.pr, base=dict(self.pr["base"], sha="c" * 40)),
                                dict(self.pr, title="New scope")]:
                    with patch.object(lawlab, "github", side_effect=[*evidence_reads, changed]) as api:
                        with self.assertRaisesRegex(SystemExit, "changed"):
                            lawlab.main()
                        self.assertEqual(api.call_count, 5)
                    self.assertNotEqual(lawlab.status_context(self.current),
                                        lawlab.status_context(lawlab.review_context(changed)))
                canceled = dict(run, id=33, run_number=6, status="completed", conclusion="cancelled")
                history = {"total_count": 2, "workflow_runs": [canceled, run]}
                with patch.object(lawlab, "github", side_effect=[self.pr, run, history]) as api:
                    with self.assertRaisesRegex(SystemExit, "newer owner dispatch"):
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
                                with self.assertRaisesRegex(SystemExit, "trusted review schema"):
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

        unrelated = dict(run, id=33, run_number=6, display_title="LawLab integration checkpoint for PR 223")
        listing = {"total_count": 2, "workflow_runs": [unrelated, run]}
        admission = self.admission
        with patch.object(lawlab, "github", side_effect=[run, self.pr, listing, [admission], self.pr]) as api:
            with patch.object(lawlab.subprocess, "run", side_effect=download):
                self.assertEqual(lawlab.verify_run("32", self.current), 0)
            self.assertIn("/actions/workflows/lawlab-checkpoint.yml/runs?", api.call_args_list[-3].args[0])
        edited = lawlab.review_context(dict(self.pr, body="Description edited for the later review"))
        self.assertNotEqual(lawlab.status_context(edited), lawlab.status_context(self.current))
        deleted = dict(admission, context=lawlab.admission_context(edited["pr"]),
                       description="Authorized LawLab dispatch 7", target_url=lawlab.run_url(34))
        with patch.object(lawlab, "github", side_effect=[run, self.pr, listing, [admission, deleted]]):
            with patch.object(lawlab.subprocess, "run", side_effect=download):
                with self.assertRaisesRegex(SystemExit, "newer recorded LawLab admission"):
                    lawlab.verify_run("32", self.current)
        changed = dict(self.pr, body="Updated during verification")
        with patch.object(lawlab, "github", side_effect=[run, self.pr, listing, [admission], changed]):
            with patch.object(lawlab.subprocess, "run", side_effect=download):
                with self.assertRaisesRegex(SystemExit, "changed while verifying"):
                    lawlab.verify_run("32", self.current)
        for conclusion in ("failure", "timed_out", "cancelled", None):
            with self.subTest(conclusion=conclusion):
                later = dict(run, id=34, run_number=7, conclusion=conclusion)
                listing = {"total_count": 2, "workflow_runs": [later, run]}
                with patch.object(lawlab, "github", side_effect=[run, self.pr, listing]):
                    with patch.object(lawlab.subprocess, "run", side_effect=download):
                        with self.assertRaisesRegex(SystemExit, "newer owner dispatch"):
                            lawlab.verify_run("32", self.current)
        for change in (dict(run_attempt=2), dict(triggering_actor={"login": "collaborator"}),
                       dict(path=".github/workflows/other.yml")):
            with patch.object(lawlab, "github", return_value=dict(run, **change)):
                with patch.object(lawlab.subprocess, "run") as process:
                    with self.assertRaisesRegex(SystemExit, "fresh owner dispatch"):
                        lawlab.verify_run("32", self.current)
                    process.assert_not_called()

    def test_admission_records_snapshot_before_runner_assignment(self):
        with tempfile.TemporaryDirectory() as temp:
            output = Path(temp) / "outputs"
            env = {"PR_NUMBER": "222", "LAWLAB_REQUEST": "104", "GITHUB_RUN_ID": "32", "GITHUB_RUN_NUMBER": "5",
                   "GITHUB_OUTPUT": str(output), "RUNNER_TEMP": temp}
            with patch.dict(os.environ, env), patch.object(sys, "argv", ["lawlab", "admit"]):
                with patch.object(lawlab, "github", side_effect=[self.pr, {}, {}]) as api:
                    lawlab.main()
                _, admission, pending = api.call_args_list
                endpoint, record = admission.args
                self.assertEqual(endpoint, "/statuses/" + lawlab.ADMISSION_ANCHOR)
                self.assertEqual(record["state"], "pending")
                self.assertEqual(record["description"], "Authorized LawLab dispatch 5")
                self.assertEqual(record["context"], lawlab.admission_context(222))
                # Even if the review never reaches publication, the head's latest
                # status is already pending for this same snapshot.
                endpoint, record = pending.args
                self.assertEqual(endpoint, "/statuses/" + self.current["head"])
                self.assertEqual(record["context"], lawlab.status_context(self.current))
                self.assertEqual(record["state"], "pending")
                self.assertEqual(output.read_text().strip(), "snapshot=" + lawlab.status_context(self.current))
                self.assertEqual((Path(temp) / "lawlab-admission.json").read_bytes(),
                                 lawlab.admission_statement(222, 32, 5))
            env["LAWLAB_SNAPSHOT"] = lawlab.status_context(self.current)
            updated = dict(self.pr, title="Edited after admission")
            with patch.dict(os.environ, env), patch.object(sys, "argv", ["lawlab", "prepare"]):
                with patch.object(lawlab, "github", return_value=updated):
                    with self.assertRaisesRegex(SystemExit, "changed after LawLab admission"):
                        lawlab.main()

    def test_admission_failure_keeps_journal_record_without_releasing_a_statement(self):
        with tempfile.TemporaryDirectory() as temp:
            output = Path(temp) / "outputs"
            env = {"PR_NUMBER": "222", "LAWLAB_REQUEST": "104", "GITHUB_RUN_ID": "33", "GITHUB_RUN_NUMBER": "6",
                   "GITHUB_OUTPUT": str(output), "RUNNER_TEMP": temp}
            failure = RuntimeError("Could not publish pending head status")
            with patch.dict(os.environ, env), patch.object(sys, "argv", ["lawlab", "admit"]):
                with patch.object(lawlab, "github", side_effect=[self.pr, {}, failure]) as api:
                    with self.assertRaisesRegex(RuntimeError, "pending head status"):
                        lawlab.main()
            endpoint, record = api.call_args_list[1].args
            self.assertEqual(endpoint, f"/statuses/{lawlab.ADMISSION_ANCHOR}")
            self.assertEqual(record["description"], "Authorized LawLab dispatch 6")
            self.assertFalse((Path(temp) / "lawlab-admission.json").exists())
            self.assertFalse(output.exists())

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

    def test_fresh_dispatch_can_clear_predating_unsigned_status(self):
        unrelated = dict(self.admission, description="Authorized LawLab dispatch 999",
                         target_url=lawlab.run_url(99), created_at="2026-12-13T21:13:59Z")
        with patch.object(lawlab, "github", return_value=[unrelated, self.admission]):
            lawlab.require_latest_admission(self.run_record, self.current)
        self.verify_attestation.assert_called_once_with(222, 32, 5)

    def test_deleted_newer_run_with_missing_attestation_blocks_an_older_pass(self):
        newer = dict(self.admission, description="Authorized LawLab dispatch 6",
                     target_url=lawlab.run_url(33), created_at="2026-12-13T21:15:00Z")
        history = {"total_count": 1, "workflow_runs": [self.run_record]}
        with patch.object(lawlab, "github", return_value=history):
            lawlab.require_latest_dispatch(self.run_record, 222, "104")
        self.verify_attestation.return_value = False
        with patch.object(lawlab, "github", return_value=[newer, self.admission]):
            with self.assertRaisesRegex(SystemExit, "no verifiable proof"):
                lawlab.require_latest_admission(self.run_record, self.current)
        self.verify_attestation.assert_called_once_with(222, 33, 6)

    def test_owner_request_survives_dispatch_failure_and_missing_workflow_run(self):
        records = []

        def cli(*args, **kwargs):
            command = args[0]
            if "user" in command:
                return lawlab.OWNER + "\n"
            self.assertEqual(command[-3:], [f"repos/{lawlab.REPO}/statuses/{lawlab.ADMISSION_ANCHOR}",
                                           "--input", "-"])
            pending = json.loads(kwargs["input"])
            records.append(dict(pending, id=105, creator={"login": lawlab.OWNER}))
            return json.dumps(records[-1])

        def fail_dispatch(command, **kwargs):
            self.assertEqual(command[-2:], ["-f", "request=105"])
            self.assertEqual(len(records), 1)
            raise subprocess.CalledProcessError(1, command)

        with patch.object(lawlab.subprocess, "check_output", side_effect=cli):
            with patch.object(lawlab.subprocess, "run", side_effect=fail_dispatch):
                with self.assertRaises(subprocess.CalledProcessError):
                    lawlab.dispatch(self.current)
        with patch.object(lawlab, "latest_request", READ_LATEST_REQUEST):
            with patch.object(lawlab, "github", side_effect=[records, self.run_record]):
                with patch.object(lawlab.subprocess, "run") as artifact:
                    with self.assertRaisesRegex(SystemExit, "fresh owner dispatch"):
                        lawlab.verify_run("32", self.current)
                    artifact.assert_not_called()

    def test_newer_admission_verification_error_does_not_fall_back_to_older_pass(self):
        newer = dict(self.admission, description="Authorized LawLab dispatch 6",
                     target_url=lawlab.run_url(33))
        self.verify_attestation.side_effect = SystemExit("Could not verify a recorded LawLab admission attestation")
        with patch.object(lawlab, "github", return_value=[newer, self.admission]):
            with self.assertRaisesRegex(SystemExit, "Could not verify"):
                lawlab.require_latest_admission(self.run_record, self.current)
        self.verify_attestation.assert_called_once_with(222, 33, 6)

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
        self.assertIn("needs: admit", integration)
        self.assertIn("group: togavsu-lawlab-review", integration)
        self.assertLess(integration.index("lawlab-checkpoint.py admit"), integration.index("uses: actions/attest@"))


class LawLabAttestationTests(unittest.TestCase):
    def test_attestation_is_bound_to_statement_and_hosted_main_workflow(self):
        statement = lawlab.admission_statement(222, 32, 5)

        def verify(command, **kwargs):
            self.assertEqual(command[:3], ["gh", "attestation", "verify"])
            self.assertEqual(Path(command[3]).read_bytes(), statement)
            self.assertIn(f"https://github.com/{lawlab.REPO}/{lawlab.WORKFLOW_PATH}@refs/heads/main", command)
            self.assertIn("--deny-self-hosted-runners", command)
            return subprocess.CompletedProcess(command, 0)

        with patch.object(lawlab, "github", return_value={"attestations": [{"bundle": {}}]}) as api:
            with patch.object(lawlab.subprocess, "run", side_effect=verify):
                self.assertTrue(lawlab.has_admission_attestation(222, 32, 5))
            api.assert_called_once_with(f"/attestations/sha256:{lawlab.hashlib.sha256(statement).hexdigest()}",
                                        missing_ok=True)
            with patch.object(lawlab.subprocess, "run", return_value=subprocess.CompletedProcess([], 1)):
                with self.assertRaisesRegex(SystemExit, "Could not verify"):
                    lawlab.has_admission_attestation(222, 32, 5)


if __name__ == "__main__":
    unittest.main()
