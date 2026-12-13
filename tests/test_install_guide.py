"""docs/release/INSTALL.md must not describe pending PRD 6 behavior as shipped.

docs/platform/pending.md lists the warning
before a restore starts as not built; the supervisor's admin notices
stay in its mail outbox (PONYTAIL-DEBT.md). The guide is the firm's operations manual,
so it must tell a reader plainly that each of those isn't there, without build notes.
"""

import os
import unittest

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


def _read(rel):
    with open(os.path.join(ROOT, rel), encoding="utf-8") as f:
        return f.read()


class InstallGuideTest(unittest.TestCase):
    def setUp(self):
        self.guide = _read("docs/release/INSTALL.md")
        self.pending = _read("docs/platform/pending.md")

    def test_no_shipped_claims_for_pending_behavior(self):
        for claim in (
            "restores the backup if a migration ran",
            "and module data volumes)",
            "the dashboard warns before it starts",
            "Upload a backup file, or pick one from the list or a destination",
            "Failures email the admins",
            "and emails the admins",
            # Build-note wording a reader can't act on.
            "is pending",
            "are pending",
            "(pending)",
        ):
            self.assertNotIn(claim, self.guide, claim)

    def test_module_data_backup_and_restore_is_described(self):
        self.assertNotIn("Module data volumes stay as they are, since no backup holds them.", self.guide)
        self.assertIn("the data folder of each module that keeps files on disk", self.guide)
        self.assertIn("The restore's status lists each module's data folder under `module_data`.", self.guide)
        self.assertIn("uncertain modules remain stopped and are listed under `modules_stopped`", self.guide)

    def test_restore_countdown_is_described(self):
        # Staff now get a countdown before a restore; the guide must not say they don't.
        self.assertNotIn("doesn't warn them", self.guide)
        self.assertNotIn("warning before a restore starts is not built", self.pending)
        for part in ("backups.restore_warning_minutes", "10 by default", "warning_minutes", "`reason`",
                     "GET /api/v1/restores/scheduled", "DELETE /api/v1/restores/scheduled",
                     "`warning_minutes` 0 skips the countdown",
                     "the waiting restore is dropped and nothing starts later on its own"):
            self.assertIn(part, self.guide, part)

    def test_failed_update_rollback_is_described_as_shipped(self):
        # The supervisor undoes a failed update's database changes itself, so the
        # guide says so and pending.md no longer lists it.
        self.assertNotIn("Automatic migration rollback", self.pending)
        self.assertNotIn("Togavsu can't roll back a failed migration on its own.", self.guide)
        self.assertIn("A failed update puts the database back by itself when the new core never started.", self.guide)

    def test_api_paths_the_guide_names_exist(self):
        # The guide points admins at API routes instead; each one is served by the core.
        core = os.path.join(ROOT, "internal", "core")
        routes = "".join(_read(os.path.join("internal", "core", name)) for name in sorted(os.listdir(core))
                         if name.endswith(".go") and not name.endswith("_test.go"))
        for route in ("POST /api/v1/backup-uploads", "POST /api/v1/restores", "GET /api/v1/restores/{restore_id}",
                      "GET /api/v1/restores/scheduled", "DELETE /api/v1/restores/scheduled",
                      "GET /api/v1/backups", "POST /api/v1/updates", "GET /api/v1/updates"):
            self.assertTrue('"' + route in routes, "the core serves no " + route)
            self.assertIn(route.split(" ", 1)[1].split("{")[0].rstrip("/"), self.guide, route)


if __name__ == "__main__":
    unittest.main()
