"""Executable PRD rules. Passing these does not accept a product criterion."""

import unittest
from datetime import date

from harness.oracles import (
    TrustLedger,
    accountant_allowed,
    apply_reprocess,
    can_save_layout,
    category_decided_by,
    debt_marker_errors,
    default_naming_pattern,
    free_days,
    markdown_copy_name,
    matter_visible,
    naming_pattern_errors,
    perf_within_budget,
    phase_report_errors,
    plan_doc_job,
    scan_env_and_tunables,
    withdraw_below_zero,
)


class OracleTests(unittest.TestCase):
    def test_layout_cap(self):
        self.assertTrue(can_save_layout(9))
        self.assertFalse(can_save_layout(10))

    def test_perf_budget_rejects_a_short_seed_and_a_300_ms_sample(self):
        self.assertTrue(perf_within_budget(299, 299, 50, 20_000, 1_000_000))
        self.assertFalse(perf_within_budget(300, 299, 50, 20_000, 1_000_000))
        self.assertFalse(perf_within_budget(299, 299, 50, 19_999, 1_000_000))

    def test_category_model_stands_at_the_confidence_setting(self):
        active = frozenset({"court_filing", "correspondence"})
        self.assertEqual(category_decided_by(None, "court_filing", 955, active), "category_model")
        self.assertEqual(category_decided_by(None, "court_filing", 954, active), "categorizing_model")
        self.assertEqual(category_decided_by(None, "retired_category", 999, active), "categorizing_model")
        self.assertEqual(category_decided_by(None, "court_filing", 999, active, model_reachable=False), "categorizing_model")

    def test_naming_pattern(self):
        self.assertEqual(naming_pattern_errors(default_naming_pattern()), [])
        self.assertTrue(any("status" in error for error in naming_pattern_errors("<clientlast>-<status>.<ext>")))
        self.assertTrue(naming_pattern_errors("<draft>.<ext>"))
        self.assertTrue(naming_pattern_errors("<file-status>.<ext>"))
        self.assertTrue(naming_pattern_errors("<received>.<ext>"))
        self.assertEqual(naming_pattern_errors("<clientlast>-<received-date>.<ext>"), [])
        self.assertTrue(naming_pattern_errors("<foobar>.<ext>"))

    def test_rules_come_before_the_category_model(self):
        active = frozenset({"call_meeting", "court_notice", "correspondence"})
        self.assertEqual(category_decided_by("call_meeting", "correspondence", 999, active), "rule")
        self.assertEqual(category_decided_by("court_notice", None, 0, active, model_reachable=False), "rule")

    def test_firm_users_see_every_matter(self):
        self.assertTrue(matter_visible({"staff"}, False))
        self.assertTrue(matter_visible({"attorney"}, False))
        self.assertTrue(matter_visible({"admin", "attorney"}, False))
        self.assertTrue(matter_visible({"client"}, True))
        self.assertFalse(matter_visible({"client"}, False))

    def test_accountant_access(self):
        self.assertTrue(accountant_allowed("GET", "invoices"))
        self.assertTrue(accountant_allowed("GET", "trust_ledger"))
        self.assertTrue(accountant_allowed("GET", "file:receipt"))
        self.assertTrue(accountant_allowed("GET", "file:invoice_pdf"))
        self.assertFalse(accountant_allowed("POST", "invoices"))
        self.assertFalse(accountant_allowed("DELETE", "trust_ledger"))
        self.assertFalse(accountant_allowed("GET", "notes"))
        self.assertFalse(accountant_allowed("GET", "file:correspondence"))

    def test_trust_posts_below_zero_and_is_append_only(self):
        ledger = TrustLedger()
        result = withdraw_below_zero(ledger, 100, 250, ["admin-a", "admin-b"], "attorney-1")
        self.assertFalse(result["posted"])
        self.assertTrue(result["blocked"])
        self.assertFalse(result["flag"])
        self.assertEqual(result["emails"], [])
        self.assertEqual(result["balance_cents"], 100)
        posted = withdraw_below_zero(ledger, 100, 100, ["admin-a", "admin-b"], "attorney-1")
        original = ledger.get(posted["entry_id"])
        ledger.reverse(posted["entry_id"], "attorney-1")
        self.assertEqual(ledger.get(posted["entry_id"]), original)
        with self.assertRaises(PermissionError):
            ledger.update(posted["entry_id"], amount_cents=0)
        with self.assertRaises(PermissionError):
            ledger.delete(posted["entry_id"])
        quiet = withdraw_below_zero(TrustLedger(), 500, 100, ["admin-a"], "attorney-1")
        self.assertFalse(quiet["flag"])
        self.assertTrue(quiet["posted"])
        self.assertEqual(quiet["balance_cents"], 400)
        self.assertEqual(quiet["emails"], [])
        exact = withdraw_below_zero(TrustLedger(), 100, 100, ["admin-a", "admin-b"], "attorney-1")
        self.assertEqual(exact["balance_cents"], 0)
        self.assertFalse(exact["flag"])
        self.assertTrue(exact["posted"])
        self.assertFalse(exact["blocked"])
        self.assertEqual(exact["emails"], [])
        with self.assertRaises(ValueError):
            withdraw_below_zero(TrustLedger(), 100, 250, [], "attorney-1")
        with self.assertRaises(ValueError):
            withdraw_below_zero(TrustLedger(), 100, 250, ["admin-a"], "")

    def test_locked_fields_and_closed_matter(self):
        updated = apply_reprocess(
            {"name": "kept", "category": "notes", "matter": "2026-0001", "grouping": "g1",
             "locked": ["name", "category", "matter", "grouping"], "markdown_versions": [b"old"]},
            {"name": "changed", "category": "other", "summary": "new"},
            b"new",
        )
        self.assertEqual(updated["name"], "kept")
        self.assertEqual(updated["category"], "notes")
        self.assertEqual(updated["grouping"], "g1")
        self.assertEqual(updated["summary"], "new")
        self.assertEqual(updated["markdown_versions"], [b"old", b"new"])
        closed = plan_doc_job("closed")
        self.assertFalse(closed["model_call"])
        self.assertEqual(closed["label"], "Not processed (matter closed)")
        self.assertTrue(plan_doc_job("open")["model_call"])

    def test_markdown_name(self):
        self.assertEqual(
            markdown_copy_name("example-2026-0001-motion-to-withdraw-2026-10-15.txt"),
            "example-2026-0001-motion-to-withdraw-2026-10-15.md",
        )
        self.assertEqual(markdown_copy_name("notes.md"), "notes.md")

    def test_available_dates_do_not_need_a_calendar_write(self):
        start = date(2026, 10, 1)
        end = date(2026, 10, 3)
        events = [
            {"date": date(2026, 10, 1), "kind": "court date"},
            {"date": date(2026, 10, 2), "kind": "client meeting", "all_day": False},
        ]
        before = [dict(item) for item in events]
        free = free_days(start, end, events)
        self.assertEqual(events, before)
        self.assertEqual(free, [date(2026, 10, 2), date(2026, 10, 3)])
        half = free_days(start, start, [{"date": start, "kind": "court date", "part": "morning"}], half_days=True)
        self.assertEqual(half, [(start, "afternoon")])
        morning_block = free_days(start, start, [{"date": start, "kind": "block", "part": "morning"}], half_days=True)
        afternoon_block = free_days(start, start, [{"date": start, "kind": "block", "part": "afternoon"}], half_days=True)
        full_block = free_days(start, start, [{"date": start, "kind": "block", "all_day": True}], half_days=True)
        unnamed_block = free_days(start, start, [{"date": start, "kind": "block"}], half_days=True)
        both_halves = free_days(start, start, [
            {"date": start, "kind": "block", "part": "morning"},
            {"date": start, "kind": "block", "part": "afternoon"},
        ], half_days=True)
        half_off = free_days(start, start, [{"date": start, "kind": "block", "part": "morning"}], half_days=False)
        self.assertEqual(morning_block, [(start, "afternoon")])
        self.assertEqual(afternoon_block, [(start, "morning")])
        self.assertEqual(full_block, [])
        self.assertEqual(unnamed_block, [])
        self.assertEqual(both_halves, [])
        self.assertEqual(half_off, [])

    def test_env_scanner_and_debt_markers(self):
        files = {
            "internal/billing/fee.go": 'package billing\nfunc init() { _ = os.Getenv("SECRET") }\nsettings.Get("unknown")\n',
            "internal/bootstrap/config.go": 'package bootstrap\n_ = os.Getenv("DATABASE_URL")\n',
            "internal/settings/read.go": 'settings.Get("time_increment")\n',
        }
        violations = scan_env_and_tunables(files, {"time_increment"})
        self.assertTrue(any("billing" in item and "environment" in item for item in violations))
        self.assertTrue(any("unknown" in item for item in violations))
        self.assertFalse(any(item.startswith("internal/bootstrap/") for item in violations))
        self.assertFalse(any("time_increment" in item for item in violations))
        self.assertEqual(debt_marker_errors("no markers here\n"), [])
        marker = "pony" + "tail:"
        self.assertEqual(debt_marker_errors(f"// {marker} ceiling, path, trigger: wordcraft opens the file\n"), [])
        self.assertTrue(debt_marker_errors(f"// {marker} ceiling only\n"))
        self.assertEqual(phase_report_errors("Simplification net line count: 10. Debt ledger count: 0.\n"), [])
        self.assertTrue(phase_report_errors("shipped the phase\n"))


if __name__ == "__main__":
    unittest.main()
