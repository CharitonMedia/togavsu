import importlib.util
import json
import tempfile
import unittest
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

import build_controller

spec = importlib.util.spec_from_file_location("build_inference", Path(__file__).resolve().parents[1] / "deploy/controller/build_inference.py")
gateway = importlib.util.module_from_spec(spec)
spec.loader.exec_module(gateway)


class FreeFirstTests(unittest.TestCase):
    def test_plan_free_first_and_no_legacy_dispatch(self):
        with tempfile.TemporaryDirectory() as tmp:
            plan = json.loads((Path(__file__).resolve().parents[1] / "docs/build/controller-plan.json").read_text())
            remote = build_controller.select_remote(plan, Path(tmp) / ".build-state", dry=True)
            self.assertEqual(remote.pick({}), "local")
            self.assertNotIn("codex", remote.shares)
            self.assertNotIn("cheaper-paid", remote.shares)
            with self.assertRaises(build_controller.DispatchRefused):
                remote.reroute({"old": {"worker": "codex"}}, "old")
            with self.assertRaises(ValueError):
                build_controller.select_remote(dict(plan, worker_shares={"local": 1, "cheaper-paid": 1}), Path(tmp), dry=True)

    def test_budget_atomic_across_workers_and_midnight(self):
        with tempfile.TemporaryDirectory() as tmp:
            budget = gateway.Budget(Path(tmp) / "budget.db")
            def reserve(_):
                try:
                    return budget.reserve("2026-12-21")
                except gateway.Rejected:
                    return None
            with ThreadPoolExecutor(max_workers=20) as pool:
                ids = list(pool.map(reserve, range(140)))
            ids = [i for i in ids if i is not None]
            self.assertEqual(len(ids), 121)
            with self.assertRaises(gateway.Rejected):
                budget.reserve("2026-12-22")
            budget.finish(ids[0], "2026-12-22")
            with self.assertRaises(gateway.Rejected):
                budget.reserve("2026-12-22")
            for ident in ids[1:]:
                budget.finish(ident, "2026-12-21")
            self.assertIsNotNone(budget.reserve("2026-12-22"))

    def test_privacy_and_price_limits(self):
        body = {"model": gateway.PAID, "messages": [{"role": "user", "content": "synthetic example"}], "max_tokens": 1000000}
        paid = gateway.prepare("cheaper-paid", body, {})
        self.assertTrue(paid["zdr"])
        self.assertEqual(paid["min_discount_percent"], 80)
        self.assertEqual(paid["max_tokens"], 16384)
        with self.assertRaises(gateway.Rejected):
            gateway.prepare("cheaper-free", dict(body, model="beam-contributor"), {})
        with self.assertRaises(gateway.Rejected):
            gateway.prepare("openrouter", dict(body, model="openai/gpt-5"), {"allow_non_zdr_public_build": True})
        with self.assertRaises(gateway.Rejected):
            gateway.prepare("cheaper-paid", dict(body, messages=[{"role":"user", "content":"ci_live_abcdefghijklmnopqrst"}]), {})
        row = {"context_length": 1048576, "max_output_tokens": 1048576, "pricing":{"list_input_per_million":".30", "list_output_per_million":"1.20", "zero_data_retention_route":"discounted"}}
        gateway.check_catalog(gateway.PAID, row, True)
        row["pricing"]["list_output_per_million"] = "1.21"
        with self.assertRaises(gateway.Rejected):
            gateway.check_catalog(gateway.PAID, row, True)
        with self.assertRaises(gateway.Rejected):
            gateway.check_catalog("beam-contributor", row, False)

    def test_stop_blocks_all_gateway_calls(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "build-gateway.token").write_text("test-only")
            for name in (".build-state", ".build-state-batch2"):
                (root / name).mkdir()
                (root / name / "STOP").touch()
            g = gateway.Gateway(root, root)
            with self.assertRaises(gateway.Rejected):
                g.call("cheaper-paid", {})


if __name__ == "__main__":
    unittest.main()
