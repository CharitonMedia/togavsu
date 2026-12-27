"""REL-06: the published key lifecycle and its real HTTP implementation."""

import os
from pathlib import Path
import subprocess
import unittest

from jsonschema import Draft202012Validator

from contract.build import build_spec, render_mcp

ROOT = Path(__file__).resolve().parents[2]
COLLECTION = "/api/v1/trusted-signing-keys"


class TrustedKeyContractTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.spec = build_spec()

    def test_required_read_flags_and_unchanged_write_shape(self):
        schemas = self.spec["components"]["schemas"]
        read = schemas["TrustedKey"]
        for name in ("built_in", "removed"):
            self.assertIn(name, read["required"])
            self.assertEqual(read["properties"][name]["type"], "boolean")
            self.assertTrue(read["properties"][name]["readOnly"])
        row = {
            "id": "019b76da-a800-7000-8000-000000000002",
            "created_at": "2026-12-04T00:00:00Z",
            "updated_at": "2026-12-04T00:00:00Z",
            "created_by": "019b76da-a800-7000-8000-000000000001",
            "name": "Chariton Media (built in)",
            "public_key_pem": "public bytes",
            "key_id": "ed25519-0123456789abcdef0123456789abcdef",
        }
        validator = Draft202012Validator(read)
        for built_in, removed in ((True, False), (True, True), (False, False)):
            with self.subTest(built_in=built_in, removed=removed):
                value = dict(row, built_in=built_in, removed=removed)
                self.assertTrue(validator.is_valid(value))
                for field in ("built_in", "removed"):
                    invalid = dict(value)
                    del invalid[field]
                    self.assertFalse(validator.is_valid(invalid))
                    invalid[field] = "false"
                    self.assertFalse(validator.is_valid(invalid))
        self.assertEqual(schemas["TrustedKeyWrite"], {
            "type": "object", "additionalProperties": False,
            "properties": {name: {"type": "string", "minLength": 1} for name in ("name", "public_key_pem")},
            "required": ["name", "public_key_pem"],
        })
        for name in ("TrustedKeyWrite", "TrustedKeyWritePatch"):
            self.assertNotIn("built_in", schemas[name]["properties"])
            self.assertNotIn("removed", schemas[name]["properties"])

    def test_admin_lifecycle_and_event_contract_reaches_both_catalogs(self):
        tools = {tool["name"]: tool for tool in render_mcp(self.spec)["tools"]}
        expected_events = {
            (COLLECTION, "post"): ["signing_key.added"],
            (COLLECTION + "/{key_id}", "delete"): ["signing_key.removed"],
            (COLLECTION + "/{key_id}", "patch"): ["signing_key.updated"],
            (COLLECTION + "/{key_id}/restore", "post"): ["signing_key.restored"],
        }
        restore = self.spec["paths"][COLLECTION + "/{key_id}/restore"]
        self.assertEqual(list(restore), ["post"])
        self.assertEqual(restore["post"]["operationId"], "restoreTrustedKey")
        self.assertEqual(restore["post"]["responses"]["200"]["content"]["application/json"]["schema"],
                         {"$ref": "#/components/schemas/TrustedKey"})
        for path in (COLLECTION, COLLECTION + "/{key_id}", COLLECTION + "/{key_id}/restore"):
            for method, operation in self.spec["paths"][path].items():
                with self.subTest(method=method, path=path):
                    access = operation["x-togavsu-access"]
                    self.assertEqual(access["roles"], ["admin"])
                    self.assertEqual(access["scopes"], ["modules:read" if method == "get" else "modules:write"])
                    self.assertIn("403", operation["responses"])
                    tool = tools[operation["operationId"]]
                    self.assertEqual(tool["roles"], ["admin"])
                    for description in (operation["description"], operation["x-togavsu-mcp"]["description"], tool["description"]):
                        for phrase in ("trusted by default", "DELETE on its id", "only restoreTrustedKey",
                                       "PATCH on its id returns 403", "same public key", "actor and source",
                                       "emits signing_key.restored"):
                            self.assertIn(phrase, description)
                    if (path, method) in expected_events:
                        self.assertEqual(operation["x-togavsu-events"], expected_events[(path, method)])
        self.assertIn("signing_key.restored", self.spec["x-togavsu-core-events"])

    @unittest.skipUnless(os.environ.get("TOGAVSU_TEST_DATABASE_URL"), "Postgres URL required for real API lifecycle")
    def test_postgres_http_lifecycle(self):
        result = subprocess.run(
            ["go", "test", "-count=1", "-v", "./api/tests"],
            cwd=ROOT, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
        )
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertIn("--- PASS: TestTrustedKeyAPIContract ", result.stdout)
        self.assertNotIn("--- SKIP:", result.stdout)


if __name__ == "__main__":
    unittest.main()
