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


CHECK={"id":123,"details_url":"https://github.com/CharitonMedia/togavsu/actions/runs/1/job/2","status":"completed","conclusion":"failure"}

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
                    "base": {"ref": intake.BASE[scope], "repo": {"full_name": intake.REPO},"sha":"a"*40}, "mergeable":True}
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

    def test_new_core_remediation_assignments_are_independent_and_exact(self):
        expected = {408, 409, 410, 411, 415}
        self.assertTrue(expected.issubset(dict(intake.ASSIGNMENTS["t3"])))
        specs = intake.assignment_specs(self.locks, "t3")
        by_number = {spec["existing_pr"]: spec for spec in specs}
        self.assertEqual(by_number[313]["depends_on"], ["pr-318"])
        for number in expected:
            self.assertEqual(by_number[number]["depends_on"], [])
        with tempfile.TemporaryDirectory() as d:
            state = Path(d)
            for number in sorted(expected):
                intake.request_number(state, "t3", number, self.remote)
            self.assertEqual(set(json.loads((state/"requests.json").read_text())),
                             {str(number) for number in expected})
        with tempfile.TemporaryDirectory() as d:
            with self.assertRaisesRegex(ValueError, "not assigned"):
                intake.request_number(Path(d), "t3", 416, self.remote)
        with tempfile.TemporaryDirectory() as d:
            self.prs[408]["head"]["sha"] = "f" * 40
            with self.assertRaisesRegex(ValueError, "Admission head changed"):
                intake.request_number(Path(d), "t3", 408, self.remote)

    def test_t3_allowlists_include_only_locked_remediation_prs(self):
        from pathlib import Path
        root = Path(__file__).resolve().parents[1]
        expected = "408, 409, 410, 411, 415"
        gateway_source = (root / "deploy/controller/build_inference.py").read_text()
        bridge_source = (root / "deploy/controller/t3-scoped-bridge.py").read_text()
        agent_source = (root / "scripts/scoped_agent_intake.py").read_text()
        self.assertIn(expected, gateway_source)
        self.assertIn("408,409,410,411,415", bridge_source)
        self.assertIn("408,409,410,411,415", agent_source)
        self.assertEqual(set(intake.ASSIGNMENTS["t3"][-5:][i][0] for i in range(5)),
                         {408, 409, 410, 411, 415})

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
            agent={"task":"pr-318","worker":"openrouter","prior_corrections":0,"contract_digest":spec["contract_digest"],"pr":318,"branch":spec["branch"],"runs":[{}]*4}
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

    def test_distinct_defect_after_lifetime_count_requires_exact_intent(self):
        with tempfile.TemporaryDirectory() as d:
            state = Path(d)
            spec = intake.spec_for(self.locks,318,"claude/release-add-pdf-module")
            remote = intake.ScopedRemote(state,state,worker="openrouter",shares={"openrouter":1},
                models={"openrouter":["synthetic-model"]},free_first=True)
            remote.gh = self.remote.gh
            remote.specs = {spec["id"]:spec}
            remote.released = {"318":spec["contract_digest"]}
            head = self.prs[318]["head"]["sha"]
            run = {"id":"run-latest","published":{"head":head}}
            agent = {"task":"pr-318","worker":"openrouter","prior_corrections":0,
                "contract_digest":spec["contract_digest"],"pr":318,"branch":spec["branch"],
                "expected_head":head,"runs":[run]*5}
            record = {"agent_id":"id","repair_problems":{"old":{"attempts":3},"new":{"attempts":0}},
                "intent":{"key":"review:"+head+":recovery:synthetic","previous_run":"run-latest",
                    "repair":True,"problems":["new"]}}
            def save():
                (state/"controller.json").write_text(json.dumps({"tasks":{"pr-318":record}}))
            save()
            proof = {"task":"pr-318","head":head,"mode":"review","problems":["new"],"reviewed_base":"a"*40,"review_signature":intake.reviewed_pr_signature(self.prs[318]),"checkpoint":intake.checkpoint_identity(CHECK)}
            remote._locked_reliability_proof = proof
            record["pending_scoped_proof"] = proof
            save()
            with patch.object(bc.ActionsRemote,"dispatch_on",return_value="new-run") as dispatch, patch.object(intake,"latest_review_check",return_value=CHECK) as latest:
                self.assertEqual(remote.dispatch_on({"id":agent},"id","fixed"),"new-run")
                dispatch.assert_called_once()
                self.prs[318]["body"]="changed at same SHA"
                with self.assertRaises(bc.DispatchRefused):
                    remote.dispatch_on({"id":agent},"id","fixed")
                self.prs[318].pop("body")
                latest.return_value=dict(CHECK,id=124,status="in_progress")
                with self.assertRaises(bc.DispatchRefused):
                    remote.dispatch_on({"id":agent},"id","fixed")
                latest.return_value=CHECK
                for update in ({"attempts":3},):
                    record["repair_problems"]["new"].update(update)
                    save()
                    with self.assertRaises(bc.DispatchRefused):
                        remote.dispatch_on({"id":agent},"id","fixed")
                record["repair_problems"]["new"]["attempts"]=0
                record["intent"]["previous_run"]="stale-run"
                save()
                with self.assertRaises(bc.DispatchRefused):
                    remote.dispatch_on({"id":agent},"id","fixed")
                record["intent"]["previous_run"]="run-latest"
                save()
                agent["worker"]="local"
                with self.assertRaises(bc.DispatchRefused):
                    remote.dispatch_on({"id":agent},"id","fixed")
                self.assertEqual(dispatch.call_count,1)

    def test_verified_interruption_recovery_is_bound_and_bounded(self):
        with tempfile.TemporaryDirectory() as d:
            state=Path(d)
            remote=Mock(work_dir=state)
            head="a"*40
            remote.bound.return_value={"number":318,"head":{"sha":head},"base":{"ref":"main"},"mergeable":True}
            agent={"task":"pr-318","pr":318,"worker":"openrouter","prior_corrections":0,
                "expected_head":head,"runs":[{"id":"run-last","published":{"head":head}}]}
            receipt={"run":"run-last","head":head,"cause":"OpenCode compaction output limit","problems":["only-this-defect"],"dispatched_problems":["only-this-defect"]}
            record={"agent_id":"id","intent":{"key":"rollover:run-last","previous_run":"run-last",
                "repair":False},"worker_recovery_receipts":[receipt]}
            proof=dict(receipt,task="pr-318",mode="interruption",review_signature=intake.reviewed_pr_signature(remote.bound.return_value),checkpoint=intake.checkpoint_identity(CHECK))
            record["pending_scoped_proof"]=proof
            record["scoped_attempts"]={"run-last":["only-this-defect"]}
            def save():
                (state/"controller.json").write_text(json.dumps({"tasks":{"pr-318":record}}))
            save()
            with patch.object(bc.ActionsRemote,"dispatch_on",return_value="recovered") as dispatch, patch.object(intake,"latest_review_check",return_value=CHECK):
                self.assertEqual(intake.verified_recovery_dispatch(remote,{"id":agent},"id","fixed",head,proof),"recovered")
                record["worker_recovery_receipts"]=[receipt,dict(receipt,run="run-a"),dict(receipt,run="run-b"),dict(receipt,run="run-c")]
                save()
                with self.assertRaises(bc.DispatchRefused):
                    intake.verified_recovery_dispatch(remote,{"id":agent},"id","fixed",head,proof)
                record["worker_recovery_receipts"]=[]
                save()
                with self.assertRaises(bc.DispatchRefused):
                    intake.verified_recovery_dispatch(remote,{"id":agent},"id","fixed",head,proof)
                self.assertEqual(dispatch.call_count,1)

    def test_dispatch_rejects_rebuild_proof_for_directed_repair(self):
        with tempfile.TemporaryDirectory() as d:
            state=Path(d)
            remote=Mock(work_dir=state)
            head="a"*40
            base="b"*40
            pr={"number":318,"head":{"sha":head},"base":{"ref":"main","sha":base},"mergeable":True}
            remote.bound.return_value=pr
            remote.gh.return_value={"behind_by":0}
            entry={"id":"run-last","published":{"head":head},"base":head,"github_run_id":123}
            agent={"task":"pr-318","pr":318,"worker":"openrouter","prior_corrections":0,"expected_head":head,"runs":[entry]}
            receipt={"run":"run-last","head":head,"cause":"credential-shaped content refused","problems":["A"],"dispatched_problems":["A"]}
            decision={"mode":"repair","run":"run-last","head":head,"published":head,"job":123,"problems":["A"]}
            record={"agent_id":"id","intent":{"key":"rollover:run-last","previous_run":"run-last","repair":False},
                    "worker_recovery_receipts":[receipt],"scoped_attempts":{"run-last":["A"]},
                    "scoped_rebuild_targets":{"run-last":base},"agent_disposition":decision}
            proof=dict(receipt,task="pr-318",mode="interruption",review_signature=intake.reviewed_pr_signature(pr),
                       checkpoint=intake.checkpoint_identity(CHECK),reviewed_base=base,agent_disposition=decision)
            def save():
                record["pending_scoped_proof"]=proof
                (state/"controller.json").write_text(json.dumps({"tasks":{"pr-318":record}}))
            with patch.object(bc.ActionsRemote,"dispatch_on",return_value="recovered") as dispatch,patch.object(intake,"latest_review_check",return_value=CHECK):
                save()
                self.assertEqual(intake.verified_recovery_dispatch(remote,{"id":agent},"id","repair",head,proof),"recovered")
                proof["rebuild_target"]=base
                save()
                with self.assertRaisesRegex(bc.DispatchRefused,"changed the admitted rebuild strategy"):
                    intake.verified_recovery_dispatch(remote,{"id":agent},"id","replacement",head,proof)
                proof.pop("rebuild_target")
                receipt["problems"]=["A","B"]
                receipt["dispatched_problems"]=["A","B"]
                proof["problems"]=["A","B"]
                record["scoped_attempts"]["run-last"]=["A","B"]
                save()
                with self.assertRaisesRegex(bc.DispatchRefused,"Missing verified interruption receipt"):
                    intake.verified_recovery_dispatch(remote,{"id":agent},"id","repair",head,proof)
                self.assertTrue(intake.bounded_recovery(record,dict(receipt,dispatched_problems=["A"])))
                save()
                self.assertEqual(intake.verified_recovery_dispatch(remote,{"id":agent},"id","repair",head,proof),"recovered")
                self.assertEqual(dispatch.call_count,2)

    def test_rewording_does_not_reopen_exhausted_issue(self):
        a={"kind":"acceptance","criterion":"A","file":"a.py:10","detail":"Missing validation"}
        same=dict(a,file="a.py:42",detail="Missing validation")
        restated=dict(a,detail="Validation is absent")
        distinct=dict(a,file="b.py",detail="Missing different validation")
        record={"repair_problems":{}}
        self.assertTrue(intake.identify_findings(record,[a]))
        key=intake.finding_fingerprint(a)
        record["repair_problems"][key]={"attempts":3}
        self.assertTrue(intake.identify_findings(record,[same]))
        self.assertFalse(intake.identify_findings(record,[restated]))
        record["repair_problems"][intake.finding_fingerprint(restated)]={"attempts":0}
        self.assertFalse(intake.identify_findings(record,[restated]))
        self.assertFalse(intake.identify_findings(record,[a,restated]))
        distinct_same_file=dict(a,file="a.py:44",detail="Different validation elsewhere")
        self.assertTrue(intake.identify_findings(record,[a,distinct_same_file]))
        self.assertTrue(intake.identify_findings(record,[distinct]))
        self.assertEqual(record["repair_problems"][key]["attempts"],3)

    def test_recovery_preserves_attempt_defects_and_limit_count(self):
        agent={"runs":[{"id":"current"},{"id":"old"}]}
        record={"scoped_attempts":{"current":["only-B"]}}
        self.assertEqual(intake.bound_attempt(record,agent,{"id":"current"},[]),["only-B"])
        self.assertIsNone(intake.bound_attempt(record,agent,{"id":"unbound"},[]))
        for n in range(3):
            self.assertTrue(intake.bounded_recovery(record,{"run":str(n),"cause":"provider usage limit"}))
        self.assertFalse(intake.bounded_recovery(record,{"run":"fourth","cause":"provider usage limit"}))
        record["delivered"]=["rollover:2"]
        self.assertFalse(intake.bounded_recovery(record,{"run":"2","cause":"provider usage limit"}))

    def test_undelivered_recovery_accepts_verified_narrowing_without_extra_count(self):
        for integrated in (False,True):
            with self.subTest(integrated=integrated):
                first={"run":"current","head":"a"*40,"cause":"provider usage limit",
                       "problems":["A","B","C"],"dispatched_problems":["A","B"]}
                record={"worker_recovery_receipts":[first]}
                head="d"*40 if integrated else "a"*40
                if integrated:record["scoped_integrations"]=[["a"*40,"b"*40,head]]
                full=dict(first,head=head)
                self.assertTrue(intake.bounded_recovery(record,full,integrated=integrated))
                narrow=dict(full,dispatched_problems=["A"])
                self.assertTrue(intake.bounded_recovery(record,narrow,integrated=integrated))
                self.assertTrue(intake.bounded_recovery(record,narrow,integrated=integrated))
                self.assertEqual(len(record["worker_recovery_receipts"]),1)
                self.assertEqual(first["dispatched_problems"],["A","B"])
                auth=first["integrated_authorizations" if integrated else "same_head_authorizations"]
                self.assertEqual(len([x for x in auth if x["dispatched_problems"]==["A"]]),1)
                self.assertFalse(intake.bounded_recovery(record,dict(narrow,dispatched_problems=["C"]),integrated=integrated))
                self.assertFalse(intake.bounded_recovery(record,dict(narrow,cause="different"),integrated=integrated))
                record["delivered"]=["rollover:current"]
                self.assertFalse(intake.bounded_recovery(record,narrow,integrated=integrated))

    def test_terminal_failure_requires_actual_last_worker_error(self):
        job={"steps":[{"name":"Run assignment","started_at":"2026-12-22T01:00:00Z",
            "completed_at":"2026-12-22T01:00:10Z"}]}
        known=b"2026-12-22T01:00:05Z Error: Compaction summary reached the output token limit\n"
        exit_line=b"2026-12-22T01:00:06Z ##[error]Process completed with exit code 1.\n"
        self.assertEqual(intake.terminal_worker_cause(known+exit_line,job),"OpenCode compaction output limit")
        wrong=b"2026-12-22T01:00:05.5Z Error: unrelated failure\n"
        self.assertIsNone(intake.terminal_worker_cause(known+wrong+exit_line,job))
        self.assertIsNone(intake.terminal_worker_cause(known+exit_line+b"2026-12-22T01:00:07Z Error: unrelated failure\n",job))
        self.assertIsNone(intake.terminal_worker_cause(known,job))

    def test_consecutive_clean_target_updates_preserve_published_chain(self):
        record={"updated_for":["h","main1"]}
        remote=Mock()
        with patch.object(intake,"integrated_head",side_effect=lambda remote,actual,expected,pair: actual==expected or (pair and pair[0]==expected)) as verify:
            self.assertTrue(intake.verify_integrated_result(remote,record,"h","h1"))
            record["updated_for"]=["h1","main2"]
            self.assertTrue(intake.verify_integrated_result(remote,record,"h","h2"))
            self.assertTrue(intake.verify_integrated_result(remote,record,"h","h2"))
            self.assertEqual(len(record["scoped_integrations"]),2)
            self.assertEqual(verify.call_count,2)
            self.assertFalse(intake.verify_integrated_result(remote,record,"h","unapproved"))

    def test_legacy_history_recovers_authenticated_prior_defect_identity(self):
        old={"kind":"acceptance","criterion":"A","file":"old.py:2","detail":"Old defect"}
        new=dict(old,file="new.py:3",detail="Different defect")
        key=intake.finding_fingerprint(old)
        head="a"*40
        base="b"*40
        spec=intake.spec_for(self.locks,318,"claude/release-add-pdf-module")
        pr=self.prs[318]
        report={"task_id":"unassigned","reviewed_head":head,"reviewed_base":base,
                "verdict":"fail","findings":[old],"summary":"locked failure","contract_digest":spec["contract_digest"]}
        context={"task_id":"unassigned","head":head,"base":base,"pr":318,"body":"prior body",
                 "title":"prior title","base_ref":"main","contract_digest":spec["contract_digest"]}
        remote=Mock()
        check={"id":123,"name":"Codex checkpoint","status":"completed","conclusion":"failure"}
        remote.gh.side_effect=lambda path: {"check_runs":[check]} if "/check-runs?" in path else {"behind_by":0}
        remote.native_check.return_value=check
        remote.review.return_value=(report,context)
        record={"repair_problems":{key:{"attempts":3}},"delivered":["review:"+head+":recovery:old"]}
        self.assertFalse(intake.identify_findings(record,[new]))
        intake.reconcile_legacy_findings(remote,record,spec,pr,base)
        self.assertTrue(intake.identify_findings(record,[new]))
        self.assertEqual(record["repair_problems"][key]["attempts"],3)
        self.assertEqual(record["scoped_history_receipts"]["123"]["head"],head)

    def reliability_fixture(self, status):
        spec=intake.spec_for(self.locks,318,"claude/release-add-pdf-module")
        head="a"*40
        pr=dict(self.prs[318],head=dict(self.prs[318]["head"],sha=head),
                mergeable=True,draft=True)
        record={"agent_id":"id"}
        snapshot={"status":status,"run_id":"current"}
        controller=Mock(base="main")
        controller.approved_assignment.return_value=True
        controller.remote.load.return_value={"id":{"expected_head":head,"runs":[
            {"id":"current","base":head,"published":{"head":head},"limit_marked":True}]}}
        controller.remote.bound.return_value=pr
        controller.remote.changed_files.return_value=[]
        controller.remote.gh.side_effect=lambda path,*args: pr if path=="pulls/318" else {"behind_by":1}
        return controller,spec,record,snapshot,pr

    def test_draft_refresh_before_waiting_on_stale_review(self):
        c,spec,record,snapshot,pr=self.reliability_fixture("FINISHED")
        with patch.object(bc,"validate_snapshot"), patch.object(intake,"protection_enforces_checkpoints",return_value=True), patch.object(intake,"current_review",return_value=(None,None,None)) as review:
            intake.process_reliability(c,spec,record,snapshot,"b"*40)
        self.assertEqual(record["updated_for"],["a"*40,"b"*40])
        c.remote.gh.assert_any_call("pulls/318/update-branch","PUT",{"expected_head_sha":"a"*40})
        review.assert_called_once()
        c.followup.assert_not_called()

    def test_pending_draft_review_never_refreshes_unsafe_branch(self):
        for labels,files in [([{"name":"togavsu-task:other"}],[]),
                             ([],[{"filename":next(iter(bc.PROTECTED))}]),
                             ([],[{"filename":"public.py","previous_filename":".github/other.yml"}])]:
            with self.subTest(labels=labels,files=files):
                c,spec,record,snapshot,pr=self.reliability_fixture("FINISHED")
                pr["labels"]=labels
                c.remote.changed_files.return_value=files
                with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(None,None,None)) as review:
                    intake.process_reliability(c,spec,record,snapshot,"b"*40)
                c.halt.assert_called_once()
                c.followup.assert_not_called()
                review.assert_not_called()
                self.assertNotIn("updated_for",record)

    def test_clean_updated_interruption_routes_fresh_locked_review(self):
        for retained in (True,False):
            with self.subTest(retained=retained):
                c,spec,record,snapshot,pr=self.reliability_fixture("ERROR")
                c.plan={"max_corrections_per_assignment":3}
                record["halted"]=intake.INTERRUPTED
                entry=c.remote.load.return_value["id"]["runs"][0]
                entry.update(base="c"*40,published={"head":"c"*40},github_run_id=123)
                record["scoped_integrations"]=[["c"*40,"b"*40,"a"*40]]
                if retained:
                    record["verified_interrupted_results"]={"current":{"run":"current","head":"c"*40,
                        "job":123,"artifact":456,"cause":"OpenCode compaction output limit","discarded_uncommitted":True}}
                c.remote.gh.side_effect=lambda path,*args: pr if path=="pulls/318" else {"behind_by":0}
                f={"kind":"acceptance","criterion":"A","file":"x.py:4","detail":"Fresh locked defect"}
                report={"verdict":"fail","findings":[f]}
                with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)),patch.object(intake,"verify_interruption",return_value=None) as verify:
                    intake.process_reliability(c,spec,record,snapshot,"a"*40)
                if retained:
                    verify.assert_not_called()
                    c.followup.assert_called_once()
                    self.assertTrue(c.followup.call_args.kwargs["repair"])
                    self.assertNotIn("halted",record)
                else:
                    c.followup.assert_not_called()
                    c._process_existing.assert_called_once()

    def test_unchanged_interruption_remains_recoverable_behind_clean_target(self):
        c,spec,record,snapshot,pr=self.reliability_fixture("ERROR")
        pr["draft"]=False
        f={"kind":"acceptance","criterion":"A","file":"x.py","detail":"Known defect"}
        report={"verdict":"fail","findings":[f]}
        c.remote.changed_files.return_value=[]
        receipt={"run":"current","head":"a"*40,"cause":"OpenCode compaction output limit"}
        with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)),patch.object(intake,"verify_interruption",return_value=receipt) as verify:
            intake.process_reliability(c,spec,record,snapshot,"b"*40)
        verify.assert_called_once()
        c.followup.assert_called_once()
        self.assertFalse(c.followup.call_args.kwargs["repair"])
        self.assertEqual(record["scoped_attempts"]["current"],[intake.finding_fingerprint(f)])

    def test_limit_never_rolls_over_regression_even_if_behind(self):
        c,spec,record,snapshot,pr=self.reliability_fixture("ERROR")
        snapshot["limit"]={"worker":"openrouter"}
        report={"verdict":"fail","findings":[{"kind":"regression","file":"x.py"}]}
        with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)) as review:
            intake.process_reliability(c,spec,record,snapshot,"b"*40)
        review.assert_called_once()
        c.hold_review.assert_called_once()
        c.followup.assert_not_called()
        c.roll_over.assert_not_called()

    def test_introduced_regression_dispatch_requires_current_terminal_scoped_direction(self):
        f={"kind":"regression","file":"x.py:8","detail":"Restore removed behavior",
           "criterion":"","criterion_text":"","base_evidence":"old behavior", "head_evidence":"new broken behavior"}
        for case in ("valid", "automatic", "stale", "unrelated", "unproven", "nonterminal", "exhausted", "wrong_agent"):
            with self.subTest(case=case):
                c,spec,record,snapshot,pr=self.reliability_fixture("FINISHED")
                c.plan={"max_corrections_per_assignment":3}
                entry=c.remote.load.return_value["id"]["runs"][0]
                entry["github_run_id"]=123
                c.remote.gh.side_effect=lambda path,*args: pr if path=="pulls/318" else {"behind_by":0}
                c.remote.changed_files.return_value=[{"filename":"x.py"}] if case!="unrelated" else [{"filename":"other.py"}]
                finding=dict(f, head_evidence="") if case=="unproven" else f
                fp=intake.finding_fingerprint(finding)
                report={"verdict":"fail","findings":[finding]}
                decision={"agent":"t3" if case!="wrong_agent" else "pasu","mode":"repair","run":"current",
                          "job":123,"published":"a"*40,"head":"a"*40,"contract":spec["contract_digest"],
                          "problems":[fp],"checkpoint":intake.checkpoint_identity(CHECK if case!="stale" else dict(CHECK,id=999))}
                if case!="automatic":record["agent_disposition"]=decision
                if case=="exhausted":record["repair_problems"]={fp:{"attempts":3}}
                with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)),patch.object(intake,"terminal_admitted",return_value=case!="nonterminal"),patch.object(intake,"ordinary_repair_exhausted",return_value=False):
                    intake.process_reliability(c,spec,record,snapshot,"a"*40)
                if case=="valid":
                    c.followup.assert_called_once()
                    self.assertTrue(c.followup.call_args.kwargs["repair"])
                    self.assertIn("Restore only behavior this PR broke",c.followup.call_args.args[4])
                    self.assertEqual(record["pending_scoped_proof"]["agent_disposition"],decision)
                else:
                    c.followup.assert_not_called()
                    if case=="exhausted": self.assertEqual(record["repair_problems"][fp]["attempts"],3)

    def test_introduced_regression_direction_retains_history_and_requires_exact_evidence(self):
        with tempfile.TemporaryDirectory() as d:
            state=Path(d);remote=Mock()
            spec=intake.spec_for(self.locks,363,"pasu/06-chat",362)
            pr=self.prs[363];head=pr["head"]["sha"]
            entry={"id":"run-x","base":head,"published":{"head":head},"github_run_id":123}
            remote.load.return_value={"id":{"expected_head":head,"runs":[entry],"pr":363}}
            remote.bound.return_value=pr
            remote.changed_files.return_value=[{"filename":"page.html"}]
            remote.gh.return_value={"object":{"sha":"a"*40}}
            f={"kind":"regression","file":"page.html:8","detail":"Restore closing tag", "criterion":"","criterion_text":"",
               "base_evidence":"section closed","head_evidence":"section not closed"}
            report={"verdict":"fail","findings":[f]}
            path=state/"controller.json"
            record={"agent_id":"id","pr":363}
            path.write_text(json.dumps({"tasks":{"pr-363":record}}))
            (state/"requests.json").write_text(json.dumps({"363":spec["contract_digest"]}))
            with patch.object(intake,"contracts",return_value=self.locks),patch.object(intake,"terminal_admitted",return_value=True),patch.object(intake,"ordinary_repair_exhausted",return_value=False),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)) as review:
                with self.assertRaises(ValueError):intake.request_disposition(state,"pasu",363,"rebuild",head,remote)
                remote.changed_files.return_value=[{"filename":"unrelated.html"}]
                with self.assertRaises(ValueError):intake.request_disposition(state,"pasu",363,"repair",head,remote)
                remote.changed_files.return_value=[{"filename":"page.html"}]
                result=intake.request_disposition(state,"pasu",363,"repair",head,remote)
                self.assertEqual(result["mode"],"repair")
                self.assertTrue(intake.request_disposition(state,"pasu",363,"repair",head,remote)["duplicate"])
                old=json.loads(path.read_text())["tasks"]["pr-363"]["agent_disposition"]
                review.return_value=(report,{"base":"a"*40},dict(CHECK,id=999))
                result=intake.request_disposition(state,"pasu",363,"repair",head,remote)
                self.assertFalse(result.get("duplicate",False))
                updated=json.loads(path.read_text())["tasks"]["pr-363"]
                self.assertEqual(updated["superseded_agent_dispositions"],[old])
                self.assertEqual(updated["agent_disposition"]["checkpoint"]["id"],999)
                updated.pop("agent_disposition")
                updated["repair_problems"]={intake.finding_fingerprint(f):{"attempts":3}}
                path.write_text(json.dumps({"tasks":{"pr-363":updated}}))
                with self.assertRaisesRegex(ValueError,"No remaining per-defect allowance"):
                    intake.request_disposition(state,"pasu",363,"repair",head,remote)

    def test_legacy_lifetime_halt_reassessed_only_after_locked_review(self):
        c,spec,record,snapshot,pr=self.reliability_fixture("FINISHED")
        record["halted"]=intake.OBSOLETE_RUN_CAP
        c.remote.changed_files.return_value=[]
        report={"verdict":"pass","findings":[]}
        with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)),patch.object(intake,"refresh_scoped_target",return_value=False):
            intake.process_reliability(c,spec,record,snapshot,"b"*40)
        self.assertNotIn("halted",record)
        self.assertEqual(record["recovered_halts"][0]["reason"],intake.OBSOLETE_RUN_CAP)

    def test_provider_limit_evidence_only_no_worker_dispatch(self):
        c,spec,record,snapshot,pr=self.reliability_fixture("ERROR")
        snapshot["limit"]={"worker":"openrouter"}
        c.remote.gh.side_effect=lambda path,*args: pr if path=="pulls/318" else {"behind_by":0}
        c.remote.changed_files.return_value=[]
        f={"kind":"acceptance","criterion":"A","file":"review-context.json","detail":"No source change is required"}
        report={"verdict":"fail","findings":[f]}
        with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)),patch.object(intake,"reconcile_evidence",return_value=False) as reconcile:
            intake.process_reliability(c,spec,record,snapshot,"a"*40)
        reconcile.assert_called_once()
        c.followup.assert_not_called()
        self.assertEqual(snapshot["status"],"ERROR")

    def test_definite_refused_merge_allows_fresh_locked_correction(self):
        c,spec,record,snapshot,pr=self.reliability_fixture("FINISHED")
        c.plan={"max_corrections_per_assignment":3}
        c.remote.gh.side_effect=lambda path,*args: pr if path=="pulls/318" else {"behind_by":0}
        c.remote.changed_files.return_value=[]
        intent={"head":"a"*40,"base":"b"*40,"time":"2026-12-22T01:00:00Z"}
        record["merge_intent"]=intent
        record["merge_blocked"]={"head":"a"*40,"last":"2026-12-22T01:00:01Z","attempts":1}
        f={"kind":"acceptance","criterion":"A","file":"x.py","detail":"Known defect"}
        report={"verdict":"fail","findings":[f]}
        with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)):
            intake.process_reliability(c,spec,record,snapshot,"a"*40)
        c.followup.assert_called_once()
        self.assertTrue(c.followup.call_args.kwargs["repair"])
        self.assertNotIn("merge_intent",record)
        self.assertEqual(record["refused_merge_intents"],[intent])
        self.assertFalse(intake.known_refused_merge({"merge_intent":dict(intent,result_sha="c"*40),"merge_blocked":record["merge_blocked"]}))

    def test_limit_after_verified_target_update_routes_fresh_defect(self):
        c,spec,record,snapshot,pr=self.reliability_fixture("ERROR")
        c.plan={"max_corrections_per_assignment":3}
        snapshot["limit"]={"worker":"openrouter"}
        agent=c.remote.load.return_value["id"]
        agent["runs"][0]["base"]="c"*40
        agent["runs"][0]["published"]["head"]="c"*40
        record["scoped_integrations"]=[["c"*40,"b"*40,"a"*40]]
        c.remote.gh.side_effect=lambda path,*args: pr if path=="pulls/318" else {"behind_by":0}
        c.remote.changed_files.return_value=[]
        f={"kind":"acceptance","criterion":"A","file":"x.py","detail":"Fresh locked defect"}
        report={"verdict":"fail","findings":[f]}
        with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)),patch.object(intake,"verify_interruption") as verify:
            intake.process_reliability(c,spec,record,snapshot,"a"*40)
        verify.assert_not_called()
        c.followup.assert_called_once()
        self.assertTrue(c.followup.call_args.kwargs["repair"])
        self.assertEqual(record["agent_status"],"ERROR")

    def test_provider_limit_partial_result_refreshes_stale_target_before_counted_pass(self):
        c,spec,record,snapshot,pr=self.reliability_fixture("ERROR")
        c.plan={"max_corrections_per_assignment":3}
        snapshot["limit"]={"worker":"openrouter"}
        c.remote.load.return_value["id"]["runs"][0]["base"]="c"*40
        c.remote.changed_files.return_value=[]
        f={"kind":"acceptance","criterion":"A","file":"x.py:13","detail":"Defect on old base"}
        report={"verdict":"fail","findings":[f]}
        with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)),patch.object(intake,"refresh_scoped_target",return_value=False) as refresh:
            intake.process_reliability(c,spec,record,snapshot,"b"*40)
        refresh.assert_called_once()
        c.followup.assert_not_called()

    def test_evidence_reconciliation_refuses_superseding_checkpoint(self):
        c,spec,record,snapshot,pr=self.reliability_fixture("FINISHED")
        protection={"required_status_checks":{"contexts":list(bc.REQUIRED)}}
        checks={k:{"status":"completed","conclusion":"success"} for k in bc.REQUIRED}
        checks["Codex checkpoint"]=dict(CHECK,id=456)
        c.remote.checks.return_value=checks
        intake.reconcile_evidence(c,spec,record,pr,"a"*40,{}, {}, CHECK,protection,True)
        self.assertIn("Await exact-head",record["waiting"])
        c.remote.gh.assert_not_called()
        c.remote.graphql.assert_not_called()

    def test_terminal_dirty_worktree_without_published_commit_is_recoverable(self):
        import io, zipfile
        head="a"*40
        entry={"id":"run-current","base":head,"published":{"head":head},"github_run_id":123}
        agent={"task":"pr-363","branch":"pasu/06-chat"}
        record={"agent_id":"id"}
        result=dict(agent,agent_id="id",run_id="run-current",head=head,base=head,
                    claude_outcome="failure",uncommitted=True)
        run={"id":123,"path":".github/workflows/lane-agent.yml","event":"workflow_dispatch",
             "head_branch":"main","run_attempt":1,"display_title":"Lane run-current","status":"completed","conclusion":"failure"}
        job={"id":456,"run_id":123,"name":"Lane agent","runner_name":"lawlab-togavsu-4","conclusion":"failure",
             "steps":[{"name":"Run assignment","started_at":"2026-12-22T01:00:00Z","completed_at":"2026-12-22T01:00:10Z"}]}
        log=b"2026-12-22T01:00:05Z Error: Compaction summary reached the output token limit\n2026-12-22T01:00:06Z ##[error]Process completed with exit code 1.\n"
        def artifact(bundle):
            out=io.BytesIO()
            with zipfile.ZipFile(out,"w") as z:
                z.writestr("lane-result.json",json.dumps(result))
                if bundle:z.writestr("lane.bundle","unexpected")
            return out.getvalue()
        remote=Mock()
        replies={"actions/runs/123":run,"actions/runs/123/artifacts":{"artifacts":[{"name":"lane-run-current","id":789,"expired":False,"size_in_bytes":100}]},
            "actions/artifacts/789/zip":artifact(False),"actions/runs/123/jobs":{"jobs":[job]},"actions/jobs/456/logs":log}
        remote.gh.side_effect=lambda path,**kwargs: replies[path]
        c=Mock(remote=remote)
        with patch.object(intake.sqlite3,"connect") as connect:
            connect.return_value.__enter__.return_value.execute.return_value.fetchone.return_value=("123",)
            receipt=intake.verify_interruption(c,record,agent,entry,head)
            self.assertTrue(receipt["discarded_uncommitted"])
            replies["actions/artifacts/789/zip"]=artifact(True)
            self.assertIsNone(intake.verify_interruption(c,record,agent,entry,head))

    def test_full_line_column_span_does_not_misidentify_overlap(self):
        original={"kind":"acceptance","criterion":"A","file":"internal/api.go:21:5-23:8","detail":"Missing validation"}
        duplicate=dict(original,file="internal/api.go:22",detail="Validation absent")
        other=dict(original,file="internal/api.go:50:3-51:8",detail="Different finding")
        self.assertEqual(intake.finding_span(original),(21,23))
        self.assertEqual(intake.finding_span(other),(50,51))
        record={"repair_problems":{intake.finding_fingerprint(original):{"attempts":3}}}
        result=intake.identified_findings(record,[original,duplicate,other])
        self.assertEqual(result,[original,other])

    def test_acknowledged_recovery_binds_only_actual_dispatched_subset(self):
        c=object.__new__(intake.ScopedController)
        record={"pending_scoped_proof":{"mode":"interruption","problems":["A","B"],"dispatched_problems":["A"]}}
        with patch.object(bc.Controller,"acknowledge") as ack:
            c.acknowledge(record,"new-run")
        self.assertEqual(record["scoped_attempts"]["new-run"],["A"])
        ack.assert_called_once()

    def test_verified_no_commit_interruption_can_reconcile_evidence_without_worker(self):
        c,spec,record,snapshot,pr=self.reliability_fixture("ERROR")
        record["halted"]=intake.INTERRUPTED
        c.remote.gh.side_effect=lambda path,*args: pr if path=="pulls/318" else {"behind_by":0}
        c.remote.changed_files.return_value=[]
        f={"kind":"acceptance","criterion":"A","file":"review-context.json","detail":"No source change is required"}
        report={"verdict":"fail","findings":[f]}
        receipt={"run":"current","head":"a"*40,"cause":"OpenCode compaction output limit"}
        with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)),patch.object(intake,"verify_interruption",return_value=receipt),patch.object(intake,"reconcile_evidence",return_value=False) as reconcile:
            intake.process_reliability(c,spec,record,snapshot,"a"*40)
        reconcile.assert_called_once()
        c.followup.assert_not_called()
        self.assertEqual(snapshot["status"],"ERROR")
        self.assertNotIn("halted",record)

    def test_scoped_render1_runner_requires_exact_id_without_global_expansion(self):
        job={"runner_name":"render-1-codex-6","runner_id":46}
        self.assertFalse(bc.Remote().checkpoint_runner_allowed(job))
        with tempfile.TemporaryDirectory() as d:
            remote=intake.ScopedRemote(Path(d),Path(d),worker="openrouter",shares={"openrouter":1},
                models={"openrouter":["synthetic-model"]},free_first=True)
            self.assertTrue(remote.checkpoint_runner_allowed(job))
            self.assertFalse(remote.checkpoint_runner_allowed(dict(job,runner_id=21)))
            self.assertFalse(remote.checkpoint_runner_allowed(dict(job,runner_name="untrusted")))

    def test_parallel_request_requires_exact_preceding_release_and_integration_waits(self):
        with tempfile.TemporaryDirectory() as d:
            state=Path(d)
            p=self.prs[362]
            p.update(merged=True,state="closed",merge_commit_sha="f"*40)
            rec={"head":p["head"]["sha"],"merge_sha":p["merge_commit_sha"]}
            (state/"controller.json").write_text(json.dumps({"tasks":{"pr-362":{"completed":rec}}}))
            with self.assertRaises(ValueError):
                intake.request_number(state,"pasu",364,self.remote)
            intake.request_number(state,"pasu",363,self.remote)
            intake.request_number(state,"pasu",364,self.remote)
            intake.request_number(state,"pasu",365,self.remote)
            with self.assertRaises(ValueError):
                intake.request_number(state,"pasu",366,self.remote)
            self.assertEqual(set(json.loads((state/"requests.json").read_text())),{"363","364","365"})
            c=object.__new__(intake.ScopedController)
            c.base="build/pasu"
            c.tasks={"pr-362":{"completed":rec},"pr-363":{"submitted":True}}
            c.plan={"tasks":[intake.spec_for(self.locks,n,branch,prev) for n,branch,prev in
                            [(362,"pasu/05-inference",None),(363,"pasu/06-chat",362),(364,"pasu/07-bot-runtime",363),(365,"pasu/08-assistant-ui",364)]]}
            c.save=Mock()
            spec=intake.spec_for(self.locks,364,"pasu/07-bot-runtime",363)
            self.assertTrue(c.launch_dependencies_ready(spec))
            self.assertIn("independent portions",c.existing_pr_prompt(spec,"assignment"))
            with patch.object(intake,"process_reliability") as process:
                row={"agent_id":"transferred"}
                c.remote=Mock()
                c.remote.load.return_value={"transferred":{"pr":364,"worker":"openrouter",
                    "contract_digest":spec["contract_digest"],"owner_transfer":{"to":"t3","contract":spec["contract_digest"]}}}
                self.assertFalse(c.process(spec,row,{"status":"FINISHED"},"a"*40))
                process.assert_not_called()
                self.assertIn("predecessor merge",row["waiting"])
                # A later completed record cannot substitute for the earlier
                # open PR, even if it was independently merged.
                c.tasks["pr-364"]={"completed":{"head":"b"*40,"merge_sha":"c"*40}}
                later=c.plan["tasks"][-1]
                self.assertFalse(c.process(later,{},{"status":"FINISHED"},"a"*40))
                process.assert_not_called()
            self.prs[364].update(merged=True,state="closed",merge_commit_sha="e"*40)
            with self.assertRaises(ValueError):intake.request_number(state,"pasu",365,self.remote)

    def test_two_local_runs_pin_distinct_models_and_wait_for_slot(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d);state=root/".build-state-scoped-pasu";state.mkdir()
            remote=Mock(shared_dir=root,registry_path=state/"lane-agents.json")
            first={"pr":363,"worker":"local","model":intake.LOCAL_MODELS[0],"runs":[{"id":"run-a"}]}
            second={"pr":365,"worker":"local","model":",".join(intake.LOCAL_MODELS),"runs":[]}
            registry={"first":first,"second":second}
            with patch.object(bc.ActionsRemote,"dispatch_on",return_value="run-b"):
                self.assertEqual(intake.dispatch_scoped_on(remote,registry,"second","work","a"*40),"run-b")
            self.assertEqual(second["model"],intake.LOCAL_MODELS[1])
            second["runs"]=[{"id":"run-b"}]
            self.assertIsNone(intake.available_local_model(remote,registry,"third"))
            first["runs"][0]["lost"]="lookup timed out"
            self.assertIsNone(intake.available_local_model(remote,registry,"third"))
            first["runs"][0]["published"]={"head":"a"*40}
            self.assertEqual(intake.available_local_model(remote,registry,"third"),intake.LOCAL_MODELS[0])
            first["runs"][0].pop("published")
            first["model"]=",".join(intake.LOCAL_MODELS)
            self.assertIsNone(intake.available_local_model(remote,registry,"third"))

    def test_agent_disposition_exact_head_scope_and_budget(self):
        with tempfile.TemporaryDirectory() as d:
            state=Path(d);remote=Mock()
            spec=intake.spec_for(self.locks,313,"claude/staff-full-access",318)
            head=self.prs[313]["head"]["sha"]
            pr=self.prs[313]
            entry={"id":"run-x","base":head,"published":{"head":head},"github_run_id":123}
            agent={"expected_head":head,"runs":[entry],"pr":313}
            remote.load.return_value={"id":agent}
            remote.bound.return_value=pr
            remote.changed_files.return_value=[]
            remote.gh.return_value={"object":{"sha":"a"*40}}
            f={"kind":"scope","file":"public.go:4","detail":"Remove extra logic"}
            report={"verdict":"fail","findings":[f]}
            record={"agent_id":"id","pr":313,"halted":intake.RECOVERY_EXHAUSTED}
            path=state/"controller.json"
            def save():path.write_text(json.dumps({"tasks":{"pr-313":record}}))
            save()
            (state/"requests.json").write_text(json.dumps({"313":spec["contract_digest"]}))
            with patch.object(intake,"contracts",return_value=self.locks),patch.object(intake,"terminal_admitted",return_value=True) as terminal,patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)):
                for number,mode,h in [(364,"rebuild",head),(313,"rebuild","b"*40),(313,"repair",head)]:
                    with self.assertRaises(ValueError):intake.request_disposition(state,"t3",number,mode,h,remote)
                terminal.return_value=False
                with self.assertRaises(ValueError):intake.request_disposition(state,"t3",313,"rebuild",head,remote)
                terminal.return_value=True
                # The review may complete before the controller records its
                # halt. Durable same-cause receipts still refuse a repair.
                record.pop("halted")
                record["worker_recovery_receipts"]=[{"run":"prior-"+str(i),"cause":"credential-shaped content refused"} for i in range(3)]
                save()
                with patch.object(intake,"verify_interruption",return_value={"cause":"credential-shaped content refused"}):
                    with self.assertRaisesRegex(ValueError,"Identical recovery exhausted"):
                        intake.request_disposition(state,"t3",313,"repair",head,remote)
                record["halted"]=intake.RECOVERY_EXHAUSTED
                save()
                result=intake.request_disposition(state,"t3",313,"rebuild",head,remote)
                self.assertEqual(result["mode"],"rebuild")
                queued=json.loads(path.read_text())["tasks"]["pr-313"]
                self.assertEqual(queued["halted"],intake.RECOVERY_EXHAUSTED)
                self.assertEqual(queued["agent_disposition"]["run"],entry["id"])
                self.assertTrue(intake.request_disposition(state,"t3",313,"rebuild",head,remote)["duplicate"])
                # A prior installed controller may have persisted an unmatched
                # recovery halt. Both fresh strategies remain exactly scoped.
                record["worker_recovery_receipts"]=[]
                for reason in intake.UNMATCHED_RECOVERY_HALTS:
                    for mode in ("repair","rebuild"):
                        record["halted"]=reason
                        save()
                        self.assertEqual(intake.request_disposition(state,"t3",313,mode,head,remote)["mode"],mode)
                record["repair_problems"]={intake.finding_fingerprint(f):{"attempts":3}}
                save()
                with self.assertRaises(ValueError):intake.request_disposition(state,"t3",313,"rebuild",head,remote)

    def test_verified_committed_partial_routes_counted_not_rollover(self):
        c,spec,record,snapshot,pr=self.reliability_fixture("ERROR")
        c.plan={"max_corrections_per_assignment":3}
        record["halted"]=intake.INTERRUPTED
        agent=c.remote.load.return_value["id"]
        agent["worker"]="local"
        entry=agent["runs"][0]
        entry["base"]="c"*40
        c.remote.gh.side_effect=lambda path,*args: pr if path=="pulls/318" else {"behind_by":0}
        f={"kind":"scope","file":"x.py:9","detail":"Remove unauthorized change"}
        report={"verdict":"fail","findings":[f]}
        receipt={"run":"current","head":"a"*40,"base":"c"*40,"cause":"OpenCode compaction output limit","committed_partial":True}
        with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)),patch.object(intake,"verify_interruption",return_value=receipt) as verify:
            intake.process_reliability(c,spec,record,snapshot,"a"*40)
        self.assertTrue(verify.call_args.kwargs["committed"])
        self.assertTrue(c.followup.call_args.kwargs["repair"])
        self.assertNotIn("halted",record)
        self.assertEqual(record["verified_partial_results"]["current"],receipt)

    def test_directed_rebuild_retains_worker_recovery_and_counts_current_defect(self):
        c,spec,record,snapshot,pr=self.reliability_fixture("ERROR")
        c.plan={"max_corrections_per_assignment":3}
        record["halted"]=intake.RECOVERY_EXHAUSTED
        record["worker_recovery_receipts"]=[{"run":"prior-"+str(i),"cause":"credential-shaped content refused"} for i in range(3)]
        agent=c.remote.load.return_value["id"]
        agent["runs"][0]["github_run_id"]=123
        c.remote.gh.side_effect=lambda path,*args: pr if path=="pulls/318" else {"behind_by":0}
        f={"kind":"scope","file":"x.py:9","detail":"Remove unauthorized change"}
        report={"verdict":"fail","findings":[f]}
        decision={"mode":"rebuild","run":"current","job":123,"published":"a"*40,"head":"a"*40,"contract":spec["contract_digest"],"problems":[intake.finding_fingerprint(f)]}
        record["agent_disposition"]=decision
        receipt={"run":"current","head":"a"*40,"cause":"credential-shaped content refused"}
        with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)),patch.object(intake,"terminal_admitted",return_value=True),patch.object(intake,"verify_interruption",return_value=receipt):
            intake.process_reliability(c,spec,record,snapshot,"a"*40)
        self.assertTrue(c.followup.call_args.kwargs["repair"])
        self.assertIn("Rebuild this SAME PR",c.followup.call_args.args[4])
        self.assertEqual(len(record["worker_recovery_receipts"]),3)
        self.assertEqual(record["pending_scoped_proof"]["agent_disposition"],decision)

    def test_clean_target_refresh_supersedes_old_exact_head_direction(self):
        c,spec,record,snapshot,pr=self.reliability_fixture("ERROR")
        c.plan={"max_corrections_per_assignment":3}
        record["halted"]=intake.RECOVERY_EXHAUSTED
        entry=c.remote.load.return_value["id"]["runs"][0]
        entry.update(base="c"*40,published={"head":"c"*40},github_run_id=123)
        record["scoped_integrations"]=[["c"*40,"b"*40,"a"*40]]
        decision={"mode":"rebuild","run":"current","job":123,"published":"c"*40,
                  "head":"c"*40,"contract":spec["contract_digest"],"problems":["prior"]}
        record["agent_disposition"]=decision
        self.assertFalse(intake.valid_disposition(record,entry,"a"*40))
        with patch.object(bc,"validate_snapshot"),patch.object(intake,"current_review") as review:
            intake.process_reliability(c,spec,record,snapshot,"a"*40)
        self.assertNotIn("agent_disposition",record)
        self.assertEqual(record["superseded_agent_dispositions"],[decision])
        self.assertEqual(record["halted"],intake.RECOVERY_EXHAUSTED)
        c.followup.assert_not_called()
        review.assert_not_called()

    def test_pasu_command_cannot_select_t3_queue(self):
        with patch.object(intake,"agent_disposition_command",return_value={"queued":363}) as action:
            self.assertEqual(intake.pasu_disposition(363,"repair","a"*40),{"queued":363})
            action.assert_called_once_with("pasu",363,"repair","a"*40)
            with patch.object(intake.sys,"argv",["scoped_pr_intake.py","t3","disposition","313","rebuild","a"*40]):
                with self.assertRaises(SystemExit):
                    intake.main()
            action.assert_called_once()

    def test_recovery_waits_for_current_target_then_preserves_rebuild(self):
        for number,limit in ((364,True),(364,False),(313,True),(313,False)):
            with self.subTest(number=number,limit=limit):
                c,_,record,snapshot,pr=self.reliability_fixture("ERROR")
                c.base=self.prs[number]["base"]["ref"]
                spec=intake.spec_for(self.locks,number,self.prs[number]["head"]["ref"],363 if number==364 else 318)
                pr.update(self.prs[number])
                pr.update(head=dict(pr["head"],sha="a"*40),draft=False)
                c.remote.gh.side_effect=lambda path,*args: pr if path=="pulls/"+str(number) else {"behind_by":1}
                f={"kind":"acceptance","criterion":"A","file":"x.py","detail":"Known defect"}
                report={"verdict":"fail","findings":[f]}
                agent=c.remote.load.return_value["id"]
                entry=agent["runs"][0]
                entry["github_run_id"]=123
                if limit:snapshot["limit"]={"worker":"local" if number==364 else "openrouter"}
                record["scoped_rebuild_targets"]={"current":"c"*40}
                receipt={"run":"current","head":"a"*40,"job":123,"artifact":456,
                         "discarded_uncommitted":True,"cause":"OpenCode compaction output limit"}
                with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)),patch.object(intake,"verify_interruption",return_value=receipt):
                    intake.process_reliability(c,spec,record,snapshot,"b"*40)
                c.followup.assert_not_called()
                self.assertEqual(record["updated_for"],["a"*40,"b"*40])
                # A verified prior recovery was already queued but never
                # delivered (e.g. all workers unavailable). Keep its count.
                problems=record["scoped_attempts"]["current"]
                cause="provider usage limit" if limit else receipt["cause"]
                prior={"run":"current","head":"a"*40,"cause":cause,"problems":problems,
                       "dispatched_problems":problems,"time":"2026-12-22T00:00:00Z"}
                record["worker_recovery_receipts"]=[prior]
                # The clean integration has been independently verified and
                # the branch now contains the merged predecessor. Old review
                # must not authorize work on the refreshed head.
                pr["head"]["sha"]="d"*40
                pr["base"]["sha"]="b"*40
                agent["expected_head"]="d"*40
                record["scoped_integrations"]=[["a"*40,"b"*40,"d"*40]]
                c.remote.gh.side_effect=lambda path,*args: pr if path=="pulls/"+str(number) else {"behind_by":0}
                with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)),patch.object(intake,"refresh_review_context") as refresh:
                    intake.process_reliability(c,spec,record,snapshot,"b"*40)
                c.followup.assert_not_called()
                refresh.assert_called_once()
                # Same finding, fresh exact integrated review: preserve
                # the original correction and rebuild strategy, no new pass.
                with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"b"*40},CHECK)),patch.object(intake,"verify_interruption",return_value=None):
                    intake.process_reliability(c,spec,record,snapshot,"b"*40)
                self.assertFalse(c.followup.call_args.kwargs["repair"])
                self.assertEqual(intake.PARALLEL_RESTRICTION in c.followup.call_args.args[4],number==364)
                self.assertIn("Rebuild this SAME PR from trusted target "+"b"*40,c.followup.call_args.args[4])
                proof=record["pending_scoped_proof"]
                self.assertEqual(proof["rebuild_target"],"b"*40)
                self.assertEqual(proof["integrated_from"],"a"*40)
                self.assertEqual(proof["reviewed_base"],"b"*40)
                self.assertEqual(proof["mode"],"limit" if limit else "interruption")
                self.assertEqual(len(record["worker_recovery_receipts"]),1)
                self.assertEqual(prior["head"],"a"*40)
                self.assertEqual(prior["integrated_authorizations"][0]["head"],"d"*40)
                self.assertEqual(prior["integrated_authorizations"][0]["from_head"],"a"*40)
                self.assertTrue(intake.bounded_recovery(record,prior["integrated_authorizations"][0],integrated=True))
                self.assertEqual(len(prior["integrated_authorizations"]),1)
                record["delivered"]=["rollover:current"]
                self.assertFalse(intake.bounded_recovery(record,prior["integrated_authorizations"][0],integrated=True))
                controller=object.__new__(intake.ScopedController)
                with patch.object(bc.Controller,"acknowledge"):
                    controller.acknowledge(record,"next")
                self.assertEqual(record["scoped_rebuild_targets"]["next"],"b"*40)

    def test_ordinary_direction_cannot_race_terminal_failure_bound(self):
        for limit in (True,False):
            with self.subTest(limit=limit):
                c,spec,record,snapshot,pr=self.reliability_fixture("ERROR")
                entry=c.remote.load.return_value["id"]["runs"][0]
                entry["github_run_id"]=123
                entry["limit_marked"]=limit
                cause="provider usage limit" if limit else "credential-shaped content refused"
                record["worker_recovery_receipts"]=[{"run":"prior-"+str(i),"cause":cause} for i in range(3)]
                if limit:snapshot["limit"]={"worker":"openrouter"}
                record["agent_disposition"]={"mode":"repair","run":"current","job":123,"head":"a"*40,
                    "published":"a"*40,"contract":spec["contract_digest"],"problems":["x"]}
                report={"verdict":"fail","findings":[{"kind":"acceptance","criterion":"A","file":"x.py","detail":"Known defect"}]}
                with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)),patch.object(intake,"verify_interruption",return_value={"cause":cause}):
                    intake.process_reliability(c,spec,record,snapshot,"a"*40)
                c.followup.assert_not_called()
                c.halt.assert_called_once_with(spec["id"],record,intake.RECOVERY_EXHAUSTED)
                self.assertNotIn("agent_disposition",record)

    def test_directed_no_commit_repair_records_same_cause_recovery(self):
        for limit in (True,False):
            with self.subTest(limit=limit):
                c,spec,record,snapshot,pr=self.reliability_fixture("ERROR")
                entry=c.remote.load.return_value["id"]["runs"][0]
                entry.update(github_run_id=123,limit_marked=limit)
                c.remote.gh.side_effect=lambda path,*args: pr if path=="pulls/318" else {"behind_by":0}
                cause="provider usage limit" if limit else "credential-shaped content refused"
                record["worker_recovery_receipts"]=[{"run":"prior-"+str(i),"cause":cause} for i in range(2)]
                if limit:snapshot["limit"]={"worker":"openrouter"}
                f={"kind":"acceptance","criterion":"A","file":"x.py","detail":"Known defect"}
                keys=[intake.finding_fingerprint(f)]
                decision={"mode":"repair","run":"current","job":123,"head":"a"*40,
                    "published":"a"*40,"contract":spec["contract_digest"],"problems":keys}
                record["agent_disposition"]=decision
                record["scoped_rebuild_targets"]={"current":"b"*40}
                report={"verdict":"fail","findings":[f]}
                receipt={"run":"current","head":"a"*40,"cause":cause}
                with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)),patch.object(intake,"terminal_admitted",return_value=True),patch.object(intake,"verify_interruption",return_value=receipt):
                    intake.process_reliability(c,spec,record,snapshot,"a"*40)
                self.assertFalse(c.followup.call_args.kwargs["repair"])
                self.assertEqual(len(record["worker_recovery_receipts"]),3)
                self.assertEqual(record["worker_recovery_receipts"][-1]["cause"],cause)
                self.assertEqual(record["pending_scoped_proof"]["agent_disposition"],decision)
                self.assertNotIn("rebuild_target",record["pending_scoped_proof"])
                self.assertIn("targeted correction",c.followup.call_args.args[4])
                self.assertNotIn("Rebuild this SAME PR",c.followup.call_args.args[4])
                self.assertTrue(intake.bounded_recovery(record,record["worker_recovery_receipts"][-1]))
                controller=object.__new__(intake.ScopedController)
                with patch.object(bc.Controller,"acknowledge"):
                    controller.acknowledge(record,"new-run")
                self.assertNotIn("agent_disposition",record)
                self.assertEqual(record["scoped_rebuild_targets"],{"current":"b"*40})
                self.assertEqual(record["agent_dispositions"][0]["mode"],"repair")
                self.assertFalse(intake.bounded_recovery(record,dict(record["worker_recovery_receipts"][-1],run="new-run")))

    def test_t3_ordinary_recovery_survives_superseded_direction(self):
        for limit in (True,False):
            with self.subTest(limit=limit):
                c,spec,record,snapshot,pr=self.reliability_fixture("ERROR")
                agent=c.remote.load.return_value["id"]
                entry=agent["runs"][0]
                entry.update(github_run_id=123,limit_marked=limit)
                if limit:snapshot["limit"]={"worker":"openrouter"}
                f={"kind":"acceptance","criterion":"A","file":"x.py","detail":"Known defect"}
                keys=[intake.finding_fingerprint(f)]
                decision={"mode":"repair","run":"current","job":123,"head":"a"*40,
                    "published":"a"*40,"contract":spec["contract_digest"],"problems":keys}
                record["agent_disposition"]=decision
                report={"verdict":"fail","findings":[f]}
                receipt={"run":"current","head":"a"*40,"job":123,"artifact":456,
                         "discarded_uncommitted":True,"cause":"credential-shaped content refused"}
                with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)),patch.object(intake,"terminal_admitted",return_value=True),patch.object(intake,"verify_interruption",return_value=receipt):
                    intake.process_reliability(c,spec,record,snapshot,"b"*40)
                c.followup.assert_not_called()
                self.assertIn("current",record["scoped_target_recoveries"])
                self.assertEqual(record["updated_for"],["a"*40,"b"*40])
                pr["head"]["sha"]="d"*40
                pr["base"]["sha"]="b"*40
                agent["expected_head"]="d"*40
                record["scoped_integrations"]=[["a"*40,"b"*40,"d"*40]]
                c.remote.gh.side_effect=lambda path,*args: pr if path=="pulls/318" else {"behind_by":0}
                with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"b"*40},CHECK)),patch.object(intake,"verify_interruption",return_value=None):
                    intake.process_reliability(c,spec,record,snapshot,"b"*40)
                    self.assertNotIn("agent_disposition",record)
                    c.followup.assert_not_called()
                    intake.process_reliability(c,spec,record,snapshot,"b"*40)
                self.assertFalse(c.followup.call_args.kwargs["repair"])
                self.assertEqual(len(record["worker_recovery_receipts"]),1)
                self.assertEqual(record["pending_scoped_proof"]["integrated_from"],"a"*40)
                self.assertNotIn("agent_disposition",record["pending_scoped_proof"])

    def test_direction_for_distinct_defect_is_counted_not_recovery(self):
        for limit,integrated in ((True,True),(True,False),(False,True),(False,False)):
            with self.subTest(limit=limit,integrated=integrated):
                c,spec,record,snapshot,pr=self.reliability_fixture("ERROR")
                c.plan={"max_corrections_per_assignment":3}
                agent=c.remote.load.return_value["id"]
                entry=agent["runs"][0]
                published=("c" if integrated else "a")*40
                entry.update(base=published,published={"head":published},github_run_id=123,limit_marked=limit)
                if integrated:record["scoped_integrations"]=[["c"*40,"b"*40,"a"*40]]
                record["scoped_target_recoveries"]=["current"]
                record["scoped_attempts"]={"current":["old-defect"]}
                prior={"run":"older","cause":"provider usage limit" if limit else "credential-shaped content refused"}
                record["worker_recovery_receipts"]=[prior]
                if limit:snapshot["limit"]={"worker":"openrouter"}
                receipt={"run":"current","head":published,"job":123,"artifact":456,
                         "cause":"credential-shaped content refused","discarded_uncommitted":True}
                if not limit and integrated:record["verified_interrupted_results"]={"current":receipt}
                c.remote.gh.side_effect=lambda path,*args: pr if path=="pulls/318" else {"behind_by":0}
                f={"kind":"acceptance","criterion":"A","file":"new.py","detail":"Distinct fresh locked defect"}
                key=intake.finding_fingerprint(f)
                decision={"mode":"repair","run":"current","job":123,"head":"a"*40,
                    "published":published,"contract":spec["contract_digest"],"problems":[key]}
                record["agent_disposition"]=decision
                report={"verdict":"fail","findings":[f]}
                with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)),patch.object(intake,"terminal_admitted",return_value=True),patch.object(intake,"verify_interruption",return_value=receipt if not limit and not integrated else None):
                    intake.process_reliability(c,spec,record,snapshot,"a"*40)
                self.assertTrue(c.followup.call_args.kwargs["repair"])
                self.assertEqual(record["pending_scoped_proof"]["problems"],[key])
                self.assertEqual(record["pending_scoped_proof"]["agent_disposition"],decision)
                self.assertEqual(record["worker_recovery_receipts"],[prior])
                self.assertEqual(record["scoped_attempts"]["current"],["old-defect"])
                controller=object.__new__(intake.ScopedController)
                with patch.object(bc.Controller,"acknowledge"):
                    controller.acknowledge(record,"new-run")
                self.assertNotIn("agent_disposition",record)
                self.assertEqual(record["scoped_attempts"]["new-run"],[key])

    def test_same_head_superseded_repair_direction_does_not_block_new_direction(self):
        c,spec,record,snapshot,pr=self.reliability_fixture("ERROR")
        agent=c.remote.load.return_value["id"]
        entry=agent["runs"][0]
        entry.update(github_run_id=123,limit_marked=True)
        snapshot["limit"]={"worker":"openrouter"}
        record["scoped_attempts"]={"current":["old-defect"]}
        decision={"mode":"repair","run":"current","job":123,"head":"a"*40,
            "published":"a"*40,"contract":spec["contract_digest"],"problems":["old-defect"]}
        record["agent_disposition"]=decision
        report={"verdict":"fail","findings":[{"kind":"acceptance","criterion":"A","file":"new.py","detail":"Distinct fresh locked defect"}]}
        with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)),patch.object(intake,"terminal_admitted",return_value=True):
            intake.process_reliability(c,spec,record,snapshot,"a"*40)
        c.followup.assert_not_called()
        c.halt.assert_not_called()
        self.assertEqual(record["superseded_agent_dispositions"],[decision])
        self.assertNotIn("agent_disposition",record)
        self.assertEqual(record["scoped_attempts"]["current"],["old-defect"])

    def test_unmatched_automatic_tick_preserves_future_exact_repair(self):
        for limit,legacy in ((True,False),(True,True),(False,False),(False,True)):
            with self.subTest(limit=limit,legacy=legacy):
                c,spec,record,snapshot,pr=self.reliability_fixture("ERROR")
                c.plan={"max_corrections_per_assignment":3}
                agent=c.remote.load.return_value["id"]
                entry=agent["runs"][0]
                entry.update(github_run_id=123,limit_marked=limit)
                if limit:snapshot["limit"]={"worker":"openrouter"}
                record["scoped_attempts"]={"current":["old-defect"]}
                if legacy:
                    record["halted"]=intake.UNMATCHED_RECOVERY_HALTS[0 if limit else 1]
                f={"kind":"acceptance","criterion":"A","file":"new.py","detail":"Distinct fresh locked defect"}
                key=intake.finding_fingerprint(f)
                report={"verdict":"fail","findings":[f]}
                receipt={"run":"current","head":"a"*40,"job":123,"artifact":456,
                         "cause":"credential-shaped content refused","discarded_uncommitted":True}
                c.remote.gh.side_effect=lambda path,*args: pr if path=="pulls/318" else {"behind_by":0}
                with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)),patch.object(intake,"terminal_admitted",return_value=True),patch.object(intake,"verify_interruption",return_value=receipt):
                    intake.process_reliability(c,spec,record,snapshot,"a"*40)
                    c.followup.assert_not_called()
                    c.halt.assert_not_called()
                    self.assertIn("await fresh locked disposition",record["waiting"])
                    decision={"mode":"repair","run":"current","job":123,"head":"a"*40,
                        "published":"a"*40,"contract":spec["contract_digest"],"problems":[key]}
                    record["agent_disposition"]=decision
                    intake.process_reliability(c,spec,record,snapshot,"a"*40)
                self.assertTrue(c.followup.call_args.kwargs["repair"])
                self.assertEqual(record["pending_scoped_proof"]["agent_disposition"],decision)
                self.assertNotIn("halted",record)
                self.assertEqual(record["scoped_attempts"]["current"],["old-defect"])

    def test_pending_rebuild_target_refresh_retains_original_recovery_and_bound(self):
        for limit,exhausted in ((False,False),(True,False),(True,True)):
            with self.subTest(limit=limit,exhausted=exhausted):
                c,spec,record,snapshot,pr=self.reliability_fixture("ERROR")
                agent=c.remote.load.return_value["id"]
                entry=agent["runs"][0]
                entry.update(github_run_id=123,limit_marked=limit)
                if limit:snapshot["limit"]={"worker":"openrouter"}
                f={"kind":"acceptance","criterion":"A","file":"x.py","detail":"Known defect"}
                keys=[intake.finding_fingerprint(f)]
                decision={"mode":"rebuild","run":"current","job":123,"head":"a"*40,
                    "published":"a"*40,"contract":spec["contract_digest"],"problems":keys}
                record["agent_disposition"]=decision
                cause="provider usage limit" if limit else "credential-shaped content refused"
                prior=[{"run":"prior-"+str(i),"cause":cause} for i in range(3 if exhausted else 0)]
                record["worker_recovery_receipts"]=prior.copy()
                report={"verdict":"fail","findings":[f]}
                receipt={"run":"current","head":"a"*40,"job":123,"artifact":456,
                         "discarded_uncommitted":True,"cause":cause}
                with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)),patch.object(intake,"terminal_admitted",return_value=True),patch.object(intake,"verify_interruption",return_value=receipt):
                    intake.process_reliability(c,spec,record,snapshot,"b"*40)
                c.followup.assert_not_called()
                self.assertIn("current",record["scoped_target_recoveries"])
                self.assertEqual(record["scoped_attempts"]["current"],keys)
                if not limit:self.assertEqual(record["verified_interrupted_results"]["current"],receipt)
                self.assertEqual(record["updated_for"],["a"*40,"b"*40])
                pr["head"]["sha"]="d"*40
                pr["base"]["sha"]="b"*40
                agent["expected_head"]="d"*40
                record["scoped_integrations"]=[["a"*40,"b"*40,"d"*40]]
                c.remote.gh.side_effect=lambda path,*args: pr if path=="pulls/318" else {"behind_by":0}
                with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"b"*40},CHECK)),patch.object(intake,"terminal_admitted",return_value=True),patch.object(intake,"verify_interruption",return_value=None):
                    intake.process_reliability(c,spec,record,snapshot,"b"*40)
                    self.assertNotIn("agent_disposition",record)
                    self.assertEqual(record["superseded_agent_dispositions"],[decision])
                    c.followup.assert_not_called()
                    if not exhausted:
                        record["agent_disposition"]=dict(decision,mode="repair",head="d"*40)
                    intake.process_reliability(c,spec,record,snapshot,"b"*40)
                if exhausted:
                    c.followup.assert_not_called()
                    c.halt.assert_called_once_with(spec["id"],record,intake.RECOVERY_EXHAUSTED)
                    self.assertEqual(record["worker_recovery_receipts"],prior)
                else:
                    self.assertFalse(c.followup.call_args.kwargs["repair"])
                    self.assertEqual(record["pending_scoped_proof"]["integrated_from"],"a"*40)
                    self.assertEqual(record["pending_scoped_proof"]["agent_disposition"]["mode"],"repair")
                    self.assertEqual(len(record["worker_recovery_receipts"]),1)

    def test_t3_directed_credential_refusal_committed_partial(self):
        for mode in ("repair","rebuild"):
            with self.subTest(mode=mode):
                c,spec,record,snapshot,pr=self.reliability_fixture("ERROR")
                c.plan={"max_corrections_per_assignment":3}
                agent=c.remote.load.return_value["id"]
                agent["worker"]="openrouter"
                entry=agent["runs"][0]
                entry.update(base="c"*40,github_run_id=123)
                c.remote.gh.side_effect=lambda path,*args: pr if path=="pulls/318" else {"behind_by":0}
                f={"kind":"scope","file":"x.py:9","detail":"Remove unauthorized change"}
                report={"verdict":"fail","findings":[f]}
                decision={"mode":mode,"run":"current","job":123,"head":"a"*40,
                    "published":"a"*40,"contract":spec["contract_digest"],"problems":[intake.finding_fingerprint(f)]}
                record["agent_disposition"]=decision
                receipt={"run":"current","head":"a"*40,"base":"c"*40,"cause":"credential-shaped content refused","committed_partial":True}
                with patch.object(bc,"validate_snapshot"),patch.object(intake,"protection_enforces_checkpoints",return_value=True),patch.object(intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)),patch.object(intake,"terminal_admitted",return_value=True),patch.object(intake,"verify_interruption",return_value=receipt) as verify:
                    intake.process_reliability(c,spec,record,snapshot,"a"*40)
                self.assertTrue(verify.call_args.kwargs["committed"])
                self.assertTrue(c.followup.call_args.kwargs["repair"])
                self.assertEqual(record["verified_partial_results"]["current"],receipt)
                self.assertEqual(record["pending_scoped_proof"]["agent_disposition"],decision)
                self.assertIn("Never print token-shaped or credential-bearing values",c.followup.call_args.args[4])

    def test_acknowledged_rebuild_keeps_original_target(self):
        c=object.__new__(intake.ScopedController)
        decision={"mode":"rebuild","problems":["A"]}
        record={"agent_disposition":decision,"pending_scoped_proof":{"mode":"review",
            "problems":["A"],"reviewed_base":"b"*40,"agent_disposition":decision}}
        with patch.object(bc.Controller,"acknowledge"):
            c.acknowledge(record,"run-rebuild")
        self.assertEqual(record["scoped_rebuild_targets"]["run-rebuild"],"b"*40)
        self.assertEqual(record["agent_dispositions"][0]["dispatched_run"],"run-rebuild")

    def test_t3_mcp_disposition_does_not_expand_authority(self):
        import scoped_controller_mcp as mcp
        head="a"*40
        self.assertEqual(mcp.command_for("request_disposition",{"pr":313,"head":head,"mode":"rebuild"}),"disposition 313 rebuild "+head)
        self.assertEqual(mcp.command_for("pr_contract",{"pr":408}),"contract 408")
        self.assertEqual(mcp.command_for("request_dispatch",{"pr":415}),"request 415")
        self.assertEqual(mcp.command_for("request_disposition",{"pr":415,"head":head,"mode":"repair"}),"disposition 415 repair "+head)
        self.assertEqual(mcp.command_for("request_dispatch",{"pr":364}),"request 364")
        self.assertEqual(mcp.command_for("request_disposition",{"pr":364,"head":head,"mode":"repair"}),"disposition 364 repair "+head)
        with self.assertRaises(ValueError):mcp.command_for("request_dispatch",{"pr":365})
        with self.assertRaises(ValueError):mcp.command_for("request_dispatch",{"pr":416})
        with self.assertRaises(ValueError):intake.agent_disposition_command("pasu",364,"repair",head)
        with self.assertRaises(ValueError):intake.agent_disposition_command("t3",365,"repair",head)
        for a in ({"pr":363,"head":head,"mode":"rebuild"},{"pr":313,"head":head+";whoami","mode":"repair"},
                  {"pr":313,"head":head,"mode":"repair","prompt":"shell"}):
            with self.assertRaises(ValueError):mcp.command_for("request_disposition",a)

    def test_exact_terminal_runtime_transfer_keeps_same_agent_and_history(self):
        with tempfile.TemporaryDirectory() as d:
            state=Path(d)
            spec=intake.spec_for(self.locks,364,"pasu/07-bot-runtime",363)
            pr=self.prs[364]
            head=pr["head"]["sha"]
            run={"id":"run-prior","worker":"local","github_run_id":123,"published":{"head":head}}
            agent={"pr":364,"task":"pr-364","branch":spec["branch"],"contract_digest":spec["contract_digest"],
                   "worker":"local","model":intake.LOCAL_MODELS[0],"expected_head":head,"runs":[run.copy()]}
            record={"pr":364,"agent_id":"same","repair_problems":{"a":{"attempts":2}},"correction_volume":2}
            raw=json.dumps({"tasks":{"pr-364":record}})
            (state/"controller.json").write_text(raw)
            remote=Mock(free_first=True,models={},lane_limits={"local":2},shares={"local":1},rollover=["local"])
            remote.load.return_value={"same":agent}
            remote.bound.return_value=pr
            remote.pick.return_value="cheaper-free";remote.worker_model.return_value="beam-contributor"
            with patch.object(intake,"terminal_admitted",return_value=False):
                self.assertFalse(intake.transfer_runtime(remote,state))
                remote.store.assert_not_called()
            with patch.object(intake,"terminal_admitted",return_value=True),patch.object(intake,"verify_integrated_result",return_value=True):
                agent["expected_head"]="f"*40
                self.assertFalse(intake.transfer_runtime(remote,state))
                agent["expected_head"]=head
                remote.load.return_value["duplicate"]={"pr":364}
                self.assertFalse(intake.transfer_runtime(remote,state))
                del remote.load.return_value["duplicate"]
                self.assertTrue(intake.transfer_runtime(remote,state))
                self.assertTrue(intake.transfer_runtime(remote,state))
            self.assertEqual(agent["worker"],"cheaper-free")
            self.assertEqual(agent["owner_transfer"]["run"],run["id"])
            self.assertEqual(agent["runs"],[run])
            self.assertEqual((state/"controller.json").read_text(),raw)
            self.assertEqual(remote.shares,{"local":1})
            self.assertEqual(remote.rollover,["local"])
            self.assertEqual(intake.scoped_workers(364),intake.EXTERNAL_T3)
            self.assertEqual(intake.scoped_workers(363),{"local"})
            self.assertTrue(intake.transferred_runtime(agent))
            self.assertEqual(remote.store.call_count,1)

    def test_transferred_gateway_refuses_wrong_worker(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d); (root/"build-gateway.token").write_text("test")
            state=root/".build-state-scoped-pasu";state.mkdir()
            (state/"requests.json").write_text(json.dumps({"364":"digest"}))
            run={"id":"runtime","worker":"local","dispatched_at":dt.datetime.now(dt.timezone.utc).isoformat()}
            agent={"pr":364,"task":"pr-364","contract_digest":"digest","model":"qwen4-xenithium-b70-1","runs":[run]}
            g=gateway.Gateway(root,root)
            def write():
                (state/"lane-agents.json").write_text(json.dumps({"same":agent}))
            write()
            self.assertIsNotNone(g.scoped_record("runtime","local",agent["model"]))
            agent["owner_transfer"]={"to":"t3","contract":"digest"}
            write()
            self.assertIsNone(g.scoped_record("runtime","local",agent["model"]))
            run["worker"]="cheaper-free";agent["model"]="beam-contributor"
            write()
            self.assertIsNotNone(g.scoped_record("runtime","cheaper-free",agent["model"]))
            (state/"lane-agents.json").write_text(json.dumps({"same":agent,"duplicate":agent}))
            self.assertIsNone(g.scoped_record("runtime","cheaper-free",agent["model"]))
            agent["owner_transfer"]["contract"]="other"
            write()
            self.assertIsNone(g.scoped_record("runtime","cheaper-free",agent["model"]))

    def test_first_t3_direction_supersedes_prior_pasu_direction_before_tick(self):
        with tempfile.TemporaryDirectory() as d:
            state=Path(d)
            spec=intake.spec_for(self.locks,364,"pasu/07-bot-runtime",363)
            pr=self.prs[364]
            head=pr["head"]["sha"]
            entry={"id":"run-prior","base":head,"published":{"head":head},"github_run_id":123}
            agent={"expected_head":head,"runs":[entry],"pr":364,"worker":"openrouter",
                   "contract_digest":spec["contract_digest"],
                   "owner_transfer":{"to":"t3","contract":spec["contract_digest"]}}
            remote=Mock()
            remote.load.return_value={"id":agent}
            remote.bound.return_value=pr
            remote.changed_files.return_value=[]
            remote.gh.return_value={"object":{"sha":"a"*40}}
            finding={"kind":"scope","file":"public.go:4","detail":"Remove extra logic"}
            problem=intake.finding_fingerprint(finding)
            prior_pasu={"agent":"pasu","mode":"repair","head":head,"run":entry["id"],"job":123,
                 "published":head,"contract":spec["contract_digest"],"problems":[problem]}
            repairs={problem:{"attempts":1}}
            record={"agent_id":"id","pr":364,"agent_disposition":prior_pasu,"repair_problems":repairs}
            path=state/"controller.json"
            path.write_text(json.dumps({"tasks":{"pr-364":record}}))
            (state/"requests.json").write_text(json.dumps({"364":spec["contract_digest"]}))
            report={"verdict":"fail","findings":[finding]}
            with patch.object(intake,"contracts",return_value=self.locks), patch.object(
                    intake,"terminal_admitted",return_value=True), patch.object(
                    intake,"current_review",return_value=(report,{"base":"a"*40},CHECK)):
                with self.assertRaises(ValueError):
                    intake.request_disposition(state,"pasu",364,"repair",head,remote)
                first=intake.request_disposition(state,"pasu",364,"repair",head,remote,actor="t3")
                self.assertFalse(first.get("duplicate",False))
                exact=path.read_bytes()
                saved=json.loads(exact)["tasks"]["pr-364"]
                self.assertEqual(saved["superseded_agent_dispositions"],[prior_pasu])
                self.assertEqual(saved["agent_disposition"]["agent"],"t3")
                self.assertEqual(saved["repair_problems"],repairs)
                self.assertEqual(agent["runs"],[entry])
                again=intake.request_disposition(state,"pasu",364,"repair",head,remote,actor="t3")
                self.assertTrue(again["duplicate"])
                self.assertEqual(path.read_bytes(),exact)
                remote.store.assert_not_called()

    def test_runtime_dispatch_refuses_duplicate_agent(self):
        agent={"pr":364,"worker":"cheaper-free"}
        with self.assertRaisesRegex(intake.DispatchRefused,"Duplicate scoped assignment"):
            intake.dispatch_scoped_on(Mock(),{"same":agent,"duplicate":agent},"same","synthetic","a"*40)

    def test_paid_runtime_reroutes_to_free_at_dispatch(self):
        remote=Mock(free_first=True,shares={"local":1},rollover=["local"],lane_limits={"local":2})
        remote.limited.return_value=False
        remote.full.side_effect=lambda worker, others: worker=="openrouter"
        remote.worker_model.return_value="beam-contributor"
        agent={"pr":364,"worker":"cheaper-paid","model":"paid","contract_digest":"digest",
               "owner_transfer":{"to":"t3","contract":"digest"}}
        registry={"same":agent}
        self.assertEqual(intake.ScopedRemote.reroute(remote,registry,"same"),{"head":None})
        self.assertEqual(agent["worker"],"cheaper-free")
        self.assertEqual(agent["rollovers"][-1]["undo"],{"worker":"cheaper-paid","model":"paid"})
        self.assertEqual(remote.shares,{"local":1})

    def test_scoped_routes_are_separate(self):
        remote=Mock(free_first=True,models={},lane_limits={})
        intake.configure_scoped_routing(remote,"pasu")
        self.assertEqual(remote.shares,{"local":1})
        self.assertEqual(remote.rollover,["local"])
        intake.configure_scoped_routing(remote,"t3")
        self.assertEqual(remote.rollover,["openrouter","cheaper-free","cheaper-paid"])
        self.assertNotIn("local",remote.shares)
        self.assertNotIn("zen",remote.rollover)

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
            self.assertIsNone(g.scoped_record(run_id,"local","qwen4-xenithium-b70-1"))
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
            r.update(branch="claude/release-add-pdf-module",model="openrouter/free")
            r["runs"][0].update(base="a"*40,prompt_z="fixed",worker="openrouter")
            (s/"lane-agents.json").write_text(json.dumps(records))
            payload={"run":run_id,"worker":"openrouter","model":"openrouter/free",
                "task":"pr-318","branch":r["branch"],"base":"a"*40,"agent":"id","prompt_z":"fixed"}
            with self.assertRaises(gateway.Rejected):
                g.admit(dict(payload,prompt_z="changed"),"signed-job")
            token=g.admit(payload,"signed-job")
            self.assertTrue(g.scoped_run(run_id,"openrouter","openrouter/free",token))
            with self.assertRaises(gateway.Rejected):
                g.admit(payload,"signed-job")
            self.assertFalse(g.scoped_run(run_id,"cheaper-paid",gateway.PAID))
            self.assertFalse(g.scoped_run("run-"+"b"*36,"local","qwen4-xenithium-b70-1"))
            with self.assertRaises(gateway.Rejected):
                g.call("local",{})
            (s/"STOP").touch()
            self.assertFalse(g.scoped_run(run_id,"openrouter","openrouter/free",token))


if __name__=="__main__":
    unittest.main()
