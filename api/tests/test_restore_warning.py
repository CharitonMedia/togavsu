"""Restore warning: scheduled restores, the waiting-restore routes, and the restore notice."""

import unittest

from jsonschema import Draft202012Validator

from contract.build import build_spec


class RestoreWarningContractTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.spec = build_spec()
        cls.schemas = cls.spec["components"]["schemas"]

    def _op(self, method, path):
        return self.spec["paths"][path][method]

    def test_create_restore_takes_a_warning_and_answers_202_when_scheduled(self):
        write = self.schemas["RestoreWrite"]
        self.assertEqual(write["required"], ["passphrase"])
        warning = write["properties"]["warning_minutes"]
        self.assertEqual((warning["type"], warning["minimum"], warning["maximum"]), ("integer", 0, 240))
        self.assertEqual(write["properties"]["reason"]["maxLength"], 300)
        create = self._op("post", "/api/v1/restores")
        self.assertEqual(create["operationId"], "createRestore")
        self.assertIn("restore_outcome_unknown", create["x-togavsu-error-codes"])
        self.assertIn("original Idempotency-Key", create["responses"]["502"]["description"])
        for code in ("201", "202", "409", "502"):
            self.assertIn(code, create["responses"])
        self.assertEqual(
            create["responses"]["202"]["content"]["application/json"]["schema"]["$ref"],
            "#/components/schemas/ScheduledRestore",
        )
        self.assertIn("warning_minutes 0 starts it at once and answers 201", create["description"])
        self.assertEqual(create["x-togavsu-mcp"]["parity"], "required")

    def test_a_scheduled_restore_has_its_own_schema(self):
        # A started restore always has its supervisor id; a waiting one has none.
        started = self.schemas["Restore"]
        self.assertIn("id", started["required"])
        self.assertNotIn("scheduled", started["properties"]["status"]["enum"])
        restore = self.schemas["ScheduledRestore"]
        for field in ("starts_at", "warning_minutes", "reason", "status"):
            self.assertIn(field, restore["required"])
        self.assertNotIn("id", restore["properties"])
        body = {
            "status": "scheduled",
            "starts_at": "2026-12-10T22:10:00Z",
            "warning_minutes": 10,
            "reason": "Bad import this morning.",
            "backup_id": "20261210T010000Z-0123456789abcdef",
            "interrupts_users": True,
            "created_at": "2026-12-10T22:00:00Z",
            "created_by": "019b76da-a800-7000-8000-000000000002",
            "seconds_left": 600,
        }
        Draft202012Validator(restore).validate(body)
        for missing in ("starts_at", "warning_minutes"):
            with self.assertRaises(Exception):
                Draft202012Validator(restore).validate({k: v for k, v in body.items() if k != missing})

    def test_waiting_restore_routes(self):
        read = self._op("get", "/api/v1/restores/scheduled")
        cancel = self._op("delete", "/api/v1/restores/scheduled")
        self.assertEqual(read["operationId"], "getScheduledRestore")
        self.assertEqual(cancel["operationId"], "cancelScheduledRestore")
        for op in (read, cancel):
            self.assertEqual(op["x-togavsu-access"]["roles"], ["admin"])
            self.assertEqual(op["x-togavsu-access"]["scopes"], ["backups:admin"])
            self.assertIn("404", op["responses"])
            self.assertEqual(op["x-togavsu-mcp"]["parity"], "required")
            self.assertFalse([p for p in op["parameters"] if p.get("in") == "path"])
        self.assertFalse(read["x-togavsu-writes"])
        self.assertTrue(cancel["x-togavsu-writes"])
        self.assertIn("204", cancel["responses"])
        self.assertEqual(read["responses"]["200"]["content"]["application/json"]["schema"]["$ref"], "#/components/schemas/ScheduledRestore")

    def test_restore_notice_is_open_to_every_signed_in_role(self):
        notice = self._op("get", "/api/v1/restore-notice")
        self.assertEqual(notice["operationId"], "getRestoreNotice")
        access = notice["x-togavsu-access"]
        self.assertEqual(access["roles"], ["admin", "attorney", "staff", "accountant", "client"])
        self.assertEqual(access["scopes"], ["profile:read"])
        self.assertNotEqual(access["client"], "deny")
        self.assertIn("doesn't keep a session from timing out", notice["description"])
        schema = self.schemas["RestoreNotice"]
        self.assertEqual(schema["properties"]["state"]["enum"], ["none", "scheduled", "running", "called_off", "finished", "recovery_pending"])
        validator = Draft202012Validator(schema)
        validator.validate({
            "state": "none", "starts_at": None, "seconds_left": None, "reason": "",
            "backup_made_at": None, "outcome": None, "at": None, "restore_id": None, "time_zone": "",
        })
        validator.validate({
            "state": "finished", "starts_at": None, "seconds_left": None, "reason": "",
            "backup_made_at": "2026-12-10T01:00:00Z", "outcome": "completed", "at": "2026-12-10T22:15:00Z",
            "restore_id": "restore-20261210T221000Z-0123456789abcdef", "time_zone": "America/Chicago",
        })
        self.assertFalse(validator.is_valid({"state": "finished"}))

    def test_warning_setting(self):
        rows = {row["key"]: row for row in self.spec["x-togavsu-settings"]}
        row = rows["backups.restore_warning_minutes"]
        self.assertEqual((row["type"], row["tab"], row["default"], row["minimum"], row["maximum"]), ("integer", "backups", 10, 0, 240))
        self.assertEqual(
            row["help"],
            "Minutes staff get to save their work before a restore starts. Every signed-in user sees a countdown on "
            "each page. When an admin starts a restore, they can pick another time, or 0 to start at once.",
        )


if __name__ == "__main__":
    unittest.main()
