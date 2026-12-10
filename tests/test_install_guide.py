"""docs/release/INSTALL.md must not describe pending PRD 6 behavior as shipped.

docs/platform/pending.md lists module data volumes in backups and the dashboard
restore screens as not built; the supervisor's admin notices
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

    def test_pending_items_are_stated_plainly_in_the_guide(self):
        # Each item still pending in pending.md has a plain sentence in the guide.
        for in_pending, in_guide in (
            ("Restoring module data volumes", "Module data volumes stay as they are, since no backup holds them."),
            ("The dashboard upload, destination picker, and the warning before a restore starts are not built",
             "Togavsu doesn't warn them for you. Restores run only through the API, since the dashboard has no restore screen."),
        ):
            self.assertIn(in_pending, self.pending, in_pending)
            self.assertIn(in_guide, self.guide, in_guide)

    def test_failed_update_rollback_is_described_as_shipped(self):
        # The supervisor undoes a failed update's database changes itself, so the
        # guide says so and pending.md no longer lists it.
        self.assertNotIn("Automatic migration rollback", self.pending)
        self.assertNotIn("Togavsu can't roll back a failed migration on its own.", self.guide)
        self.assertIn("A failed update puts the database back by itself.", self.guide)

    def test_api_paths_the_guide_names_exist(self):
        # The guide points admins at API routes instead; each one is served by the core.
        routes = _read("internal/core/backups.go") + _read("internal/core/updates.go")
        for route in ("POST /api/v1/backup-uploads", "POST /api/v1/restores", "GET /api/v1/restores/{restore_id}",
                      "GET /api/v1/backups", "POST /api/v1/updates", "GET /api/v1/updates"):
            self.assertIn('"' + route, routes, route)
            self.assertIn(route.split(" ", 1)[1].split("{")[0].rstrip("/"), self.guide, route)


if __name__ == "__main__":
    unittest.main()
