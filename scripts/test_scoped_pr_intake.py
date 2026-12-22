import datetime as dt
import hashlib
import hmac
import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import Mock, patch

import build_controller as bc
import scoped_pr_intake as intake

loader = importlib.util.spec_from_file_location("gateway", Path(__file__).resolve().parents[1] / "deploy/controller/build_inference.py")
gateway = importlib.util.module_from_spec(loader)
loader.loader.exec_module(gateway)


class ScopedIntakeTests(unittest.TestCase):
    def setUp(self):
        self.locks = {"pr:" + str(n): {"repo": intake.REPO, "approved_by": "Patrick Nolan",
            "approval_ref": "owner", "scope": "fixed", "criteria": {"A": "fixed"}}
            for lane in intake.ASSIGNMENTS.values() for n, _ in lane}
        self.prs = {}
        for scope, lane in intake.ASSIGNMENTS.items():
            for n, branch in lane:
                self.prs[n] = {"number": n, "state": "open", "merged": False,
                    "head": {"sha": intake.HISTORY[n][0], "ref": branch, "repo": {"full_name": intake.REPO}},
                    "base": {"ref": intake.BASE[scope], "repo": {"full_name": intake.REPO}}}
        self.remote = Mock()
        def gh(path):
            if path.startswith("contents/"):
                import base64
                return {"content": base64.b64encode(json.dumps({"version":1, "contracts":self.locks}).encode()).decode()}
            return self.prs[int(path.split("/")[-1])]
        self.remote.gh.side_effect = gh

    def test_only_existing_pr_and_dependency(self):
        with tempfile.TemporaryDirectory() as d:
            state = Path(d)
            self.assertEqual(bc.base_branch({"base_branch":"build/pasu"}), "build/pasu")
            with self.assertRaises(ValueError):
                bc.base_branch({"base_branch":"integration/data-migration"})
            with self.assertRaises(ValueError):
                intake.request_number(state,"t3",362,self.remote)
            with self.assertRaises(ValueError):
                intake.request_number(state,"t3",313,self.remote)
            intake.request_number(state,"t3",318,self.remote)
            intake.request_number(state,"t3",318,self.remote)
            self.assertEqual(list(json.loads((state/"requests.json").read_text())),["318"])
            self.prs[318]["base"]["ref"] = "build/pasu"
            with self.assertRaises(ValueError):
                intake.request_number(state,"t3",318,self.remote)

    def test_owner_reset_and_exact_revision_accounting(self):
        self.assertEqual(intake.HISTORY[313][1], 7)
        self.assertEqual(intake.HISTORY[362][1], 3)
        self.assertEqual(set(intake.OWNER_RESET), {313, 362})
        for n in (313, 362):
            authority = Mock()
            authority.gh.side_effect = [{"id": intake.OWNER_RESET[n], "issue_url": "https://api.github.com/repos/CharitonMedia/togavsu/issues/" + str(n),
                "user": {"login": "pattalkslaw-del"}, "body": intake.RESET_BODY}, {"permission": "admin"}]
            self.assertEqual(intake.prior_budget(authority, n), 0)
            authority.gh.side_effect = RuntimeError("unavailable")
            self.assertEqual(intake.prior_budget(authority, n), intake.HISTORY[n][1])
        remote = Mock()
        old, target, updated = "a"*40, "b"*40, "c"*40
        self.assertTrue(intake.integrated_head(remote, old, old, None))
        self.assertFalse(intake.integrated_head(remote, updated, old, None))
        remote.git.side_effect = ["", old+" "+target, "d"*40, "d"*40]
        self.assertTrue(intake.integrated_head(remote, updated, old, [old,target]))
        remote.git.side_effect = ["", old+" "+target, "d"*40, "e"*40]
        self.assertFalse(intake.integrated_head(remote, updated, old, [old,target]))

    def test_independently_verified_predecessor_is_durably_reconciled(self):
        with tempfile.TemporaryDirectory() as d:
            state = Path(d)
            pr = self.prs[362]
            pr.update(merged=True, state="closed", merge_commit_sha="d"*40)
            completion = {"pr":362,"merge_sha":"d"*40,"head":pr["head"]["sha"],"report":"verified"}
            with patch.object(intake,"verify_predecessor",return_value=completion) as verify:
                intake.request_number(state,"pasu",363,self.remote)
                verify.assert_called_once()
            saved = json.loads((state/"controller.json").read_text())
            self.assertEqual(saved["tasks"]["pr-362"]["completed"], completion)
            self.assertIn("363",json.loads((state/"requests.json").read_text()))

    def test_predecessor_rejects_nonrequired_failed_or_pending_checks(self):
        pr = dict(self.prs[362], merge_commit_sha="d" * 40)
        remote = Mock()
        remote.gh.return_value = {"required_status_checks": {"contexts": list(intake.REQUIRED)}}
        checks = {name: {"status": "completed", "conclusion": "success"} for name in intake.REQUIRED}
        with patch.object(intake, "protection_enforces_checkpoints", return_value=True), patch.object(intake, "Controller") as guard:
            guard.return_value.admins_accepted.return_value = True
            guard.return_value.bypass_gaps.return_value = []
            for status, conclusion in (("completed", "failure"), ("in_progress", None)):
                with self.subTest(status=status, conclusion=conclusion):
                    remote.checks.return_value = dict(checks, **{"Core tests": {"status": status, "conclusion": conclusion}})
                    with self.assertRaisesRegex(ValueError, "Predecessor checks not verified"):
                        intake.verify_predecessor(remote, {}, pr, "build/pasu", Path("."))
            remote.review.assert_not_called()

    def test_contract_binding_and_cap(self):
        with tempfile.TemporaryDirectory() as d:
            state = Path(d)
            spec = intake.spec_for(self.locks,318,"claude/release-add-pdf-module")
            remote = intake.ScopedRemote(state,state,worker="local",shares={"local":1},
                models={"local":["qwen4-xenithium-b70-1"]},free_first=True)
            remote.gh = self.remote.gh
            remote.specs={spec["id"]:spec}
            remote.released={"318":spec["contract_digest"]}
            agent={"task":"pr-318","prior_corrections":0,"contract_digest":spec["contract_digest"],"pr":318,"branch":spec["branch"],"runs":[{}]*4}
            with self.assertRaises(bc.DispatchRefused):
                remote.dispatch_on({"id":agent},"id","fixed")
            agent["runs"]=[]
            agent["prior_corrections"]=7
            with self.assertRaises(bc.DispatchRefused):
                remote.dispatch_on({"id":agent},"id","fixed")
            self.locks["pr:318"]["criteria"]["A"]="changed"
            with self.assertRaises(bc.LaneRejected):
                remote.bound(agent)
            self.locks["pr:318"]["criteria"]["A"]="fixed"
            (state/"STOP").touch()
            with self.assertRaises(bc.LaneRejected):
                remote.bound(agent)

    def test_scoped_gateway_preserves_both_stops_and_rejects_other_runs(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d)
            (root/"build-gateway.token").write_text("test")
            for name in (".build-state",".build-state-batch2"):
                (root/name).mkdir()
                (root/name/"STOP").touch()
            s=root/".build-state-scoped-t3";s.mkdir()
            (s/"requests.json").write_text(json.dumps({"318":"test-digest"}))
            run_id="run-"+"a"*36
            records={"id":{"pr":318,"contract_digest":"test-digest","task":"pr-318","model":"qwen4-xenithium-b70-1",
               "runs":[{"id":run_id,"worker":"local","dispatched_at":dt.datetime.now(dt.timezone.utc).isoformat()}]}}
            (s/"lane-agents.json").write_text(json.dumps(records))
            g=gateway.Gateway(root,root)
            self.assertFalse(g.scoped_run(run_id,"local","qwen4-xenithium-b70-1",g.token))
            # Verify a dedicated admission signature, including exact body and
            # GitHub run identity; the legacy bearer cannot mint a lease.
            (root/"scoped-admission.key").write_text("dedicated-test-key")
            with self.assertRaises(gateway.Rejected):
                g.verify_job(g.token, run_id, {})
            raw = json.dumps({}, sort_keys=True, separators=(",", ":")).encode()
            signature = hmac.new(b"dedicated-test-key", b"123\n"+raw, hashlib.sha256).hexdigest()
            metadata = {"id":123,"display_title":"Lane "+run_id,"path":".github/workflows/lane-agent.yml",
                "head_branch":"main","event":"workflow_dispatch","run_attempt":1,"actor":{"login":"pattalkslaw-del"}}
            with patch.object(gateway.subprocess,"run",return_value=Mock(stdout=json.dumps(metadata))):
                self.assertEqual(g.verify_job("123:"+signature,run_id,{}),"123")
                with self.assertRaises(gateway.Rejected):
                    g.verify_job("123:"+signature,run_id,{"changed":True})
            g.verify_job=Mock(return_value="123")
            r=records["id"]
            r.update(branch="claude/release-add-pdf-module")
            r["runs"][0].update(base="a"*40,prompt_z="fixed")
            (s/"lane-agents.json").write_text(json.dumps(records))
            payload={"run":run_id,"worker":"local","model":"qwen4-xenithium-b70-1",
                "task":"pr-318","branch":r["branch"],"base":"a"*40,"agent":"id","prompt_z":"fixed"}
            with self.assertRaises(gateway.Rejected):
                g.admit(dict(payload,prompt_z="changed"),"signed-job")
            token=g.admit(payload,"signed-job")
            self.assertTrue(g.scoped_run(run_id,"local","qwen4-xenithium-b70-1",token))
            with self.assertRaises(gateway.Rejected):
                g.admit(payload,"signed-job")
            self.assertFalse(g.scoped_run(run_id,"cheaper-paid",gateway.PAID))
            self.assertFalse(g.scoped_run("run-"+"b"*36,"local","qwen4-xenithium-b70-1"))
            with self.assertRaises(gateway.Rejected):
                g.call("local",{})
            (s/"STOP").touch()
            self.assertFalse(g.scoped_run(run_id,"local","qwen4-xenithium-b70-1",token))


if __name__=="__main__":
    unittest.main()
