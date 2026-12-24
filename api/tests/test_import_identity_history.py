"""Contract regressions for IMPORT-01 and IMPORT-02 (PR #403)."""

from __future__ import annotations

import json
import unittest

from contract.build import OPENAPI_PATH, build_spec


class ImportIdentityHistoryContractTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.spec = build_spec()
        cls.disk = json.loads(OPENAPI_PATH.read_text(encoding="utf-8"))
        cls.schemas = cls.spec["components"]["schemas"]

    def test_payment_schemas_include_received_on(self):
        payment = self.schemas["Payment"]
        self.assertIn("received_on", payment["properties"])
        # Null only when an opening import had no paid date.
        self.assertEqual(payment["properties"]["received_on"]["anyOf"][0]["format"], "date")
        self.assertEqual(payment["properties"]["received_on"]["anyOf"][1], {"type": "null"})
        self.assertIn("received_on", payment["required"])

        write = self.schemas["PaymentWrite"]
        self.assertEqual(len(write["oneOf"]), 2)
        for branch in write["oneOf"]:
            self.assertFalse(branch["additionalProperties"])
            self.assertIn("received_on", branch["properties"])
            self.assertEqual(branch["properties"]["received_on"]["format"], "date")
            self.assertNotIn("received_on", branch["required"])
            self.assertIn("imported", branch["properties"])
            self.assertIn("default_received_on", branch["properties"])

    def test_matter_create_patch_and_close_schemas(self):
        create = self.schemas["MatterWrite"]
        self.assertFalse(create["additionalProperties"])
        for field in ("number", "closed_on", "imported", "default_number"):
            self.assertIn(field, create["properties"])
            self.assertNotIn(field, create["required"])
        self.assertEqual(create["properties"]["closed_on"]["format"], "date")

        patch = self.schemas["MatterWritePatch"]
        self.assertFalse(patch["additionalProperties"])
        for field in ("number", "closed_on", "imported", "default_number"):
            self.assertNotIn(field, patch["properties"])
        self.assertEqual(set(patch["properties"]["status"]["enum"]), {"prospect", "open", "on_hold"})

        close = self.schemas["CloseMatter"]
        self.assertFalse(close["additionalProperties"])
        self.assertIn("closed_on", close["properties"])
        self.assertEqual(close["properties"]["closed_on"]["format"], "date")
        self.assertIn("acknowledge", close["properties"])
        self.assertIn("imported", close["properties"])
        self.assertIn("default_closed_on", close["properties"])

    def test_conflict_record_accepts_related_party_and_writes_stay_strict(self):
        for name in ("ConflictRecord", "ConflictRecordWrite", "ConflictRecordWritePatch"):
            enum = self.schemas[name]["properties"]["relationship"]["enum"]
            self.assertIn("related_party", enum, name)
            self.assertEqual(set(enum), {"prior_client", "opposing_party", "related_party", "other"})

        for name in ("ContactWrite", "ContactWritePatch", "MatterWrite", "MatterWritePatch", "NoteWrite", "NoteWritePatch"):
            self.assertFalse(self.schemas[name]["additionalProperties"], name)

    def test_committed_openapi_matches_spec(self):
        self.assertEqual(self.disk, self.spec)


if __name__ == "__main__":
    unittest.main()
