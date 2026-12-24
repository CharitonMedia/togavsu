"""Contract regressions for IMPORT-03 and IMPORT-04 (PR #404)."""

from __future__ import annotations

import copy
import json
import unittest

from jsonschema import Draft202012Validator, ValidationError

from contract.build import OPENAPI_PATH, build_spec


def _validator(spec: dict, schema_name: str) -> Draft202012Validator:
    schema = copy.deepcopy(spec["components"]["schemas"][schema_name])
    schema["components"] = copy.deepcopy(spec["components"])
    return Draft202012Validator(schema)


class ImportFinancialHistoryContractTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.spec = build_spec()
        cls.disk = json.loads(OPENAPI_PATH.read_text(encoding="utf-8"))
        cls.schemas = cls.spec["components"]["schemas"]

    def test_invoice_import_and_read_schemas(self):
        inv_staff = self.schemas["Invoice"]
        self.assertIn("due_on", inv_staff["properties"])
        self.assertIn("source_status", inv_staff["properties"])

        # InvoiceClient allowlist stays unchanged (no source_status leak).
        inv_client = self.schemas["InvoiceClient"]
        self.assertNotIn("source_status", inv_client["properties"])
        self.assertNotIn("due_on", inv_client["properties"])

        # Unknown import dates are flagged to staff and null for everyone.
        for flag in ("sent_at_unknown", "paid_at_unknown"):
            self.assertEqual(inv_staff["properties"][flag]["type"], "boolean")
            self.assertNotIn(flag, inv_client["properties"])
        payment = self.schemas["Payment"]["properties"]
        self.assertEqual(payment["received_on_unknown"]["type"], "boolean")
        Draft202012Validator(payment["received_on"]).validate(None)

        write = _validator(self.spec, "InvoiceWrite")
        mid = "018f1a00-7b3c-7d4e-8a11-111111111111"
        cid = "018f1a00-7b3c-7d4e-8a11-222222222222"
        write.validate({
            "matter_id": mid,
            "number": "HIST-2023-001",
            "issued_on": "2023-03-01",
            "due_on": "2023-03-31",
            "sent_at": "2023-03-02T14:00:00Z",
            "paid_at": "2023-03-20T00:00:00Z",
            "status": "paid",
            "source_status": "settled_in_full",
            "lines": [
                {"kind": "time", "description": "Research", "amount_cents": 30000},
                {"kind": "expense", "description": "Filing fee", "amount_cents": 20000},
            ],
            "payments": [
                {"contact_id": cid, "amount_cents": 30000, "method": "check", "reference_number": "1001", "received_on": "2023-03-10"},
                {"amount_cents": 20000, "method": "ach", "reference_number": "ACH-2", "received_on": "2023-03-20"},
            ],
            "subtotal_cents": 50000,
            "adjustment_cents": 0,
            "interest_cents": 0,
            "total_cents": 50000,
            "amount_paid_cents": 50000,
            "balance_due_cents": 0,
            "write_off_cents": 0,
        })

        # Unmapped status is refused.
        with self.assertRaises(ValidationError):
            write.validate({
                "matter_id": mid,
                "number": "HIST-2023-002",
                "issued_on": "2023-03-01",
                "status": "overdue",
                "lines": [{"kind": "time", "description": "Work", "amount_cents": 10000}],
                "subtotal_cents": 10000,
                "adjustment_cents": 0,
                "interest_cents": 0,
                "total_cents": 10000,
                "amount_paid_cents": 0,
                "balance_due_cents": 10000,
                "write_off_cents": 0,
            })

        # internal_transfer is refused inside InvoicePaymentImport.
        with self.assertRaises(ValidationError):
            _validator(self.spec, "InvoicePaymentImport").validate({
                "amount_cents": 10000,
                "method": "internal_transfer",
                "received_on": "2023-03-10",
            })

    def test_trust_import_and_reversal_schemas(self):
        apply_trust = _validator(self.spec, "ApplyTrust")
        uid = "018f1a00-7b3c-7d4e-8a11-333333333333"
        apply_trust.validate({
            "client_id": uid,
            "trust_account_id": uid,
            "amount_cents": 25000,
            "effective_on": "2023-04-01",
            "paid_at": "2023-04-02",
        })
        with self.assertRaises(ValidationError):
            _validator(self.spec, "FlatFeeApply").validate({
                "client_id": uid,
                "trust_account_id": uid,
                "amount_cents": 25000,
                "effective_on": "2023-04-01",
            })

        trust_write = _validator(self.spec, "TrustEntryWrite")
        trust_write.validate({
            "trust_account_id": uid,
            "client_id": uid,
            "matter_id": uid,
            "entry_type": "transfer_to_operating",
            "amount_cents": 25000,
            "method": "internal_transfer",
            "description": "Historical invoice transfer",
            "effective_on": "2023-04-01",
            "invoice_id": uid,
        })

        trust_rev_op = self.spec["paths"]["/api/v1/trust-ledger/{trust_entry_id}/reversals"]["post"]
        self.assertEqual(
            trust_rev_op["requestBody"]["content"]["application/json"]["schema"]["$ref"],
            "#/components/schemas/TrustReversalRequest",
        )
        _validator(self.spec, "TrustReversalRequest").validate({
            "reason": "NSF return",
            "effective_on": "2023-04-05",
        })

        pay_rev_op = self.spec["paths"]["/api/v1/payments/{payment_id}/reverse"]["post"]
        self.assertEqual(
            pay_rev_op["requestBody"]["content"]["application/json"]["schema"]["$ref"],
            "#/components/schemas/PaymentReversalRequest",
        )
        _validator(self.spec, "PaymentReversalRequest").validate({
            "reason": "Reversed check",
            "effective_on": "2023-04-05",
        })

    def test_committed_openapi_matches_spec(self):
        self.assertEqual(self.disk, self.spec)


if __name__ == "__main__":
    unittest.main()
