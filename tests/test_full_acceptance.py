"""scripts/ci/full-acceptance.sh and its subset mode (TOGAVSU_ACCEPTANCE_IDS).

Each test copies the real script and runner into a throwaway git repository with synthetic
criteria and checks, so it proves which checks ran and what the exit code was without
Docker, Postgres or the product suites.
"""

import hashlib
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
import zipfile
from unittest.mock import patch

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
GIT = ["git", "-c", "user.name=test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false"]


def _check(name, code=0, extra=""):
    # Every check leaves a marker so a test can see exactly which checks ran.
    return {"command": "touch ran-%s; %s exit %d" % (name, extra, code)}


EVIDENCE = {
    "about": "synthetic",
    "checks": {
        "ok-a": _check("ok-a"),
        "ok-b": _check("ok-b"),
        "bad": _check("bad", 1),
        "says-pending": _check("says-pending", 0, "echo PENDING;"),
        "gate-check": _check("gate-check", 1),
    },
    "criteria": {
        "AC-001": {"checks": ["ok-a"], "gaps": []},
        "AC-002": {"checks": ["ok-b"], "gaps": []},
        "AC-003": {"checks": ["bad"], "gaps": []},
        "AC-004": {"checks": ["says-pending"], "gaps": []},
        "AC-005": {"checks": ["ok-a"], "gaps": ["external: needs something this runner lacks"]},
    },
    "release_gates": {"signed-release": {"checks": ["gate-check"]}},
}


class SyntheticRepo(unittest.TestCase):
    """A throwaway git repository holding the real script and runner and synthetic evidence."""

    def setUp(self):
        self.repo = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.repo)
        for rel in ("scripts/ci/full-acceptance.sh", "scripts/release/full_acceptance.py",
                    "scripts/release/record_desktop_install.py", "scripts/release/word_review_evidence.py",
                    "scripts/release/verify_install_package.py", "scripts/release/acceptance_requirements.py",
                    "scripts/release/integrated_release.py", "scripts/release/pinned_cosign.py",
                    "scripts/release/product_ci_evidence.py"):
            os.makedirs(os.path.join(self.repo, os.path.dirname(rel)), exist_ok=True)
            shutil.copy(os.path.join(ROOT, rel), os.path.join(self.repo, rel))
        for rel, data in (("docs/release/acceptance-evidence.json", EVIDENCE),
                          ("docs/build/acceptance.json", [{"id": i} for i in EVIDENCE["criteria"]])):
            os.makedirs(os.path.join(self.repo, os.path.dirname(rel)), exist_ok=True)
            with open(os.path.join(self.repo, rel), "w") as f:
                json.dump(data, f)
        with open(os.path.join(self.repo, ".gitignore"), "w") as f:
            f.write("ran-*\nout/\n")
        subprocess.run(GIT + ["init", "-q"], cwd=self.repo, check=True)
        subprocess.run(GIT + ["add", "-A"], cwd=self.repo, check=True)
        subprocess.run(GIT + ["commit", "-qm", "synthetic"], cwd=self.repo, check=True)

    def run_script(self, ids=None, *args, release_tag=None):
        env = dict(os.environ)
        env.pop("TOGAVSU_ACCEPTANCE_IDS", None)
        env.pop("TOGAVSU_RELEASE_TAG", None)
        if release_tag is not None:
            env["TOGAVSU_RELEASE_TAG"] = release_tag
        if ids is not None:
            env["TOGAVSU_ACCEPTANCE_IDS"] = ids
        # A set wordcraft path keeps the script from building the core image.
        env["TOGAVSU_WORDCRAFT_CLI"] = "/nonexistent/wordcraft-cli"
        env["TOGAVSU_ACCEPTANCE_OUT"] = os.path.join(self.repo, "out")
        proc = subprocess.run(["sh", "scripts/ci/full-acceptance.sh", *args], cwd=self.repo, env=env,
                              capture_output=True, text=True)
        results = None
        path = os.path.join(self.repo, "out", "results.json")
        if os.path.exists(path):
            with open(path) as f:
                results = json.load(f)
        ran = sorted(n[len("ran-"):] for n in os.listdir(self.repo) if n.startswith("ran-"))
        return proc, results, ran


class FullAcceptanceSubset(SyntheticRepo):
    def test_perf_check_uses_and_records_the_release_workload(self):
        path = Path(self.repo, "docs/release/acceptance-evidence.json")
        criteria_path = Path(self.repo, "docs/build/acceptance.json")
        criteria = json.loads(criteria_path.read_text()) + [{"id": "AC-017"}]
        criteria_path.write_text(json.dumps(criteria))
        evidence = json.loads(path.read_text())
        evidence["criteria"]["AC-017"] = {"checks": ["perf-p95"], "gaps": []}
        for samples in (200, 8):
            with self.subTest(samples=samples):
                command = ('test -z "${TOGAVSU_PERF_ONLY+x}" && test -z "${TOGAVSU_PERF_WARMUP+x}" && '
                           'printf "AC-017 n=%s concurrency=%s\\n" "$TOGAVSU_PERF_N" "$TOGAVSU_PERF_CONCURRENCY" && '
                           f'echo "AC-017 measured min_samples={samples}"')
                evidence["checks"]["perf-p95"] = {"command": command}
                path.write_text(json.dumps(evidence))
                subprocess.run(GIT + ["commit", "-qam", "configure synthetic performance check"],
                               cwd=self.repo, check=True)
                with patch.dict(os.environ, {"TOGAVSU_PERF_N": "1", "TOGAVSU_PERF_CONCURRENCY": "1",
                                             "TOGAVSU_PERF_WARMUP": "1", "TOGAVSU_PERF_ONLY": "one page"}):
                    proc, result, _ = self.run_script("AC-017")
                self.assertEqual(proc.returncode, 0 if samples == 200 else 1, proc.stdout + proc.stderr)
                check = result["checks"]["perf-p95"]
                self.assertEqual(check.get("perf_workload"), {"samples_per_endpoint": 200, "concurrency": 4}
                                 if samples == 200 else None)

    def test_updater_phase_needs_all_rollback_cases_even_without_recorded_gaps(self):
        path = Path(self.repo, "docs/release/acceptance-evidence.json")
        criteria_path = Path(self.repo, "docs/build/acceptance.json")
        evidence = json.loads(path.read_text())
        criteria = json.loads(criteria_path.read_text())
        criteria.append({"id": "AC-016"})
        criteria_path.write_text(json.dumps(criteria))
        for f4 in ([], ["ok-b"], ["ok-a"]):
            with self.subTest(f4=f4):
                evidence["criteria"]["AC-016"] = {
                    "checks": ["ok-a"], "gaps": [],
                    "rollback_checks": {"F2": ["ok-a"], "F3": ["ok-a"], "F4": f4},
                }
                path.write_text(json.dumps(evidence))
                subprocess.run(GIT + ["commit", "-qam", "configure synthetic updater evidence"],
                               cwd=self.repo, check=True)
                proc, result, _ = self.run_script("AC-016")
                self.assertEqual(result["checks"]["ok-a"]["status"], "pass")
                self.assertEqual(proc.returncode, 0 if f4 == ["ok-a"] else 1, proc.stdout + proc.stderr)
                if proc.returncode:
                    self.assertIn("F2, F3 and F4", result["criteria"]["AC-016"]["reasons"][0])

    def test_subset_runs_exactly_the_listed_criteria_and_passes(self):
        proc, res, ran = self.run_script(" AC-002,AC-001,AC-002 ")
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(ran, ["ok-a", "ok-b"])
        self.assertEqual(res["mode"], "subset")
        self.assertEqual(res["acceptance_ids"], ["AC-002", "AC-001"])
        self.assertEqual(res["status"], "pass")
        self.assertEqual(sorted(res["passed_acceptance_ids"]), ["AC-001", "AC-002"])
        self.assertEqual(res["pending_acceptance_ids"], [])
        self.assertEqual(sorted(res["criteria"]), ["AC-001", "AC-002"])
        # The failing release gate belongs to the full run; the subset neither runs nor decides it.
        self.assertEqual(res["release_gates"], {})
        self.assertEqual(len(res["tested_revision"]), 40)

    def test_subset_fails_when_any_listed_criterion_fails(self):
        proc, res, ran = self.run_script("AC-001,AC-003")
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(ran, ["bad", "ok-a"])
        self.assertEqual(res["status"], "pending")
        self.assertEqual(res["passed_acceptance_ids"], ["AC-001"])
        self.assertEqual(res["pending_acceptance_ids"], ["AC-003"])

    def test_subset_treats_reported_pending_and_gaps_as_not_passing(self):
        for ids, pending in (("AC-004", ["AC-004"]), ("AC-005", ["AC-005"])):
            proc, res, _ = self.run_script(ids)
            self.assertEqual(proc.returncode, 1, ids)
            self.assertEqual(res["pending_acceptance_ids"], pending)
            self.assertEqual(res["passed_acceptance_ids"], [])

    def test_subset_rejects_empty_and_unknown_ids_without_running_anything(self):
        for ids in ("", " , ", "AC-001,AC-099", "ac-001"):
            proc, res, ran = self.run_script(ids)
            self.assertEqual(proc.returncode, 2, repr(ids))
            self.assertIsNone(res, repr(ids))
            self.assertEqual(ran, [], repr(ids))

    def test_unset_runs_every_criterion_and_every_gate(self):
        proc, res, ran = self.run_script(None)
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(ran, ["bad", "gate-check", "ok-a", "ok-b", "says-pending"])
        self.assertEqual(res["mode"], "full")
        self.assertEqual(sorted(res["criteria"]), sorted(EVIDENCE["criteria"]))
        self.assertEqual(res["release_gates"], {"signed-release": "pending"})

    def test_release_signatures_are_rechecked_when_reusing_same_revision_results(self):
        _, prior, _ = self.run_script(release_tag="v1.0.0-rc.1")
        prior["checks"]["gate-check"]["status"] = "pass"
        prior_file = os.path.join(self.repo, "out", "prior.json")
        with open(prior_file, "w") as f:
            json.dump(prior, f)
        os.remove(os.path.join(self.repo, "ran-gate-check"))
        proc, res, ran = self.run_script(None, "--reuse", prior_file, release_tag="v1.0.0")
        self.assertEqual(proc.returncode, 1)
        self.assertIn("gate-check", ran)
        self.assertEqual(res["release_tag"], "v1.0.0")
        self.assertEqual(res["release_gates"], {"signed-release": "pending"})

    def test_reuse_reruns_docker_desktop_and_records_which_checks_were_reused(self):
        manifest = Path(self.repo, "docs/release/acceptance-evidence.json")
        evidence = json.loads(manifest.read_text())
        evidence["checks"]["desktop-check"] = _check("desktop-check", 3, "echo PENDING;")
        evidence["release_gates"]["docker-desktop"] = {"checks": ["desktop-check"]}
        manifest.write_text(json.dumps(evidence))
        subprocess.run(GIT + ["commit", "-qam", "add desktop gate"], cwd=self.repo, check=True)
        _, prior, _ = self.run_script(release_tag="v1.0.0")
        prior["checks"]["desktop-check"].update(status="pass", exit_code=0)
        prior_file = Path(self.repo, "out/prior.json")
        prior_file.write_text(json.dumps(prior))
        Path(self.repo, "ran-desktop-check").unlink()
        proc, res, ran = self.run_script(None, "--reuse", str(prior_file), release_tag="v1.0.0")
        self.assertEqual(proc.returncode, 1)
        self.assertIn("desktop-check", ran)
        self.assertEqual(res["release_gates"]["docker-desktop"], "pending")
        self.assertIn("ok-a", res["reused_checks"])
        self.assertNotIn("desktop-check", res["reused_checks"])
        self.assertIn("system", res["full_run_host"])

    def test_reuse_rejects_missing_clean_status_and_reruns_invalid_passes(self):
        _, original, _ = self.run_script("AC-001")
        path = Path(self.repo, "out", "prior.json")
        for change in ({"exit_code": 1}, {"problems": ["a test was skipped"]}, {"command": "true"}):
            with self.subTest(change=change):
                prior = dict(original, checks={"ok-a": dict(original["checks"]["ok-a"], **change)})
                path.write_text(json.dumps(prior))
                Path(self.repo, "ran-ok-a").unlink()
                proc, res, ran = self.run_script("AC-001", "--reuse", str(path))
                self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
                self.assertEqual(ran, ["ok-a"])
                self.assertEqual(res["reused_checks"], [])
        no_clean_status = {key: value for key, value in original.items() if key != "working_tree_dirty"}
        path.write_text(json.dumps(no_clean_status))
        proc, _, _ = self.run_script("AC-001", "--reuse", str(path))
        self.assertEqual(proc.returncode, 2)
        self.assertIn("were not recorded at this clean revision", proc.stderr)

    def test_tagged_checks_ignore_inherited_go_configuration(self):
        manifest = Path(self.repo, "docs/release/acceptance-evidence.json")
        evidence = json.loads(manifest.read_text())
        evidence["checks"]["ok-a"]["command"] = (
            'test -z "$GOFLAGS" && test "$GOWORK" = off && test "$GOENV" = off && test "$GOTOOLCHAIN" = local'
        )
        manifest.write_text(json.dumps(evidence))
        subprocess.run(GIT + ["commit", "-qam", "check sanitized Go environment"], cwd=self.repo, check=True)
        with patch.dict(os.environ, {"GOFLAGS": "-overlay=local.json", "GOWORK": "/tmp/elsewhere/go.work",
                                     "GOENV": "/tmp/elsewhere/goenv", "GOTOOLCHAIN": "auto"}):
            proc, res, _ = self.run_script("AC-001")
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(res["checks"]["ok-a"]["status"], "pass")

    def test_acceptance_checks_use_fresh_compose_project_names(self):
        manifest = Path(self.repo, "docs/release/acceptance-evidence.json")
        evidence = json.loads(manifest.read_text())
        command = ('test -z "${TOGAVSU_CI_BASE+x}" && printf "%s\\n" '
                   '"$TOGAVSU_CI_PROJECT" "$TOGAVSU_UPD_PROJECT" "$TOGAVSU_MODSTACK_PROJECT"')
        evidence["checks"]["ok-a"]["command"] = command
        evidence["checks"]["backup-e2e"] = {"command": command}
        evidence["criteria"]["AC-001"]["checks"].append("backup-e2e")
        manifest.write_text(json.dumps(evidence))
        subprocess.run(GIT + ["commit", "-qam", "check disposable projects"], cwd=self.repo, check=True)
        with patch.dict(os.environ, {"TOGAVSU_CI_PROJECT": "existing", "TOGAVSU_UPD_PROJECT": "existing",
                                     "TOGAVSU_MODSTACK_PROJECT": "existing",
                                     "TOGAVSU_CI_BASE": "https://existing.example.test"}):
            proc, result, _ = self.run_script("AC-001")
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            first, updater, module = result["checks"]["ok-a"]["tail"]
            self.assertRegex(first, r"^togavsu-acceptance-[a-f0-9]{32}$")
            self.assertRegex(updater, r"^togavsu-update-[a-f0-9]{32}$")
            self.assertRegex(module, r"^togavsu-module-[a-f0-9]{32}$")
            self.assertRegex(result["checks"]["backup-e2e"]["tail"][0], r"^bk-acceptance-[a-f0-9]{32}$")
            proc, result, _ = self.run_script("AC-001")
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            self.assertNotEqual(first, result["checks"]["ok-a"]["tail"][0])
            self.assertNotEqual(updater, result["checks"]["ok-a"]["tail"][1])
            self.assertNotEqual(module, result["checks"]["ok-a"]["tail"][2])

    def test_git_status_error_cannot_be_reported_as_a_clean_phase(self):
        tools = Path(self.enterContext(tempfile.TemporaryDirectory()))
        git = tools / "git"
        git.write_text('#!/bin/sh\nif [ "$1" = status ]; then exit 128; fi\nexec "$REAL_GIT" "$@"\n')
        git.chmod(0o755)
        with patch.dict(os.environ, {"PATH": f"{tools}:{os.environ['PATH']}", "REAL_GIT": shutil.which("git")}):
            proc, result, ran = self.run_script("AC-001")
        self.assertEqual(proc.returncode, 2)
        self.assertIn("Could not establish the tested revision and working-tree status", proc.stderr)
        self.assertIsNone(result)
        self.assertEqual(ran, [])

    def test_subset_on_a_dirty_tree_does_not_pass(self):
        with open(os.path.join(self.repo, "docs", "build", "acceptance.json"), "a") as f:
            f.write("\n")
        proc, res, _ = self.run_script("AC-001")
        self.assertEqual(proc.returncode, 1)
        self.assertTrue(res["working_tree_dirty"])
        self.assertEqual(res["status"], "pending")


class OperatorEvidence(SyntheticRepo):
    """A criterion closed by a recorded manual check passes only while the record still holds."""

    def setUp(self):
        super().setUp()
        self.write("docs/release/evidence/check.md", "manual check record\n")
        self.write("docs/release/evidence/artifact.bin", "artifact bytes\n")
        self.write("watched/code.txt", "v1\n")
        self.write("other/notes.txt", "v1\n")
        self.commit("evidence")
        self.rev = self.git("rev-parse", "HEAD")
        self.oe = {"record": "docs/release/evidence/check.md", "artifact": "docs/release/evidence/artifact.bin",
                   "sha256": hashlib.sha256(b"artifact bytes\n").hexdigest(),
                   "tested_revision": self.rev, "watch": ["watched/"]}
        self.set_evidence(self.oe)

    def write(self, rel, text):
        path = os.path.join(self.repo, rel)
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "w") as f:
            f.write(text)

    def git(self, *args):
        return subprocess.run(GIT + list(args), cwd=self.repo, check=True, capture_output=True, text=True).stdout.strip()

    def commit(self, msg):
        self.git("add", "-A")
        self.git("commit", "-qm", msg)

    def set_evidence(self, oe, checks=("ok-a",)):
        ev = json.loads(json.dumps(EVIDENCE))
        ev["criteria"]["AC-006"] = {"checks": list(checks), "gaps": [], "operator_evidence": oe}
        self.write("docs/release/acceptance-evidence.json", json.dumps(ev))
        self.write("docs/build/acceptance.json", json.dumps([{"id": i} for i in ev["criteria"]]))
        self.commit("operator evidence")

    def decide(self):
        proc, res, _ = self.run_script("AC-006")
        return proc, res, (res or {}).get("criteria", {}).get("AC-006", {}).get("reasons")

    def test_evidence_that_still_holds_passes(self):
        proc, res, why = self.decide()
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(res["passed_acceptance_ids"], ["AC-006"])
        self.assertEqual(why, [])

    def test_a_change_outside_the_watched_paths_keeps_it_passing(self):
        self.write("other/notes.txt", "v2\n")
        self.commit("unrelated")
        proc, _, why = self.decide()
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(why, [])

    def test_a_change_under_a_watched_path_makes_it_stale(self):
        self.write("watched/code.txt", "v2\n")
        self.commit("change the code the manual check covered")
        proc, res, why = self.decide()
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(res["pending_acceptance_ids"], ["AC-006"])
        self.assertEqual(len(why), 1)
        self.assertIn("stale: watched/code.txt changed since", why[0])

    def test_a_passing_reproduction_check_keeps_watched_changes_from_making_it_stale(self):
        self.set_evidence(dict(self.oe, reproduced_by="ok-b"), checks=("ok-a", "ok-b"))
        self.write("watched/code.txt", "v2\n")
        self.commit("change the code the manual check covered")
        proc, res, why = self.decide()
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(why, [])
        notes = res["criteria"]["AC-006"]["notes"]
        self.assertEqual(len(notes), 1)
        self.assertIn("watched/code.txt changed since", notes[0])
        self.assertIn("ok-b reproduced the artifact", notes[0])

    def test_a_failing_reproduction_check_leaves_it_stale(self):
        self.set_evidence(dict(self.oe, reproduced_by="bad"), checks=("ok-a", "bad"))
        self.write("watched/code.txt", "v2\n")
        self.commit("change the code the manual check covered")
        proc, res, why = self.decide()
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(res["pending_acceptance_ids"], ["AC-006"])
        self.assertIn("reproduction check bad did not pass (fail)", why)
        self.assertTrue(any("stale: watched/code.txt changed since" in w for w in why), why)

    def test_a_reproduction_check_does_not_excuse_a_changed_artifact_or_revision(self):
        self.set_evidence(dict(self.oe, reproduced_by="ok-b", sha256="0" * 64), checks=("ok-a", "ok-b"))
        proc, _, why = self.decide()
        self.assertEqual(proc.returncode, 1)
        self.assertTrue(any("not the recorded one" in w for w in why), why)
        self.set_evidence(dict(self.oe, reproduced_by="ok-b", tested_revision="0" * 40), checks=("ok-a", "ok-b"))
        proc, _, why = self.decide()
        self.assertEqual(proc.returncode, 1)
        self.assertTrue(any("not an ancestor of HEAD" in w for w in why), why)

    def test_a_changed_or_missing_artifact_does_not_pass(self):
        self.write("docs/release/evidence/artifact.bin", "other bytes\n")
        self.commit("swap the artifact")
        proc, _, why = self.decide()
        self.assertEqual(proc.returncode, 1)
        self.assertTrue(any("not the recorded one" in w for w in why), why)
        os.remove(os.path.join(self.repo, "docs/release/evidence/check.md"))
        self.commit("drop the record")
        proc, _, why = self.decide()
        self.assertEqual(proc.returncode, 1)
        self.assertTrue(any("record docs/release/evidence/check.md is not tracked at HEAD" in w for w in why), why)

    def test_an_untracked_record_does_not_count(self):
        self.git("rm", "-q", "--cached", "docs/release/evidence/check.md")
        self.write(".gitignore", "ran-*\nout/\ndocs/release/evidence/check.md\n")
        self.commit("stop tracking the record but keep the local file")
        self.assertTrue(os.path.isfile(os.path.join(self.repo, "docs/release/evidence/check.md")))
        proc, _, why = self.decide()
        self.assertEqual(proc.returncode, 1)
        self.assertTrue(any("not tracked at HEAD" in w for w in why), why)

    def test_a_revision_that_is_not_an_ancestor_does_not_pass(self):
        self.set_evidence(dict(self.oe, tested_revision="0" * 40))
        proc, _, why = self.decide()
        self.assertEqual(proc.returncode, 1)
        self.assertTrue(any("not an ancestor of HEAD" in w for w in why), why)

    def test_malformed_evidence_is_refused_before_anything_runs(self):
        for bad in ({k: v for k, v in self.oe.items() if k != "watch"}, dict(self.oe, sha256="abc"),
                    dict(self.oe, watch=[]), dict(self.oe, extra=1), "docs/x.md",
                    dict(self.oe, record="notes/check.md"), dict(self.oe, artifact="docs/release/evidence/../x.bin"),
                    dict(self.oe, reproduced_by=""), dict(self.oe, reproduced_by="ok-b"),
                    dict(self.oe, reproduced_by="missing-check")):
            self.set_evidence(bad)
            proc, res, ran = self.run_script("AC-006")
            self.assertEqual(proc.returncode, 2, repr(bad))
            self.assertIsNone(res, repr(bad))
            self.assertEqual(ran, [], repr(bad))


def _load_release_script(name):
    spec = importlib.util.spec_from_file_location(name, os.path.join(ROOT, "scripts", "release", name + ".py"))
    mod = importlib.util.module_from_spec(spec)
    with patch.object(sys, "path", [os.path.join(ROOT, "scripts", "release"), *sys.path]):
        spec.loader.exec_module(mod)
    return mod


class DesktopEvidenceRecorder(SyntheticRepo):
    def test_records_verified_published_zip_without_building_on_the_tagged_host(self):
        recorder = _load_release_script("record_desktop_install")
        checkout = Path(self.repo)
        compose_content = "synthetic compose with ${INSTALL_OVERRIDE:-default}"
        (checkout / "compose.yaml").write_text(compose_content)
        public_key = checkout / "deploy/release/cosign.pub"
        public_key.parent.mkdir(parents=True)
        public_key.write_text("synthetic public key")
        subprocess.run(GIT + ["add", "."], cwd=checkout, check=True)
        subprocess.run(GIT + ["commit", "-qm", "public key"], cwd=checkout, check=True)
        subprocess.run(GIT + ["-c", "tag.gpgsign=false", "tag", "-a", "v1.0.0", "-m", "test"], cwd=checkout, check=True)
        revision = subprocess.check_output(GIT + ["rev-parse", "HEAD"], cwd=checkout, text=True).strip()
        published_revision = revision
        public_tag_revision = revision
        publication = {"tagName": "v1.0.0", "isDraft": False, "publishedAt": "2026-12-01T00:00:00Z"}
        destination = Path(self.enterContext(tempfile.TemporaryDirectory()))
        images = sorted(set(recorder.SERVICES.values()))
        image_revisions = dict.fromkeys(images, revision)
        digests = {name: "sha256:" + str(index) * 64 for index, name in enumerate(images)}
        config = {"services": {service: {"image": f"{recorder.REGISTRY}/{name}:v1.0.0@{digests[name]}"}
                               for service, name in recorder.SERVICES.items()}}
        commands = []
        real_run = subprocess.run
        installer_modified = False
        core_demo_label = "false"
        core_image_id = "sha256:published-core"
        running_core_id = core_image_id

        def write_installer(path, modified=False):
            with zipfile.ZipFile(path, "w") as zipped:
                zipped.writestr("togavsu/compose.yaml", "untrusted extra service" if modified else compose_content)
                zipped.writestr("togavsu/deploy/release/cosign.pub", "synthetic public key")

        def run(command, **kwargs):
            if command[0] == "git":
                return real_run(command, **kwargs)
            commands.append(command)
            if command[:2] == ["docker", "compose"]:
                for override in ("COMPOSE_ENV_FILES", "COMPOSE_PROFILES", "TOGAVSU_TLS", "INSTALL_OVERRIDE"):
                    self.assertNotIn(override, kwargs["env"])
                self.assertEqual(Path(command[command.index("--env-file") + 1]).read_bytes(), b"")
            output = ""
            if command[0] == "cosign":
                self.assertNotIn("COSIGN_REPOSITORY", kwargs["env"])
            if command[0] == "gh":
                self.assertEqual(kwargs["env"]["GH_HOST"], "github.com")
                self.assertEqual(command[command.index("--repo") + 1], "github.com/CharitonMedia/togavsu")
            if command[:3] == ["gh", "release", "view"]:
                output = json.dumps(publication)
            elif command[0] == "gh":
                assets = Path(command[-1])
                write_installer(assets / "togavsu-install-v1.0.0.zip", installer_modified)
                (assets / "digests.json").write_text(json.dumps({"tag": "v1.0.0", "revision": published_revision, "images": [
                    {"name": name, "digest": digest, "ref": f"{recorder.REGISTRY}/{name}@{digest}"}
                    for name, digest in digests.items()
                ]}))
            elif command[0] == "bash" and command[1].endswith("published-tag-revision.sh"):
                output = public_tag_revision
            elif command[0] == "bash" and command[1].endswith("render-compose.sh"):
                output = compose_content.encode()
            elif command[0] == "bash" and command[1].endswith("package-install.sh"):
                write_installer(command[-1])
            elif command[1] == "info":
                output = "Docker Desktop"
            elif command[0] == "bash" and command[1].endswith("check-non-demo.sh"):
                self.assertEqual(command[-2:], ["https://localhost", core_image_id])
            elif command[1:3] == ["image", "inspect"]:
                if "togavsu.demo" in command[-2]:
                    output = core_demo_label
                elif command[-2] == "{{.Id}}":
                    output = core_image_id
                else:
                    self.assertIn("org.opencontainers.image.revision", command[-2])
                    output = image_revisions[command[-1].rsplit("/", 1)[-1].split("@", 1)[0]]
            elif command[1] == "inspect":
                self.assertEqual(command[-1], "synthetic-core-container")
                output = running_core_id
            elif "ps" in command:
                output = "synthetic-core-container"
            elif "config" in command:
                output = json.dumps(config)
            elif "setup-link" in command:
                output = "https://localhost/setup?code=synthetic"
            return subprocess.CompletedProcess(command, 0, stdout=output)

        with (
            patch.object(recorder, "host_platform", return_value="windows"),
            patch.object(recorder, "integrated_release", return_value=True),
            patch.object(recorder, "pinned_cosign", return_value="cosign"),
            patch.dict(os.environ, {"DOCKER_CONTEXT": "", "DOCKER_HOST": "npipe:////./pipe/docker_engine",
                                    "DOCKER": "docker", "GH": "gh", "COSIGN_BIN": "cosign",
                                    "COMPOSE_ENV_FILES": "/untrusted.env", "COMPOSE_PROFILES": "extra",
                                    "TOGAVSU_TLS": "off", "INSTALL_OVERRIDE": "changed",
                                    "COSIGN_REPOSITORY": "registry.invalid/signature-test",
                                    "GH_HOST": "github.example.invalid"}),
            patch.object(recorder.subprocess, "run", side_effect=run),
            patch.object(recorder, "check_setup_page") as check_setup_page,
        ):
            self.assertEqual(recorder.record(checkout, "v1.0.0", destination), 0)
            path = destination / "desktop-install-windows.json"
            result = json.loads(path.read_text())
            self.assertEqual(result["status"], "pass")
            self.assertEqual(result["desktop_platform"], "windows")
            self.assertEqual(result["release_tag"], "v1.0.0")
            self.assertEqual(result["verified_image_digests"], digests)
            self.assertEqual(result["published_digest_revision"], revision)
            self.assertEqual(result["published_release"], publication)
            self.assertEqual(result["verified_image_revisions"], image_revisions)
            self.assertIs(result["core_non_demo"], True)
            self.assertNotIn("code=synthetic", path.read_text())
            start = next(i for i, command in enumerate(commands) if "up" in command)
            verified = [command[-1] for command in commands[:start] if command[0] == "cosign"]
            self.assertCountEqual(verified, [f"{recorder.REGISTRY}/{name}@{digest}" for name, digest in digests.items()])
            anonymous = [command[-1] for command in commands[:start]
                         if command[0] == "bash" and command[1].endswith("verify-public-image.sh")]
            self.assertCountEqual(anonymous, verified)
            self.assertIn("--no-build", commands[start])
            check_setup_page.assert_called_once_with("https://localhost/setup?code=synthetic")

            commands.clear()
            public_tag_revision = "f" * 40
            with self.assertRaisesRegex(ValueError, "published GitHub tag does not match"):
                recorder.record(checkout, "v1.0.0", destination)
            self.assertFalse(any(command[0] == "docker" for command in commands))
            self.assertEqual(json.loads(path.read_text())["status"], "pending")
            public_tag_revision = revision

            commands.clear()
            core_demo_label = "true"
            with self.assertRaisesRegex(ValueError, "not labeled as a non-demo release"):
                recorder.record(checkout, "v1.0.0", destination)
            self.assertFalse(any("up" in command for command in commands))
            self.assertEqual(json.loads(path.read_text())["status"], "pending")
            core_demo_label = "false"

            commands.clear()
            running_core_id = "sha256:another-core"
            with self.assertRaisesRegex(ValueError, "not the verified published image"):
                recorder.record(checkout, "v1.0.0", destination)
            self.assertFalse(any("check-non-demo.sh" in part for command in commands for part in command))
            self.assertEqual(json.loads(path.read_text())["status"], "pending")
            running_core_id = core_image_id

            commands.clear()
            installer_modified = True
            with self.assertRaisesRegex(ValueError, "does not match the tagged Compose and deploy files"):
                recorder.record(checkout, "v1.0.0", destination)
            self.assertFalse(any(command[0] in ("docker", "cosign") for command in commands))
            self.assertEqual(json.loads(path.read_text())["status"], "pending")
            installer_modified = False

            commands.clear()
            publication["isDraft"] = True
            with self.assertRaisesRegex(ValueError, "GitHub release must be published"):
                recorder.record(checkout, "v1.0.0", destination)
            self.assertEqual([command[2] for command in commands if command[0] == "gh"], ["view"])
            self.assertEqual(json.loads(path.read_text())["status"], "pending")
            publication["isDraft"] = False

            commands.clear()
            published_revision = "f" * 40
            with self.assertRaisesRegex(ValueError, "different source revision"):
                recorder.record(checkout, "v1.0.0", destination)
            self.assertFalse(any("up" in command for command in commands))
            self.assertEqual(json.loads(path.read_text())["status"], "pending")
            published_revision = revision

            for wrong_label in ("f" * 40, ""):
                with self.subTest(wrong_label=wrong_label):
                    commands.clear()
                    image_revisions["togavsu-laya"] = wrong_label
                    with self.assertRaisesRegex(ValueError, "togavsu-laya does not record the tested revision"):
                        recorder.record(checkout, "v1.0.0", destination)
                    self.assertFalse(any("up" in command for command in commands))
                    self.assertEqual(json.loads(path.read_text())["status"], "pending")
            image_revisions["togavsu-laya"] = revision

            commands.clear()
            config["services"]["core"]["build"] = "."
            with self.assertRaisesRegex(ValueError, "contain no builds"):
                recorder.record(checkout, "v1.0.0", destination)
            self.assertFalse(any("up" in command for command in commands))
            self.assertEqual(json.loads(path.read_text())["status"], "pending")

            path.write_text(json.dumps(result))

            def refuse_remote_docker():
                self.assertEqual(json.loads(path.read_text())["status"], "pending")
                raise SystemExit("remote Docker endpoint")

            with patch.object(recorder, "require_local_docker", side_effect=refuse_remote_docker):
                with self.assertRaisesRegex(SystemExit, "remote Docker endpoint"):
                    recorder.record(checkout, "v1.0.0", destination)
            self.assertEqual(json.loads(path.read_text())["status"], "pending")

            path.write_text(json.dumps(result))
            public_key.write_text("uncommitted key edit")
            with self.assertRaisesRegex(SystemExit, "unedited tagged checkout"):
                recorder.record(checkout, "v1.0.0", destination)
            self.assertTrue(json.loads(path.read_text())["working_tree_dirty"])
            self.assertEqual(json.loads(path.read_text())["status"], "pending")
            subprocess.run(GIT + ["restore", str(public_key.relative_to(checkout))], cwd=checkout, check=True)

            path.write_text(json.dumps(result))
            subprocess.run(GIT + ["commit", "--allow-empty", "-qm", "untagged"], cwd=checkout, check=True)
            with self.assertRaisesRegex(SystemExit, "tag must resolve"):
                recorder.record(checkout, "v1.0.0", destination)
            self.assertEqual(json.loads(path.read_text())["status"], "pending")

    def test_first_run_probe_rejects_failed_http_and_nonlocal_links(self):
        recorder = _load_release_script("record_desktop_install")
        with patch.object(recorder.http.client, "HTTPSConnection") as client:
            with self.assertRaisesRegex(ValueError, "localhost"):
                recorder.check_setup_page("https://example.invalid/setup?code=synthetic")
            client.assert_not_called()
            connection = client.return_value
            connection.getresponse.return_value.status = 503
            with self.assertRaisesRegex(ValueError, "serve the first-run"):
                recorder.check_setup_page("https://localhost/setup?code=synthetic")
            connection.close.assert_called_once()
            connection.getresponse.return_value.status = 200
            connection.getresponse.return_value.read.return_value = b'<input name="firm_name">'
            recorder.check_setup_page("https://localhost/setup?code=synthetic")

    def test_remote_docker_endpoint_does_not_count_as_local_platform_evidence(self):
        recorder = _load_release_script("record_desktop_install")
        with patch.dict(os.environ, {"DOCKER_CONTEXT": "", "DOCKER_HOST": "ssh://example.invalid"}):
            with self.assertRaisesRegex(SystemExit, "local Docker Desktop socket"):
                recorder.require_local_docker()


class ReleaseReport(unittest.TestCase):
    TASK = {"id": "release", "acceptance_ids": ["AC-003", "AC-013", "AC-018"],
            "phase_acceptance": {"candidate-acceptance": ["AC-003", "AC-013", "AC-018"],
                                 "signed-images-updater-load": ["AC-013"], "backup-restore": ["AC-018"]}}
    REV = "a" * 40

    def setUp(self):
        self.dir = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.dir)
        self.writer = _load_release_script("write_report")

    def write_phase(self, phase, ids, failing=(), code=None, rev=None, mode="subset"):
        res = {"mode": mode, "acceptance_ids": ids, "tested_revision": rev or self.REV, "working_tree_dirty": False,
               "status": "pending" if failing else "pass",
               "passed_acceptance_ids": [i for i in ids if i not in failing],
               "pending_acceptance_ids": [i for i in ids if i in failing],
               "criteria": {i: {"reasons": ["chk fail"] if i in failing else []} for i in ids},
               "checks": {"chk": {"command": "true", "exit_code": 0, "status": "pass", "seconds": 1.0}}}
        with open(os.path.join(self.dir, phase + ".json"), "w") as f:
            json.dump(res, f)
        with open(os.path.join(self.dir, phase + ".exit"), "w") as f:
            f.write(str(code if code is not None else (1 if failing else 0)))

    def write_all(self, **over):
        for phase, ids in self.TASK["phase_acceptance"].items():
            self.write_phase(phase, ids, **over.get(phase, {}))

    def test_passing_subset_runs_give_a_passing_report_over_the_assigned_ids(self):
        self.write_all()
        r = self.writer.build(self.TASK, self.dir)
        self.assertEqual(r["status"], "pass")
        self.assertEqual(r["exit_code"], 0)
        self.assertEqual(r["tested_revision"], self.REV)
        self.assertEqual(sorted(r["passed_acceptance_ids"]), self.TASK["acceptance_ids"])
        self.assertEqual(r["pending_acceptance_ids"], [])
        self.assertEqual([c["id"] for c in r["phase_cases"]], list(self.TASK["phase_acceptance"]))
        for c in r["phase_cases"]:
            self.assertEqual((c["status"], c["exit_code"]), ("pass", 0))
            self.assertEqual(c["acceptance_ids"], self.TASK["phase_acceptance"][c["id"]])
            self.assertTrue(c["command"].startswith("TOGAVSU_ACCEPTANCE_IDS=" + ",".join(c["acceptance_ids"]) + " sh "))

    def test_a_failing_phase_keeps_the_report_pending(self):
        self.write_all(**{"backup-restore": {"failing": ["AC-018"]}, "candidate-acceptance": {"failing": ["AC-018"]}})
        r = self.writer.build(self.TASK, self.dir)
        self.assertEqual(r["status"], "pending")
        self.assertEqual(r["exit_code"], 1)
        self.assertEqual(r["pending_acceptance_ids"], ["AC-018"])
        self.assertEqual(r["pending_reasons"], {"AC-018": ["chk fail"]})

    def test_refuses_runs_that_are_not_exact_subsets_or_mix_revisions(self):
        bad = [{"backup-restore": {"mode": "full"}},
               {"signed-images-updater-load": {"rev": "b" * 40}}]
        for over in bad:
            self.write_all(**over)
            with self.assertRaises(SystemExit, msg=repr(over)):
                self.writer.build(self.TASK, self.dir)
        self.write_all()
        self.write_phase("backup-restore", ["AC-018", "AC-040"])
        with self.assertRaises(SystemExit):
            self.writer.build(self.TASK, self.dir)



class PublishedArtifacts(unittest.TestCase):
    def test_unmerged_or_off_main_tags_cannot_enter_certification(self):
        integration = _load_release_script("integrated_release")
        with tempfile.TemporaryDirectory() as checkout:
            def git(*args):
                return subprocess.check_output(GIT + list(args), cwd=checkout, text=True).strip()

            git("init", "-q", "-b", "main")
            git("commit", "--allow-empty", "-qm", "before release-final")
            old = git("rev-parse", "HEAD")
            git("commit", "--allow-empty", "-qm", "merge release-final")
            merged = git("rev-parse", "HEAD")
            git("commit", "--allow-empty", "-qm", "main release")
            release = git("rev-parse", "HEAD")
            git("switch", "-qc", "unmerged")
            git("commit", "--allow-empty", "-qm", "branch release")
            branch = git("rev-parse", "HEAD")
            pr = {"merged": True, "merge_commit_sha": merged,
                  "base": {"ref": "main", "repo": {"full_name": integration.REPO}}}
            for revision, pr_merged, expected in (
                (release, True, True), (old, True, False), (branch, True, False), (release, False, False),
            ):
                with self.subTest(revision=revision, merged=pr_merged), patch.object(
                    integration, "github_api", side_effect=[dict(pr, merged=pr_merged), {"object": {"sha": release}}],
                ):
                    self.assertIs(integration.integrated_release(revision, checkout), expected)
            newer_main = "b" * 40
            for status in ("ahead", "diverged"):
                with self.subTest(status=status), patch.object(integration, "github_api", side_effect=[
                    pr, {"object": {"sha": newer_main}}, {"status": status, "merge_base_commit": {"sha": release}},
                ]):
                    self.assertIs(integration.integrated_release(release, checkout), status == "ahead")

    def test_cosign_pin_rejects_a_successful_test_double(self):
        pin = _load_release_script("pinned_cosign")
        with tempfile.TemporaryDirectory() as directory:
            cosign = Path(directory, "cosign")
            cosign.write_text("#!/bin/sh\nexit 0\n")
            cosign.chmod(0o755)
            with patch.object(pin.platform, "system", return_value="Linux"), patch.object(
                pin.platform, "machine", return_value="x86_64",
            ):
                with self.assertRaisesRegex(ValueError, "SHA-256"):
                    pin.pinned_cosign(str(cosign))
                with patch.dict(pin.CHECKSUMS, {("Linux", "amd64"): hashlib.sha256(cosign.read_bytes()).hexdigest()}):
                    self.assertEqual(pin.pinned_cosign(str(cosign)), str(cosign))

    def test_product_ci_requires_the_latest_exact_tag_run_and_its_required_jobs(self):
        product_ci = _load_release_script("product_ci_evidence")
        revision = "a" * 40
        tag = "v1.0.0"
        run = {"head_sha": revision, "head_branch": tag, "event": "push", "id": 123, "run_attempt": 2,
               "path": ".github/workflows/product-ci.yml", "status": "completed", "conclusion": "success"}
        jobs = [{"id": i, "name": name, "conclusion": "success"}
                for i, name in enumerate(sorted(product_ci.REQUIRED_JOBS), start=2)]
        for defect in (None, "newer failed run", "failed image job", "skipped updater", "missing supervisor gate",
                       "different tag"):
            with self.subTest(defect=defect):
                runs = [run]
                results = [dict(id=1, name="Supervisor image", conclusion="failure"), *jobs]
                if defect == "newer failed run":
                    runs = [dict(run, id=124, conclusion="failure"), run]
                elif defect == "failed image job":
                    results.append({"id": 99, "name": "Supervisor image", "conclusion": "failure"})
                elif defect == "skipped updater":
                    results.append({"id": 99, "name": "Supervisor update under load", "conclusion": "skipped"})
                elif defect == "missing supervisor gate":
                    results = [job for job in results if job["name"] != "Supervisor tests"]
                elif defect == "different tag":
                    runs = [dict(run, head_branch="v2.0.0")]
                with patch.object(product_ci, "github_api", side_effect=[
                    {"workflow_runs": runs}, [{"jobs": results}],
                ]):
                    result = product_ci.verified_product_ci(tag, revision)
                if defect is None:
                    self.assertEqual(result, {"id": 123, "attempt": 2, "release_tag": tag, "tested_revision": revision})
                else:
                    self.assertIsNone(result)

    def test_live_release_reruns_the_tagged_signed_verifier_and_checks_its_artifacts(self):
        writer = _load_release_script("write_report")
        evidence = dict(release_tag="v1.0.0", tested_revision="a" * 40, install_zip_sha256="b" * 64,
                        setup_skill_sha256="c" * 64, module_index_sha256="d" * 64)
        for defect in (None, "unpublished", "missing setup skill", "invalid module signature", "replaced installer", "replaced module index"):
            with self.subTest(defect=defect):
                def run(command, **kwargs):
                    if command[0] != "bash":
                        return subprocess.CompletedProcess(command, 0)
                    checkout = kwargs["cwd"]
                    self.assertEqual(command, ["bash", str(checkout / "scripts/release/verify-release.sh")])
                    env = kwargs["env"]
                    self.assertEqual(env["TOGAVSU_RELEASE_ACCEPTANCE"], "1")
                    self.assertEqual(env["TOGAVSU_RELEASE_TAG"], "v1.0.0")
                    self.assertNotIn("WORKDIR", env)
                    if defect in ("unpublished", "missing setup skill", "invalid module signature"):
                        raise subprocess.CalledProcessError(1, command)
                    artifacts = dict(evidence)
                    if defect == "replaced installer":
                        artifacts["install_zip_sha256"] = "f" * 64
                    if defect == "replaced module index":
                        artifacts["module_index_sha256"] = "f" * 64
                    Path(env["TOGAVSU_RELEASE_VERIFICATION_RESULT"]).write_text(json.dumps(artifacts))
                    return subprocess.CompletedProcess(command, 0)

                with patch.object(writer.subprocess, "run", side_effect=run) as execution:
                    self.assertEqual(writer.live_published_release_matches(evidence), defect is None)
                    self.assertIn("--no-checkout", execution.call_args_list[0].args[0])
                    self.assertEqual(execution.call_args_list[1].args[0][-2:], ["--detach", evidence["tested_revision"]])


class FinalReleaseReport(unittest.TestCase):
    TASK = {"id": "release-certification", "full_acceptance": True,
            "acceptance_ids": ["AC-001", "AC-013", "AC-018", "AC-032", "AC-034", "AC-041"],
            "phase_acceptance": {"full-acceptance": ["AC-001", "AC-013", "AC-018", "AC-032", "AC-034", "AC-041"], "desktop-install": ["AC-001"],
                                 "signed-images-updater-load": ["AC-013"], "backup-restore": ["AC-018"]}}
    def setUp(self):
        self.dir = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.dir)
        self.writer = _load_release_script("write_report")
        self.repo = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.repo)
        self.enterContext(patch.object(self.writer, "ROOT", self.repo))
        self.enterContext(patch.object(self.writer, "integrated_release", return_value=True))
        self.live_release = self.enterContext(
            patch.object(self.writer, "live_published_release_matches", side_effect=lambda artifacts: artifacts is not None)
        )
        self.live_product_ci = self.enterContext(
            patch.object(self.writer, "verified_product_ci", side_effect=lambda tag, revision: {
                "id": 1234, "attempt": 1, "release_tag": tag, "tested_revision": revision,
            })
        )
        tools = Path(self.enterContext(tempfile.TemporaryDirectory()))
        fake_git = tools / "git"
        fake_git.write_text(
            '#!/bin/sh\nif [ "$1" = ls-remote ]; then shift 3; '
            'if [ -n "${TEST_PUBLIC_REVISION:-}" ]; then printf "%s\\t%s\\n" "$TEST_PUBLIC_REVISION" "$1"; exit; fi; '
            'exec "$REAL_GIT" ls-remote --exit-code "$TEST_TAG_REMOTE" "$@"; fi\nexec "$REAL_GIT" "$@"\n'
        )
        fake_git.chmod(0o755)
        self.enterContext(patch.dict(os.environ, {"PATH": f"{tools}:{os.environ['PATH']}",
                                                "REAL_GIT": shutil.which("git"), "TEST_TAG_REMOTE": self.repo}))
        self.git("init", "-q")
        self.git("commit", "--allow-empty", "-qm", "pre-certification source")
        self.git("tag", "v1.0.0-alpha.1")
        for rel in ("docs/build/tasks.json", "docs/release/acceptance-evidence.json", "scripts/ci/run-tagged-acceptance.sh",
                    "docs/release/evidence/AC-041-word.md", "docs/release/evidence/AC-041-word.docx",
                    "scripts/release/published-tag-revision.sh"):
            target = Path(self.repo, rel)
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy(Path(ROOT, rel), target)
        self.git("add", ".")
        self.git("commit", "-qm", "certification tooling")
        self.git("tag", "v1.0.0")
        self.REV = self.git("rev-parse", "HEAD")

    def git(self, *args):
        return subprocess.check_output(GIT + ["-c", "tag.gpgsign=false", *args], cwd=self.repo, text=True).strip()

    def write_phase(self, phase, ids, failing=(), mode=None, gates=None, tag="v1.0.0"):
        whole = phase == "full-acceptance"
        gates = gates if gates is not None else (dict.fromkeys(self.writer.configured_gates(), "pass") if whole else {})
        ok = not failing and all(v == "pass" for v in gates.values())
        res = {"mode": mode or ("full" if whole else "subset"), "acceptance_ids": ids, "tested_revision": self.REV,
               "working_tree_dirty": False, "status": "pass" if ok else "pending",
               "passed_acceptance_ids": [i for i in ids if i not in failing],
               "pending_acceptance_ids": [i for i in ids if i in failing],
               "release_gates": gates,
               "release_tag": tag if whole else None,
               "criteria": {i: {"reasons": ["chk fail"] if i in failing else []} for i in ids},
               "checks": {"chk": {"command": "true", "exit_code": 0, "status": "pass"}}}
        approved = self.writer.configured_acceptance()
        res["reused_checks"] = []
        res["tagged_editor_tools"] = dict(release_tag=tag, tested_revision=self.REV, image_id="sha256:" + "c" * 64,
                                          wordcraft_sha256="d" * 64, editor_index_sha256="e" * 64)
        for criterion in ids:
            spec = approved["criteria"][criterion]
            decision = res["criteria"][criterion]
            decision.update(status="pending" if criterion in failing else "pass", checks=spec["checks"])
            if "operator_evidence" in spec:
                decision["operator_evidence"] = spec["operator_evidence"]
            for cid in spec["checks"]:
                res["checks"][cid] = {"id": cid, "command": approved["checks"][cid]["command"],
                                      "exit_code": 0, "status": "pass"}
        if whole:
            res["full_run_host"] = {"system": "linux", "kernel": "6.6.87.2-microsoft-standard-WSL2",
                                    "architecture": "x86_64", "local_docker_engine": "Docker Desktop"}
            for spec in approved["release_gates"].values():
                for cid in spec["checks"]:
                    res["checks"][cid] = {"id": cid, "command": approved["checks"][cid]["command"],
                                          "exit_code": 0, "status": "pass"}
            res["checks"]["release-signature"].update(
                release_tag=tag, verified_release={
                    "release_tag": tag, "tested_revision": self.REV, "install_zip_sha256": "a" * 64,
                    "setup_skill_sha256": "f" * 64, "module_index_sha256": "e" * 64,
                    "verified_image_digests": dict.fromkeys(self.writer.INSTALL_IMAGES, "sha256:" + "b" * 64),
                    "published_release": {"tagName": tag, "isDraft": False, "publishedAt": "2026-12-01T00:00:00Z"},
                },
            )
            res["checks"]["debt-audit"]["tail"] = ["ponytail markers: 3; ledger entries: 2"]
            res["checks"]["tagged-product-ci"]["product_ci_run"] = {
                "id": 1234, "attempt": 1, "release_tag": tag, "tested_revision": self.REV,
            }
        with open(os.path.join(self.dir, phase + ".json"), "w") as f:
            json.dump(res, f)
        with open(os.path.join(self.dir, phase + ".exit"), "w") as f:
            f.write("0" if ok else "1")

    def write_desktop_evidence(self, platform, **overrides):
        values = {
            "desktop_platform": platform, "release_tag": "v1.0.0", "tested_revision": self.REV,
            "working_tree_dirty": False, "status": "pass",
            "install_zip": f'togavsu-install-{overrides.get("release_tag", "v1.0.0")}.zip',
            "install_zip_sha256": "a" * 64,
            "verified_image_digests": {name: "sha256:" + "b" * 64 for name in
                                       ("togavsu-core", "togavsu-supervisor", "togavsu-postgres", "togavsu-caddy", "togavsu-laya")},
            "published_digest_revision": self.REV,
            "core_non_demo": True,
            "published_release": {"tagName": overrides.get("release_tag", "v1.0.0"),
                                  "isDraft": False, "publishedAt": "2026-12-01T00:00:00Z"},
            "verified_image_revisions": dict.fromkeys(("togavsu-core", "togavsu-supervisor", "togavsu-postgres", "togavsu-caddy", "togavsu-laya"), self.REV),
        }
        path = os.path.join(self.dir, f"desktop-install-{platform}.json")
        with open(path, "w", encoding="utf-8") as f:
            json.dump(dict(values, **overrides), f)
        return path

    def write_audit(self, tag="v1.0.0", count=2, phases=range(1, 8)):
        def review(name):
            return {"report": name, "review": "pass",
                    "sha256": hashlib.sha256(Path(self.dir, name).read_bytes()).hexdigest()}

        Path(self.dir, "release-audit.md").write_text(
            f"# Whole-repository simplification audit\nDebt ledger entries: {count}\nReview: pass\n"
            f"Tested revision: {self.REV}\n\n"
            "Completed the repository audit.\n"
        )
        for phase in phases:
            Path(self.dir, f"phase-{phase}.md").write_text(
                f"# Phase {phase} simplification review\nDebt ledger entries: 2\nReview: pass\n\n"
                f"Completed the review for phase {phase}.\n"
            )
        audit = {"release_tag": tag, "tested_revision": self.REV, "debt_count": count,
                 "whole_repository_review": review("release-audit.md"),
                 "phases": [dict(review(f"phase-{phase}.md"), phase=phase, debt_count=2) for phase in phases]}
        Path(self.dir, "simplification-audit.json").write_text(json.dumps(audit), encoding="utf-8")

    def write_all(self, **over):
        for phase, ids in self.TASK["phase_acceptance"].items():
            self.write_phase(phase, ids, **over.get(phase, {}))
        for platform in ("windows", "macos"):
            self.write_desktop_evidence(platform)
        self.write_audit()

    def test_full_run_and_passing_phases_give_a_passing_final_report(self):
        self.write_all()
        r = self.writer.build(self.TASK, self.dir)
        self.assertEqual((r["task_id"], r["status"], r["exit_code"]), ("release-certification", "pass", 0))
        self.assertEqual(r["command"], "sh scripts/ci/run-tagged-acceptance.sh")
        self.assertEqual(r["release_tag"], "v1.0.0")
        self.assertEqual(r["pending_acceptance_ids"], [])
        self.assertEqual(r["release_gates"], dict.fromkeys(self.writer.configured_gates(), "pass"))
        self.assertNotIn("missing_release_gates", r)
        self.assertEqual({name: item["status"] for name, item in r["desktop_platform_evidence"].items()},
                         {"windows": "pass", "macos": "pass"})
        self.assertEqual([c["id"] for c in r["phase_cases"]], list(self.TASK["phase_acceptance"]))
        self.assertEqual(r["simplification_audit"], json.loads(Path(self.dir, "simplification-audit.json").read_text()))

    def test_the_whole_phase_must_be_the_full_run_not_a_subset(self):
        self.write_all(**{"full-acceptance": {"mode": "subset"}})
        with self.assertRaises(SystemExit):
            self.writer.build(self.TASK, self.dir)

    def test_missing_live_tagged_product_ci_keeps_product_suites_pending(self):
        self.write_all()
        self.live_product_ci.side_effect = None
        self.live_product_ci.return_value = None
        report = self.writer.build(self.TASK, self.dir)
        self.assertEqual(report["status"], "pending")
        self.assertEqual(report["release_gates"]["product-suites"], "pending")

    def test_pending_desktop_and_gates_keep_the_final_report_pending(self):
        self.write_all(**{"full-acceptance": {"failing": ["AC-001"], "gates": {"signed-release": "pending"}},
                          "desktop-install": {"failing": ["AC-001"]}})
        r = self.writer.build(self.TASK, self.dir)
        self.assertEqual(r["status"], "pending")
        self.assertEqual(r["pending_acceptance_ids"], ["AC-001"])
        self.assertEqual(sorted(r["passed_acceptance_ids"] + r["pending_acceptance_ids"]), self.TASK["acceptance_ids"])
        cases = {c["id"]: c for c in r["phase_cases"]}
        self.assertEqual((cases["desktop-install"]["status"], cases["desktop-install"]["exit_code"]), ("fail", 1))
        self.assertEqual(cases["backup-restore"]["status"], "pass")

    def test_a_failing_gate_alone_keeps_the_final_report_pending(self):
        self.write_all(**{"full-acceptance": {"gates": {"signed-release": "pending", "docker-desktop": "pass"}}})
        r = self.writer.build(self.TASK, self.dir)
        self.assertEqual(r["status"], "pending")
        self.assertEqual(r["release_gates"]["signed-release"], "pending")

    def test_a_full_run_that_omits_a_configured_gate_stays_pending(self):
        gates = dict.fromkeys(self.writer.configured_gates(), "pass")
        gates.pop("docker-desktop")
        self.write_all(**{"full-acceptance": {"gates": gates}})
        r = self.writer.build(self.TASK, self.dir)
        self.assertEqual(r["status"], "pending")
        self.assertEqual(r["missing_release_gates"], ["docker-desktop"])

    def test_a_phase_with_a_pending_criterion_cannot_pass_certification(self):
        self.write_all()
        path = Path(self.dir, "backup-restore.json")
        run = json.loads(path.read_text())
        run["pending_acceptance_ids"] = run["passed_acceptance_ids"]
        run["passed_acceptance_ids"] = []
        path.write_text(json.dumps(run))
        report = self.writer.build(self.TASK, self.dir)
        self.assertEqual(report["status"], "pending")
        self.assertEqual(next(case["status"] for case in report["phase_cases"] if case["id"] == "backup-restore"), "fail")

    def test_a_subset_with_missing_check_evidence_is_pending_in_its_own_phase(self):
        self.write_all()
        path = Path(self.dir, "backup-restore.json")
        run = json.loads(path.read_text())
        del run["checks"]["backup-e2e"]
        path.write_text(json.dumps(run))
        report = self.writer.build(self.TASK, self.dir)
        case = next(case for case in report["phase_cases"] if case["id"] == "backup-restore")
        self.assertEqual(case["status"], "fail")
        self.assertEqual(case["pending_acceptance_ids"], ["AC-018"])
        self.assertEqual(report["status"], "pending")

    def test_certification_requires_the_tagged_editor_build_for_every_phase(self):
        self.write_all()
        path = Path(self.dir, "backup-restore.json")
        run = json.loads(path.read_text())
        run.pop("tagged_editor_tools")
        path.write_text(json.dumps(run))
        report = self.writer.build(self.TASK, self.dir)
        self.assertEqual(report["status"], "pending")
        self.assertEqual(report["unverified_tagged_build_phases"], ["backup-restore"])
        self.assertEqual(report["pending_acceptance_ids"], ["AC-018"])
        backup = next(case for case in report["phase_cases"] if case["id"] == "backup-restore")
        self.assertEqual(backup["pending_acceptance_ids"], ["AC-018"])

    def test_word_result_remains_pending_without_tagged_editor_provenance(self):
        self.write_all()
        path = Path(self.dir, "full-acceptance.json")
        run = json.loads(path.read_text())
        run.pop("tagged_editor_tools")
        path.write_text(json.dumps(run))
        report = self.writer.build(self.TASK, self.dir)
        full = next(case for case in report["phase_cases"] if case["id"] == "full-acceptance")
        self.assertIn("AC-041", report["pending_acceptance_ids"])
        self.assertIn("AC-041", full["pending_acceptance_ids"])
        self.assertNotIn("AC-041", full["passed_acceptance_ids"])

    def test_a_full_summary_does_not_prove_an_unrecorded_word_check(self):
        self.write_all()
        path = Path(self.dir, "full-acceptance.json")
        run = json.loads(path.read_text())
        del run["checks"]["word-evidence"]
        path.write_text(json.dumps(run))
        report = self.writer.build(self.TASK, self.dir)
        self.assertEqual(report["status"], "pending")
        self.assertIn("AC-041", report["pending_acceptance_ids"])

    def test_matching_platforms_cannot_certify_a_different_signed_release_zip(self):
        self.write_all()
        for platform in ("windows", "macos"):
            self.write_desktop_evidence(platform, install_zip_sha256="b" * 64)
        report = self.writer.build(self.TASK, self.dir)
        self.assertEqual(report["status"], "pending")
        self.assertEqual(report["release_gates"]["docker-desktop"], "pending")
        self.assertEqual(report["release_gates"]["signed-release"], "pass")
        self.assertIn("AC-001", report["pending_acceptance_ids"])

    def test_word_evidence_must_exist_in_the_tagged_tree_and_match_its_hash(self):
        record = "docs/release/evidence/AC-041-word.md"
        artifact = "docs/release/evidence/AC-041-word.docx"
        for problem in ("missing record", "missing artifact", "changed artifact"):
            with self.subTest(problem=problem):
                for name in (record, artifact):
                    shutil.copy(Path(ROOT, name), Path(self.repo, name))
                if problem == "changed artifact":
                    Path(self.repo, artifact).write_bytes(b"replace expected Word evidence")
                else:
                    Path(self.repo, record if problem == "missing record" else artifact).unlink()
                self.git("add", ".")
                self.git("commit", "-qm", problem)
                self.git("tag", "-f", "v1.0.0")
                self.REV = self.git("rev-parse", "HEAD")
                self.write_all()
                report = self.writer.build(self.TASK, self.dir)
                self.assertEqual(report["status"], "pending")
                self.assertEqual(report["pending_acceptance_ids"], ["AC-041"])

    def test_word_review_is_mandatory_and_must_name_the_reproduced_docx(self):
        manifest = Path(self.repo, "docs/release/acceptance-evidence.json")
        approved = self.writer.configured_acceptance()
        original = approved["criteria"]["AC-041"]["operator_evidence"]
        for operator in (None, dict(original, artifact="docs/release/evidence/other.docx")):
            with self.subTest(operator=operator):
                approved["criteria"]["AC-041"].pop("operator_evidence", None)
                if operator is not None:
                    approved["criteria"]["AC-041"]["operator_evidence"] = operator
                manifest.write_text(json.dumps(approved))
                self.git("commit", "-qam", "modify Word evidence")
                self.git("tag", "-f", "v1.0.0")
                self.REV = self.git("rev-parse", "HEAD")
                self.write_all()
                report = self.writer.build(self.TASK, self.dir)
                self.assertEqual(report["pending_acceptance_ids"], ["AC-041"])

    def test_unavailable_or_changed_live_release_keeps_release_and_desktop_gates_pending(self):
        self.write_all()
        self.live_release.side_effect = lambda artifacts: False
        report = self.writer.build(self.TASK, self.dir)
        self.assertEqual(report["status"], "pending")
        self.assertFalse(report["live_published_release_matches"])
        self.assertEqual(report["release_gates"]["signed-release"], "pending")
        self.assertEqual(report["release_gates"]["docker-desktop"], "pending")

    def test_word_review_must_record_a_successful_open_in_word(self):
        name = "docs/release/evidence/AC-041-word.md"
        note = Path(self.repo, name)
        note.write_text(note.read_text().replace("alerts on: opened with no repair and no prompt:", "alerts on: repair prompt:"))
        self.git("commit", "-qam", "Word requested repair")
        self.git("tag", "-f", "v1.0.0")
        self.REV = self.git("rev-parse", "HEAD")
        self.write_all()
        report = self.writer.build(self.TASK, self.dir)
        self.assertEqual(report["status"], "pending")
        self.assertEqual(report["pending_acceptance_ids"], ["AC-041"])

    def test_a_moved_public_tag_invalidates_otherwise_matching_local_evidence(self):
        self.write_all()
        with patch.dict(os.environ, {"TEST_PUBLIC_REVISION": "f" * 40}):
            report = self.writer.build(self.TASK, self.dir)
        self.assertFalse(report["certification_tag_matches"])
        self.assertEqual(report["status"], "pending")
        self.assertEqual(report["release_gates"]["signed-release"], "pending")

    def test_installer_evidence_requires_a_verified_non_demo_core(self):
        self.write_all()
        self.write_desktop_evidence("windows", core_non_demo=False)
        report = self.writer.build(self.TASK, self.dir)
        self.assertEqual(report["release_gates"]["docker-desktop"], "pending")

    def test_a_gate_requires_check_level_evidence_from_the_tested_tag(self):
        for change in ({}, {"command": "true"}, {"release_tag": "v2.0.0"}, {"exit_code": 1}):
            with self.subTest(change=change):
                self.write_all()
                path = Path(self.dir, "full-acceptance.json")
                run = json.loads(path.read_text())
                if change:
                    run["checks"]["release-signature"].update(change)
                else:
                    del run["checks"]["release-signature"]
                path.write_text(json.dumps(run))
                report = self.writer.build(self.TASK, self.dir)
                self.assertEqual(report["status"], "pending")
                self.assertEqual(report["release_gates"]["signed-release"], "pending")
                self.assertEqual(report["unverified_release_gates"], ["signed-release"])

    def test_zero_exit_does_not_overrule_recorded_test_problems(self):
        for check_id, criterion in (("release-signature", None), ("word-evidence", "AC-041")):
            with self.subTest(check=check_id):
                self.write_all()
                path = Path(self.dir, "full-acceptance.json")
                run = json.loads(path.read_text())
                run["checks"][check_id]["problems"] = ["a test was skipped"]
                path.write_text(json.dumps(run))
                report = self.writer.build(self.TASK, self.dir)
                self.assertEqual(report["status"], "pending")
                if criterion:
                    self.assertIn(criterion, report["pending_acceptance_ids"])
                else:
                    self.assertEqual(report["release_gates"]["signed-release"], "pending")

    def test_a_linux_or_reused_full_run_cannot_certify(self):
        for change in ({"full_run_host": {"system": "linux", "kernel": "6.8.0", "architecture": "x86_64"}},
                       {"reused_checks": ["core-suite"]}):
            with self.subTest(change=change):
                self.write_all()
                path = Path(self.dir, "full-acceptance.json")
                run = json.loads(path.read_text())
                run.update(change)
                path.write_text(json.dumps(run))
                report = self.writer.build(self.TASK, self.dir)
                self.assertEqual(report["status"], "pending")
                self.assertFalse(report["windows_desktop_full_run"])
                self.assertEqual(report["release_gates"]["docker-desktop"], "pending")

    def test_desktop_evidence_from_a_draft_or_without_publication_stays_pending(self):
        for release in (None, {"tagName": "v1.0.0", "isDraft": True, "publishedAt": None}):
            with self.subTest(release=release):
                self.write_all()
                self.write_desktop_evidence("windows", published_release=release)
                report = self.writer.build(self.TASK, self.dir)
                self.assertEqual(report["status"], "pending")
                self.assertEqual(report["desktop_platform_evidence"]["windows"]["status"], "pending")

    def test_a_single_desktop_platform_keeps_certification_pending(self):
        self.write_all()
        os.remove(os.path.join(self.dir, "desktop-install-macos.json"))
        report = self.writer.build(self.TASK, self.dir)
        self.assertEqual(report["status"], "pending")
        self.assertEqual(report["release_gates"]["docker-desktop"], "pending")
        self.assertEqual(report["desktop_platform_evidence"]["windows"]["status"], "pass")
        self.assertEqual(report["desktop_platform_evidence"]["macos"]["status"], "pending")
        self.assertEqual(report["pending_acceptance_ids"], ["AC-001"])
        cases = {case["id"]: case for case in report["phase_cases"]}
        for case in ("full-acceptance", "desktop-install"):
            self.assertEqual(cases[case]["pending_acceptance_ids"], ["AC-001"])
            self.assertEqual(cases[case]["status"], "fail")

    def test_desktop_evidence_must_match_platform_tag_and_tested_revision_and_pass(self):
        self.write_all()
        for mismatch in (
            {"desktop_platform": "windows"}, {"release_tag": "v1.0.1"},
            {"tested_revision": "d" * 40}, {"working_tree_dirty": True},
            {"status": "pending"}, {"install_zip": None}, {"verified_image_digests": {}},
            {"published_digest_revision": "c" * 39 + "d"}, {"verified_image_revisions": {}},
        ):
            with self.subTest(mismatch=mismatch):
                self.write_desktop_evidence("macos", **mismatch)
                report = self.writer.build(self.TASK, self.dir)
                self.assertEqual(report["status"], "pending")
                self.assertEqual(report["release_gates"]["docker-desktop"], "pending")
                self.assertEqual(report["desktop_platform_evidence"]["macos"]["status"], "pending")

    def test_different_install_artifacts_do_not_certify_both_platforms(self):
        self.write_all()
        self.write_desktop_evidence("macos", install_zip_sha256="f" * 64)
        report = self.writer.build(self.TASK, self.dir)
        self.assertEqual(report["status"], "pending")
        self.assertEqual(report["release_gates"]["docker-desktop"], "pending")

    def test_unrelated_tagged_checks_do_not_prove_guide_coverage_or_simplification(self):
        self.write_all()
        path = Path(self.dir, "full-acceptance.json")
        run = json.loads(path.read_text())
        run["checks"]["go-ui"]["command"] = "go test -run '^TestUIHelp$'"
        run["checks"]["go-settings-seed"] = {"command": "go test ./internal/settings", "status": "pass", "exit_code": 0}
        run["checks"].pop("debt-audit")
        path.write_text(json.dumps(run), encoding="utf-8")
        report = self.writer.build(self.TASK, self.dir)
        self.assertEqual(report["status"], "pending")
        self.assertCountEqual(report["pending_acceptance_ids"], ["AC-032", "AC-034"])
        full = next(case for case in report["phase_cases"] if case["id"] == "full-acceptance")
        self.assertEqual(full["status"], "fail")
        self.assertCountEqual(full["pending_acceptance_ids"], ["AC-032", "AC-034"])

    def test_missing_phase_review_or_mismatched_debt_count_keeps_audit_pending(self):
        self.write_all()
        for kwargs in ({"count": 3}, {"phases": range(1, 7)}, {"tag": "v1.0.1"}):
            with self.subTest(kwargs=kwargs):
                self.write_audit(**kwargs)
                report = self.writer.build(self.TASK, self.dir)
                self.assertEqual(report["status"], "pending")
                self.assertEqual(report["pending_acceptance_ids"], ["AC-034"])
                self.assertIsNone(report["simplification_audit"])

    def test_failed_pending_or_missing_review_artifacts_keep_certification_pending(self):
        for field, value, whole in (
            ("review", "pending", False), ("review", "fail", False),
            ("review", "pending", True), ("review", "fail", True),
            ("report", "missing-phase-report.md", False), ("report", "missing-audit.md", True),
            ("sha256", "0" * 64, False),
        ):
            with self.subTest(field=field, value=value, whole=whole):
                self.write_all()
                path = Path(self.dir, "simplification-audit.json")
                audit = json.loads(path.read_text())
                review = audit["whole_repository_review"] if whole else audit["phases"][0]
                review[field] = value
                path.write_text(json.dumps(audit), encoding="utf-8")
                report = self.writer.build(self.TASK, self.dir)
                self.assertEqual(report["status"], "pending")
                self.assertEqual(report["pending_acceptance_ids"], ["AC-034"])

    def test_whole_repository_review_must_name_the_tested_revision(self):
        self.write_all()
        whole = Path(self.dir, "release-audit.md")
        whole.write_text(whole.read_text().replace(self.REV, "f" * 40))
        index = Path(self.dir, "simplification-audit.json")
        audit = json.loads(index.read_text())
        audit["whole_repository_review"]["sha256"] = hashlib.sha256(whole.read_bytes()).hexdigest()
        index.write_text(json.dumps(audit))
        report = self.writer.build(self.TASK, self.dir)
        self.assertEqual(report["pending_acceptance_ids"], ["AC-034"])

    def test_phase_review_must_cover_its_own_phase_and_debt_count(self):
        for replacement in ("copied file", "copied body", "wrong debt"):
            with self.subTest(replacement=replacement):
                self.write_all()
                first = Path(self.dir, "phase-1.md").read_text()
                second = Path(self.dir, "phase-2.md")
                if replacement == "copied file":
                    second.write_text(first)
                elif replacement == "copied body":
                    second.write_text(first.replace("# Phase 1", "# Phase 2"))
                else:
                    second.write_text(second.read_text().replace("Debt ledger entries: 2", "Debt ledger entries: 5"))
                index = Path(self.dir, "simplification-audit.json")
                audit = json.loads(index.read_text())
                audit["phases"][1]["sha256"] = hashlib.sha256(second.read_bytes()).hexdigest()
                index.write_text(json.dumps(audit))
                report = self.writer.build(self.TASK, self.dir)
                self.assertEqual(report["pending_acceptance_ids"], ["AC-034"])

    def test_untagged_full_run_cannot_certify_a_release(self):
        self.write_all(**{"full-acceptance": {"tag": None}})
        r = self.writer.build(self.TASK, self.dir)
        self.assertEqual(r["status"], "pending")
        self.assertIsNone(r["release_tag"])

    def test_a_run_without_a_recorded_tag_cannot_certify_a_release(self):
        self.write_all()
        path = Path(self.dir, "full-acceptance.json")
        run = json.loads(path.read_text())
        run.pop("release_tag")
        path.write_text(json.dumps(run), encoding="utf-8")
        report = self.writer.build(self.TASK, self.dir)
        self.assertEqual(report["status"], "pending")
        self.assertIsNone(report["release_tag"])

    def test_report_requires_a_matching_tag_with_certification_tooling(self):
        tag = "v1.0.0-alpha.1"
        for revision in (self.REV, self.git("rev-parse", tag)):
            with self.subTest(revision=revision):
                self.REV = revision
                self.write_all(**{"full-acceptance": {"tag": tag}})
                for platform in ("windows", "macos"):
                    self.write_desktop_evidence(platform, release_tag=tag)
                self.write_audit(tag)
                report = self.writer.build(self.TASK, self.dir)
                self.assertFalse(report["certification_tag_matches"])
                self.assertEqual(report["status"], "pending")
                self.assertCountEqual(report["pending_acceptance_ids"], self.TASK["acceptance_ids"])
                self.assertEqual(report["passed_acceptance_ids"], [])
                self.assertTrue(all(status == "pending" for status in report["release_gates"].values()))

    def test_uncleared_rollback_gaps_keep_ac016_pending(self):
        phases = dict(self.TASK["phase_acceptance"])
        phases["full-acceptance"] = sorted(phases["full-acceptance"] + ["AC-016"])
        phases["signed-images-updater-load"] = ["AC-013", "AC-016"]
        self.TASK = dict(self.TASK, acceptance_ids=phases["full-acceptance"], phase_acceptance=phases)
        self.write_all()
        report = self.writer.build(self.TASK, self.dir)
        self.assertEqual(report["status"], "pending")
        self.assertEqual(report["pending_acceptance_ids"], ["AC-016"])

    def test_perf_criterion_requires_the_recorded_release_workload(self):
        phases = dict(self.TASK["phase_acceptance"])
        phases["full-acceptance"] = sorted(phases["full-acceptance"] + ["AC-017"])
        self.TASK = dict(self.TASK, acceptance_ids=phases["full-acceptance"], phase_acceptance=phases)
        self.write_all()
        path = Path(self.dir, "full-acceptance.json")
        run = json.loads(path.read_text())
        for samples in (1, 200):
            with self.subTest(samples=samples):
                run["checks"]["perf-p95"]["perf_workload"] = {"samples_per_endpoint": samples, "concurrency": 4}
                path.write_text(json.dumps(run))
                report = self.writer.build(self.TASK, self.dir)
                self.assertEqual(report["pending_acceptance_ids"], [] if samples == 200 else ["AC-017"])

    def test_approved_rollback_checks_must_pass_at_the_tested_revision(self):
        approved = self.writer.configured_acceptance()
        approved["criteria"]["AC-016"] = {"checks": ["rollback-proof"], "gaps": [],
                                           "rollback_checks": dict.fromkeys(("F2", "F3", "F4"), ["rollback-proof"])}
        approved["checks"]["rollback-proof"] = {"command": "sh scripts/ci/check-rollback.sh"}
        run = {"criteria": {"AC-016": {"checks": ["rollback-proof"]}}, "checks": {
            "rollback-proof": {"id": "rollback-proof", "command": "sh scripts/ci/check-rollback.sh",
                               "status": "pass", "exit_code": 0},
        }}
        self.assertTrue(self.writer.updater_evidence_passed(run, approved))
        mapped = approved["criteria"]["AC-016"]["rollback_checks"]
        mapped["F4"] = []
        self.assertFalse(self.writer.updater_evidence_passed(run, approved))
        mapped["F4"] = ["rollback-proof"]
        run["checks"]["rollback-proof"]["command"] = "true"
        self.assertFalse(self.writer.updater_evidence_passed(run, approved))

    def test_rollback_report_uses_tagged_commands_when_current_map_has_changed(self):
        phases = dict(self.TASK["phase_acceptance"])
        phases["full-acceptance"] = sorted(phases["full-acceptance"] + ["AC-016"])
        phases["signed-images-updater-load"] = ["AC-013", "AC-016"]
        self.TASK = dict(self.TASK, acceptance_ids=phases["full-acceptance"], phase_acceptance=phases)
        evidence_path = Path(self.repo, "docs/release/acceptance-evidence.json")
        approved = self.writer.configured_acceptance()
        approved["criteria"]["AC-016"] = {"checks": ["rollback-proof"], "gaps": [],
                                           "rollback_checks": dict.fromkeys(("F2", "F3", "F4"), ["rollback-proof"])}
        approved["checks"]["rollback-proof"] = {"command": "sh scripts/ci/check-rollback.sh"}
        evidence_path.write_text(json.dumps(approved))
        self.git("commit", "-qam", "accept rollback proof")
        self.git("tag", "-f", "v1.0.0")
        self.REV = self.git("rev-parse", "HEAD")
        self.write_all()
        approved["checks"]["rollback-proof"]["command"] = "sh scripts/ci/new-rollback-check.sh"
        evidence_path.write_text(json.dumps(approved))
        report = self.writer.build(self.TASK, self.dir)
        self.assertEqual(report["status"], "pass")
        self.assertIn("AC-016", report["passed_acceptance_ids"])

        # An otherwise passing phase cannot claim coverage for an unmapped rollback case.
        approved["checks"]["rollback-proof"]["command"] = "sh scripts/ci/check-rollback.sh"
        approved["criteria"]["AC-016"]["rollback_checks"]["F4"] = []
        evidence_path.write_text(json.dumps(approved))
        self.git("commit", "-qam", "leave F4 unmapped")
        self.git("tag", "-f", "v1.0.0")
        self.REV = self.git("rev-parse", "HEAD")
        self.write_all()
        report = self.writer.build(self.TASK, self.dir)
        self.assertEqual(report["pending_acceptance_ids"], ["AC-016"])
        for case in report["phase_cases"]:
            if "AC-016" in case["acceptance_ids"]:
                self.assertEqual(case["pending_acceptance_ids"], ["AC-016"])
                self.assertEqual(case["status"], "fail")

    def test_truncated_platform_or_audit_evidence_replaces_a_passing_report(self):
        task = dict(self.TASK, report_path="certification.json")
        output = Path(self.repo, task["report_path"])
        for filename in ("desktop-install-windows.json", "simplification-audit.json"):
            with self.subTest(filename=filename):
                self.write_all()
                output.write_text('{"status":"pass"}')
                Path(self.dir, filename).write_text('{"status":')
                with patch.object(self.writer, "assignment", return_value=task):
                    self.writer.main(["write_report.py", self.dir, "--task", "release-certification"])
                self.assertEqual(json.loads(output.read_text())["status"], "pending")

    def test_missing_phase_results_or_exit_replace_a_passing_certification_report(self):
        task = dict(self.TASK, report_path="certification.json")
        output = Path(self.repo, task["report_path"])
        for filename in ("backup-restore.json", "signed-images-updater-load.exit"):
            with self.subTest(filename=filename):
                self.write_all()
                output.write_text('{"status":"pass"}')
                Path(self.dir, filename).unlink()
                with patch.object(self.writer, "assignment", return_value=task), self.assertRaisesRegex(
                    SystemExit, "certification evidence is incomplete",
                ):
                    self.writer.main(["write_report.py", self.dir, "--task", "release-certification"])
                report = json.loads(output.read_text())
                self.assertEqual(report["status"], "pending")
                self.assertIn(filename, report["evidence_error"])
                self.assertEqual(report["passed_acceptance_ids"], [])

    def test_malformed_phase_data_cannot_keep_a_passing_certification_report(self):
        task = dict(self.TASK, report_path="certification.json")
        output = Path(self.repo, task["report_path"])
        for field, value in (("working_tree_dirty", None), ("working_tree_dirty", 0),
                             ("criteria", {"AC-041": None}), ("checks", {"release-signature": None})):
            with self.subTest(field=field, value=value):
                self.write_all()
                output.write_text('{"status":"pass"}')
                path = Path(self.dir, "full-acceptance.json")
                run = json.loads(path.read_text())
                run[field] = value
                path.write_text(json.dumps(run))
                with patch.object(self.writer, "assignment", return_value=task), self.assertRaisesRegex(
                    SystemExit, "certification evidence is incomplete",
                ):
                    self.writer.main(["write_report.py", self.dir, "--task", "release-certification"])
                self.assertEqual(json.loads(output.read_text())["status"], "pending")

    def test_extra_cannot_replace_computed_evidence(self):
        self.write_all(**{"full-acceptance": {"gates": {"signed-release": "pending"}}})
        report = self.writer.build(self.TASK, self.dir)
        for key in ("status", "tested_revision", "release_tag", "release_gates", "missing_release_gates",
                    "desktop_platform_evidence", "passed_acceptance_ids", "phase_cases"):
            with self.subTest(key=key), self.assertRaises(SystemExit):
                self.writer.add_extra(report, {key: "pass"})
        with self.assertRaises(SystemExit):
            self.writer.add_extra(report, [])
        supplemented = self.writer.add_extra(report, {"notes": "operator evidence still pending"})
        self.assertEqual(supplemented["status"], "pending")
        self.assertEqual(supplemented["notes"], "operator evidence still pending")

    def test_unknown_assignment_is_refused(self):
        with self.assertRaises(SystemExit):
            self.writer.assignment("no-such-task")


if __name__ == "__main__":
    unittest.main()
