"""Exercise the Postgres evidence gate independent of a database or Go binary."""
from contextlib import redirect_stderr, redirect_stdout
import importlib.util
import io
import json
from pathlib import Path
import sys
import unittest
from unittest.mock import patch

SPEC = importlib.util.spec_from_file_location(
    "go_test_shard", Path(__file__).resolve().parent / "ci" / "go-test-shard.py"
)
shard = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(shard)


class PostgresEvidenceTests(unittest.TestCase):
    package = shard.MODULE + "/internal/core"
    name = "TestDocumentsLawCraftEditor"

    def run_events(self, *events):
        log = "\n".join(json.dumps({"Package": self.package, "Action": action, "Test": name})
                        for action, name in events)
        cmd = [sys.executable, "-c", f"print({log!r})"]
        with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
            return shard.run_all([cmd], {(self.package, self.name)})

    def test_required_case_must_pass(self):
        self.assertEqual(self.run_events(("pass", self.name)), 0)
        self.assertEqual(self.run_events(("run", self.name)), 1)

    def test_skipped_strict_subtest_fails_even_if_parent_passed(self):
        self.assertEqual(self.run_events(("skip", self.name + "/database"), ("pass", self.name)), 1)
        self.assertEqual(self.run_events(("skip", "TestBrowserWithoutChrome"), ("pass", self.name)), 0)

    def test_missing_required_inventory_stops_before_execution(self):
        argv = ["go-test-shard", "--suite", "go", "--shard", "1", "--total", "1",
                "--postgres-evidence", "--", self.package]
        with patch.object(sys, "argv", argv), patch.object(shard, "list_tests", return_value={}):
            with self.assertRaisesRegex(SystemExit, "missing from the inventory"):
                shard.main()
