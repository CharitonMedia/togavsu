import datetime as dt
import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import Mock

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
