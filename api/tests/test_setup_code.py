"""The public setup contract requires possession without publishing a credential."""
import json
from pathlib import Path
import unittest


class SetupCodeContractTest(unittest.TestCase):
    def test_setup_credential_and_refusal_contract(self):
        spec = json.loads((Path(__file__).resolve().parents[1] / "openapi/v1/openapi.json").read_text())
        setup = spec["paths"]["/api/v1/setup"]["post"]
        self.assertIn("403", setup["responses"])
        self.assertIn("setup_code_invalid", setup["x-togavsu-error-codes"])
        schemas = spec["components"]["schemas"]
        request = schemas["SetupRequest"]
        self.assertIn("setup_code", request["required"])
        self.assertTrue(request["properties"]["setup_code"]["writeOnly"])
        status = schemas["SetupStatus"]["properties"]
        self.assertIn("setup_code_required", status)
        self.assertNotIn("setup_code", status)
        self.assertNotIn("code_hash", status)
        self.assertIn("setup_code_invalid", schemas["Problem"]["properties"]["code"]["enum"])
