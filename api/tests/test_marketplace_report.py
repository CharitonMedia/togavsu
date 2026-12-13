"""Validate real handler responses against the checked-in marketplace contract."""

import json
from pathlib import Path
import re
import subprocess
import unittest

from jsonschema import Draft202012Validator


ROOT = Path(__file__).resolve().parents[2]


class MarketplaceReportContractTest(unittest.TestCase):
    def test_real_report_handler_responses(self):
        result = subprocess.run(
            ["go", "test", "-count=1", "-timeout", "0", "-run",
             "^TestMKT11ReportHandlerContractResponses$", "./marketplace/", "-v"],
            cwd=ROOT, capture_output=True, text=True, check=True,
        )
        responses = [json.loads(body) for body in re.findall(
            r"REPORT_CONTRACT_RESPONSE (\{[^\n]*\})", result.stdout)]
        self.assertEqual(len(responses), 3, result.stdout)
        spec = json.loads((ROOT / "api/openapi/marketplace/openapi.json").read_text())
        operation = spec["paths"]["/v1/reports"]["post"]
        self.assertEqual(operation["responses"]["202"]["content"]["application/json"]["schema"],
                         {"$ref": "#/components/schemas/ReportAnswer"})
        validator = Draft202012Validator(spec["components"]["schemas"]["ReportAnswer"])
        for response in responses:
            validator.validate(response)
        self.assertEqual([r["status"] for r in responses],
                         ["rescan_queued", "rescan_queued", "received_protected"])
        self.assertEqual([r["hidden"] for r in responses], [True, True, False])
        self.assertNotIn("message", responses[0])
        self.assertIsInstance(responses[1]["message"], str)
        self.assertNotIn("message", responses[2])
